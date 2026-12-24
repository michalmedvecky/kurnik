/*
Copyright 2026 The kurnik authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// A retained volume in another cluster of the tenant (decision 0045). The
// status says which cluster has it, and that cluster's volume guard reads the
// status at each call. So a cluster gets a volume only when no VM has it any
// more and no guard lets an older call through.

const (
	// csiCallTime is how long a call of a CSI sidecar may take.
	csiCallTime = 3 * time.Minute
	// releaseWait is longer: a call that a guard let through before the volume
	// was to be released has ended then.
	releaseWait = csiCallTime + time.Minute
	// recheckUse is how often kurnik looks whether what keeps a volume from a
	// cluster is gone.
	recheckUse = 30 * time.Second

	annotationProvisionedBy = "pv.kubernetes.io/provisioned-by"
)

// volumesIn returns the retained volumes that cluster c has.
func volumesIn(ctx context.Context, r client.Reader, c *unstructured.Unstructured) ([]kurnikv1.RetainedVolume, error) {
	if c.GetUID() == "" {
		return nil, nil
	}
	var l kurnikv1.RetainedVolumeList
	if err := r.List(ctx, &l, client.InNamespace(c.GetNamespace())); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(l.Items, func(v kurnikv1.RetainedVolume) bool { return v.Status.ClusterUID != c.GetUID() }), nil
}

// names tells whether a CSI volume handle names one of the volumes.
func names(volumes []kurnikv1.RetainedVolume, handle string) bool {
	id := volumeguard.VolumeID(handle)
	return id != "" && slices.ContainsFunc(volumes, func(v kurnikv1.RetainedVolume) bool { return v.Status.VolumeID == id })
}

// handleOf is the volume's CSI handle, region/node/storage/disk.
func handleOf(region string, v *kurnikv1.RetainedVolume) string {
	return region + "/" + v.Status.ProxmoxNode + "/" + strings.Replace(v.Status.VolumeID, ":", "/", 1)
}

// namingVolume is a PersistentVolume that names a certain disk.
type namingVolume struct {
	name   string // cut, and safe to show
	policy corev1.PersistentVolumeReclaimPolicy
	going  bool // it is being deleted
}

// naming returns the PersistentVolumes of cluster c that name the disk.
func (v *RetainedVolumes) naming(ctx context.Context, c *unstructured.Unstructured, volid string) (out []namingVolume, err error) {
	return out, v.asked(ctx, c, func(ctx context.Context, config *rest.Config) error {
		out, err = naming(ctx, config, volid)
		return err
	})
}

// asked calls f with the access to c when it is c's turn.
func (v *RetainedVolumes) asked(ctx context.Context, c *unstructured.Unstructured, f func(context.Context, *rest.Config) error) error {
	ctx, cancel := context.WithTimeout(ctx, policiesAnswer)
	defer cancel()
	// A short wait: the workers are for all tenants.
	soon, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	done, err := v.turn(soon, c.GetNamespace())
	if err != nil {
		return err
	}
	defer done()
	config, err := workloadConfig(ctx, v.Reader, c)
	if apierrors.IsNotFound(err) {
		if last, ok := v.kubeconfigs.Load(c.GetUID()); ok {
			config, err = configFrom(c, last.([]byte))
		}
	}
	if err != nil {
		return err
	}
	return f(ctx, config)
}

func naming(ctx context.Context, config *rest.Config, volid string) (out []namingVolume, err error) {
	err = etcdsnapshot.EachVolume(ctx, config, csiDriver, func(p *etcdsnapshot.PersistentVolume) bool {
		if volumeguard.VolumeID(p.Spec.CSI.VolumeHandle) == volid {
			out = append(out, namingVolume{name: printable(strings.Clone(p.Metadata.Name[:min(len(p.Metadata.Name), 100)])),
				policy: p.Spec.ReclaimPolicy, going: p.Metadata.DeletionTimestamp != nil})
		}
		return len(out) < maxRetained
	})
	return out, err
}

func (r *RetainedVolumeReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// clusterNow reads a Cluster past the cache; nil when there is none.
func (r *RetainedVolumeReconciler) clusterNow(ctx context.Context, ns, name string) (*unstructured.Unstructured, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	err := uncached(r.Live, r.Client).Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, c)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return c, err
}

// settle brings the volume to the cluster of the name want, or to none for "".
// While that is not done it returns when to go on, and the condition says what
// it waits for.
func (r *RetainedVolumeReconciler) settle(ctx context.Context, v *kurnikv1.RetainedVolume, want string) (wait *ctrl.Result, err error) {
	st := &v.Status
	if st.ClusterUID == "" {
		if want == "" {
			return nil, nil
		}
		return r.take(ctx, v, want)
	}
	c, err := r.clusterNow(ctx, v.Namespace, st.ClusterName)
	if err != nil {
		return nil, err
	}
	if c != nil && c.GetUID() != st.ClusterUID {
		c = nil // another one of the name
	}
	if st.ReleasingSince == nil && want == st.ClusterName && c != nil && c.GetDeletionTimestamp().IsZero() {
		if st.TakenGeneration == v.Generation {
			return nil, nil
		}
		// Changed, and changed back before kurnik looked.
		st.TakenGeneration = v.Generation
		return nil, r.Status().Update(ctx, v)
	}
	return r.release(ctx, v, want, c)
}

// release takes the volume from the cluster that has it; c is that cluster if
// it is still there.
func (r *RetainedVolumeReconciler) release(ctx context.Context, v *kurnikv1.RetainedVolume, want string,
	c *unstructured.Unstructured) (*ctrl.Result, error) {
	st := &v.Status
	from := "cluster " + st.ClusterName
	if st.ReleasingSince == nil {
		t := metav1.NewTime(r.now())
		st.ReleasingSince = &t
		if err := r.say(ctx, v, true, false, "Releasing", "The volume is being taken from "+from+"."); err != nil {
			return nil, err
		}
	}
	// A request of this cluster to delete the volume counts no longer.
	if err := r.dropRequest(ctx, v); err != nil {
		return nil, err
	}
	if left := st.ReleasingSince.Add(releaseWait).Sub(r.now()); left > 0 {
		return &ctrl.Result{RequeueAfter: left}, nil
	}
	w, err := r.world(ctx, v)
	if err != nil {
		return nil, err
	}
	if vm, err := usedBy(ctx, w.px, w.tenant, st.VolumeID, w.vmid); err != nil {
		return nil, err
	} else if vm != 0 {
		return &ctrl.Result{RequeueAfter: recheckUse}, r.sayNot(ctx, v, "InUse", fmt.Sprintf("VM %d of %s still has the volume "+
			"attached. Delete the pods that use it; the volume is released then.", vm, from))
	}
	if c != nil && !c.GetDeletionTimestamp().IsZero() && want == st.ClusterName {
		// What the cluster says of the volume decides whether it stays.
		return &ctrl.Result{RequeueAfter: recheckUse}, r.sayNot(ctx, v, "Releasing", "The volume is released once "+from+" is deleted.")
	}
	logf.FromContext(ctx).Info("released a retained volume", "namespace", v.Namespace, "volume", st.VolumeID, "cluster", st.ClusterName)
	st.ClusterName, st.ClusterUID, st.ReleasingSince = "", "", nil
	// The change of the status brings the next step.
	return &ctrl.Result{}, r.say(ctx, v, true, false, "Released", "The volume was taken from "+from+".")
}

// dropRequest removes a request to delete the volume.
func (r *RetainedVolumeReconciler) dropRequest(ctx context.Context, v *kurnikv1.RetainedVolume) error {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: v.Namespace, Name: volumeguard.DeletionName(handleOf("", v))}}
	return client.IgnoreNotFound(r.Delete(ctx, cm))
}

// take gives a volume that no cluster has to the cluster of the name want.
func (r *RetainedVolumeReconciler) take(ctx context.Context, v *kurnikv1.RetainedVolume, want string) (*ctrl.Result, error) {
	st := &v.Status
	later := func(reason, format string, args ...any) (*ctrl.Result, error) {
		return &ctrl.Result{RequeueAfter: recheckUse}, r.sayNot(ctx, v, reason, fmt.Sprintf(format, args...))
	}
	c, err := r.clusterNow(ctx, v.Namespace, want)
	if err != nil {
		return nil, err
	}
	vmid := 0
	if c != nil {
		vmid, _ = strconv.Atoi(c.GetAnnotations()[AnnotationControllerVMID])
	}
	switch {
	case c == nil:
		return later("NoCluster", "There is no cluster %s.", want)
	case st.TakenGeneration != 0 && st.TakenGeneration == v.Generation:
		return later("NewCluster", "Cluster %s is not the one that had the volume before. If it is to have the volume, "+
			"empty spec.clusterName and set it again.", want)
	case !c.GetDeletionTimestamp().IsZero():
		return later("ClusterDeleted", "Cluster %s is being deleted.", want)
	case vmid == 0:
		return later("ClusterNotGranted", "Cluster %s does not have its share of the quota yet.", want)
	}
	w, err := r.world(ctx, v)
	if err != nil {
		return nil, err
	}
	if storage, _, _ := strings.Cut(st.VolumeID, ":"); !slices.Contains(tenantStorages(w.tenant, w.env), storage) {
		return later("StorageNotAllowed", "The volume is on storage %s, which the tenant no longer has, so no cluster can use it. "+
			"A platform administrator can give it back to the tenant.", storage)
	}
	have, err := w.volumes(ctx, v)
	if err != nil {
		return nil, errors.Join(err, r.sayNot(ctx, v, "CannotLook", cannotLook(w.tenant, err)))
	}
	i := slices.IndexFunc(have, func(o proxmox.OwnedVolume) bool { return o.VolID == st.VolumeID && o.Node == st.ProxmoxNode })
	if i < 0 {
		return nil, nil // look says so
	}
	if vm, err := usedBy(ctx, w.px, w.tenant, st.VolumeID, w.vmid); err != nil {
		return nil, err
	} else if vm != 0 {
		return later("InUse", "VM %d still has the volume attached. Cluster %s gets it once no VM has it.", vm, want)
	}
	var there []namingVolume
	err = r.Volumes.asked(ctx, c, func(ctx context.Context, config *rest.Config) (err error) {
		if there, err = naming(ctx, config, st.VolumeID); err != nil || len(there) > 0 {
			return err
		}
		return makeVolume(ctx, config, persistentVolumeFor(v, w.env.Name, have[i].Size), v.Name)
	})
	if errors.Is(err, etcdsnapshot.ErrNameTaken) {
		return later("NameTaken", "Cluster %s has other PersistentVolumes named %s.", want, strings.Join(volumeNames(v), " and "))
	} else if err != nil {
		return later("ClusterNotReady", "kurnik could not ask cluster %s for its PersistentVolumes, or not make one for the volume, "+
			"and tries again: %s", want, printable(brief(err)))
	}
	for _, p := range there {
		// It could have the data deleted at once.
		if p.going || p.policy != corev1.PersistentVolumeReclaimRetain {
			return later("VolumeInTheWay", "Cluster %s has PersistentVolume %s for this volume, which is being deleted or does not say Retain. "+
				"Set its persistentVolumeReclaimPolicy to Retain, or remove it.", want, p.name)
		}
	}
	if err := r.dropRequest(ctx, v); err != nil {
		return nil, err
	}
	// This opens the cluster's volume guard. A conflict means that the object
	// changed meanwhile, and all is checked again.
	st.ClusterName, st.ClusterUID, st.TakenGeneration, st.SizeGiB = want, c.GetUID(), v.Generation, ceilGiB(have[i].Size)
	logf.FromContext(ctx).Info("giving a retained volume to a cluster", "namespace", v.Namespace, "volume", st.VolumeID, "cluster", want)
	return &ctrl.Result{RequeueAfter: recheckRetained}, r.say(ctx, v, true, true, "InCluster", "Cluster "+want+" has the volume.")
}

// volumeNames are the names a PersistentVolume for v may get: the one it had,
// and the object's.
func volumeNames(v *kurnikv1.RetainedVolume) []string {
	if p := v.Status.PersistentVolume; p != nil && p.Name != "" && p.Name != v.Name {
		return []string{printable(p.Name), v.Name}
	}
	return []string{v.Name}
}

// makeVolume creates pv, under the second name if its own is taken.
func makeVolume(ctx context.Context, config *rest.Config, pv *corev1.PersistentVolume, second string) error {
	err := etcdsnapshot.CreateVolume(ctx, config, pv)
	if errors.Is(err, etcdsnapshot.ErrNameTaken) && pv.Name != second {
		pv.Name = second
		err = etcdsnapshot.CreateVolume(ctx, config, pv)
	}
	return err
}

// persistentVolumeFor is a PersistentVolume for v like the one it had. What it
// names on Proxmox comes from Proxmox, not from that one. It is reserved for
// the claim of the same name; without a known claim, a claim must name it.
func persistentVolumeFor(v *kurnikv1.RetainedVolume, region string, size int64) *corev1.PersistentVolume {
	had := v.Status.PersistentVolume
	if had == nil {
		had = &kurnikv1.RetainedPersistentVolume{}
	}
	attributes := maps.Clone(had.Attributes)
	maps.DeleteFunc(attributes, func(k, _ string) bool { return volumeguard.Refused(k) })
	place := []corev1.NodeSelectorRequirement{{Key: corev1.LabelTopologyRegion, Operator: corev1.NodeSelectorOpIn, Values: []string{region}}}
	if node := v.Status.ProxmoxNode; node != "" {
		place = append(place, corev1.NodeSelectorRequirement{Key: corev1.LabelTopologyZone, Operator: corev1.NodeSelectorOpIn, Values: []string{node}})
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: v.Name, Annotations: map[string]string{annotationProvisionedBy: csiDriver}},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:                      corev1.ResourceList{corev1.ResourceStorage: *resource.NewQuantity(size, resource.BinarySI)},
			AccessModes:                   had.AccessModes,
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain,
			StorageClassName:              had.StorageClassName,
			MountOptions:                  had.MountOptions,
			VolumeMode:                    had.VolumeMode,
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: place}}}},
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
				Driver: csiDriver, VolumeHandle: handleOf(region, v), FSType: had.FSType, VolumeAttributes: attributes,
				NodeStageSecretRef: had.NodeStageSecret, NodeExpandSecretRef: had.NodeExpandSecret}},
		},
	}
	if had.Name != "" {
		pv.Name = had.Name
	}
	if len(pv.Spec.AccessModes) == 0 {
		pv.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	}
	if v.Status.ClaimName != "" {
		pv.Spec.ClaimRef = &corev1.ObjectReference{APIVersion: "v1", Kind: "PersistentVolumeClaim",
			Namespace: v.Status.ClaimNamespace, Name: v.Status.ClaimName}
	} else {
		pv.Spec.StorageClassName = "" // or any claim of the class could get it
	}
	return pv
}

// settleTaken does for the volumes that a cluster took over what its deletion
// means for them: one that the cluster says to delete goes with its object,
// unless the owner has taken it from the cluster already, and the others stay
// and remember what the cluster last said of them. Their objects let go of the
// cluster themselves.
func (r *ClusterControllersReconciler) settleTaken(ctx context.Context, c *unstructured.Unstructured, policies *VolumePolicies) (kept []string, err error) {
	taken, err := volumesIn(ctx, r.Client, c)
	if err != nil {
		return nil, err
	}
	for i := range taken {
		v := &taken[i]
		if v.Spec.ClusterName == c.GetName() && policies.removable(v.Status.VolumeID) {
			// As it was read: the owner may be taking it away right now.
			if err := r.Delete(ctx, v, client.Preconditions{UID: &v.UID, ResourceVersion: &v.ResourceVersion}); client.IgnoreNotFound(err) != nil {
				return nil, err
			}
			continue
		}
		kept = append(kept, v.Name)
		if d := policies.Disks[v.Status.VolumeID].Volume; d != nil && remember(&v.Status, d) {
			if err := r.Status().Update(ctx, v); client.IgnoreNotFound(err) != nil {
				return nil, err
			}
		}
	}
	return kept, nil
}
