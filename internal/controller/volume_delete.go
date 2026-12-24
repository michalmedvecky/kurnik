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
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// VolumeAPI is what deleting a volume needs from Proxmox.
type VolumeAPI interface {
	Get(ctx context.Context, path string, query url.Values, out any) error
	DeleteThroughPlaceholder(ctx context.Context, vmid int, tag, node, volid string) error
}

// VolumeDeletionReconciler deletes the volumes that volume guards ask for
// (decision 0027): a CSI token may not delete, because on a shared storage
// that right reaches every tenant's disks. The operator deletes with the
// platform token, and only a volume that is the tenant's and that no VM uses.
// What decides this comes from the Tenant and the ProxmoxEnvironment; the
// request gives only the volume ID.
type VolumeDeletionReconciler struct {
	client.Client
	// Live reads past the cache.
	Live     client.Reader
	Recorder record.EventRecorder
	// Proxmox returns the platform client; nil means platformClient.
	Proxmox func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error)
	// Volumes asks a cluster for its PersistentVolumes.
	Volumes *RetainedVolumes
}

// recheckRefused is how often a refused request is checked again: what
// refused it (a node, a storage, the tenant's VMIDs) may since have changed.
const recheckRefused = 10 * time.Minute

// errRefused is a request the operator will not carry out as it stands.
type errRefused struct{ why string }

func (e errRefused) Error() string { return e.why }

// errVoid is a request that counts no longer: its cluster is being deleted,
// or gone. What the cluster says of its volumes after that decides which of
// them stay (decision 0045), and this request may be older.
type errVoid struct{ gone bool }

func (e errVoid) Error() string { return "the cluster that asked is being deleted or gone" }

// stands returns errVoid unless the cluster that asked may still have its
// volumes deleted. uid is empty in a request from before guards gave it.
func (r *VolumeDeletionReconciler) stands(ctx context.Context, ns, cluster, uid string) error {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	err := r.Live.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster}, c)
	switch {
	case apierrors.IsNotFound(err):
		return errVoid{gone: true}
	case err != nil:
		return err
	case uid != "" && string(c.GetUID()) != uid:
		return errVoid{gone: true}
	case !c.GetDeletionTimestamp().IsZero():
		return errVoid{}
	}
	return nil
}

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;update;patch;delete

// Reconcile carries out one request.
func (r *VolumeDeletionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cm corev1.ConfigMap
	if err := r.Get(ctx, req.NamespacedName, &cm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if cm.Labels[volumeguard.LabelVolumeDelete] == "" {
		return ctrl.Result{}, nil
	}
	id, cluster := cm.Data[volumeguard.KeyVolumeID], cm.Labels[volumeguard.LabelVolumeDelete]
	err := r.deleteVolume(ctx, cm.Namespace, cluster, cm.Data[volumeguard.KeyClusterUID], id)
	if void, ok := errors.AsType[errVoid](err); ok {
		// The cleanup removes the requests of a cluster that is being
		// deleted. One without a cluster came too late for that.
		if void.gone {
			return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, &cm))
		}
		return ctrl.Result{}, nil
	}
	var refused errRefused
	switch {
	case errors.Is(err, errBusy):
		return ctrl.Result{RequeueAfter: policiesRetry}, nil
	case errors.As(err, &refused):
		why := refused.why + "; kurnik checks again every 10 minutes. An admin who removes the cause, " +
			"or decides the volume stays, may delete this ConfigMap"
		if cm.Annotations[volumeguard.AnnotationRefused] == why {
			return ctrl.Result{RequeueAfter: recheckRefused}, nil
		}
		r.Recorder.Eventf(&cm, corev1.EventTypeWarning, "VolumeNotDeleted", "volume %s: %s", id, refused.why)
		if cm.Annotations == nil {
			cm.Annotations = map[string]string{}
		}
		cm.Annotations[volumeguard.AnnotationRefused] = why
		return ctrl.Result{RequeueAfter: recheckRefused}, r.Update(ctx, &cm)
	case err != nil:
		// No longer refused, but not done yet: drop a stale reason.
		if cm.Annotations[volumeguard.AnnotationRefused] != "" {
			delete(cm.Annotations, volumeguard.AnnotationRefused)
			if uerr := r.Update(ctx, &cm); uerr != nil {
				return ctrl.Result{}, uerr
			}
		}
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("deleted a released volume", "namespace", cm.Namespace,
		"cluster", cm.Labels[volumeguard.LabelVolumeDelete], "volume", id)
	return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, &cm))
}

// deleteVolume deletes volume id, region/zone/storage/disk, of the tenant
// whose namespace ns is, for a cluster of that namespace. A volume that is
// gone already is no error.
func (r *VolumeDeletionReconciler) deleteVolume(ctx context.Context, ns, cluster, uid, id string) error {
	if err := r.stands(ctx, ns, cluster, uid); err != nil {
		return err
	}
	t, env, err := tenantOfNamespace(ctx, r.Client, ns)
	if err != nil {
		return err
	}
	d, err := diskToDelete(t, env, id)
	if err != nil {
		return err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return err
	}
	newClient := r.Proxmox
	if newClient == nil {
		newClient = r.platformClient
	}
	px, err := newClient(ctx, env)
	if err != nil {
		return err
	}
	vm, err := usedBy(ctx, px, t, d.volid, d.owner)
	if err != nil {
		return err
	}
	if vm != 0 {
		// The CSI provisioner deletes only detached volumes; a VM that
		// still holds this one is a request to retry, not to refuse.
		return fmt.Errorf("volume %s: %w", d.volid, errInUse{vm})
	}
	kept, err := r.taken(ctx, ns, cluster, uid, d)
	if err != nil {
		return err
	}
	// Asked again, as late as possible: the checks above take a while.
	if err := r.stands(ctx, ns, cluster, uid); err != nil {
		return err
	}
	// Through the cluster's placeholder VM, the volume's owner: that needs
	// no right on the whole storage (decision 0030, point 3).
	if err := px.DeleteThroughPlaceholder(ctx, d.owner, installationTag(inst.ID), d.node, d.volid); err != nil {
		return fmt.Errorf("deleting volume %s: %w", d.volid, err)
	}
	if kept != nil {
		return client.IgnoreNotFound(r.Delete(ctx, kept))
	}
	return nil
}

// taken returns the RetainedVolume of a disk that outlived its cluster, nil if
// there is none. A request for one counts only while the cluster that asked
// has it, and if that cluster still says Delete now: the volume may have gone
// to another cluster and back since.
func (r *VolumeDeletionReconciler) taken(ctx context.Context, ns, cluster, uid string, d disk) (*kurnikv1.RetainedVolume, error) {
	var l kurnikv1.RetainedVolumeList
	if err := r.Live.List(ctx, &l, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(l.Items, func(v kurnikv1.RetainedVolume) bool {
		s := &v.Status
		return s.VolumeID == d.volid && (s.ProxmoxNode == d.node || s.ProxmoxNode == "" || d.node == "")
	})
	if i < 0 {
		return nil, nil
	}
	v := &l.Items[i]
	if uid == "" || string(v.Status.ClusterUID) != uid || v.Status.ReleasingSince != nil || v.Spec.ClusterName != cluster {
		return nil, errVoid{gone: true}
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Live.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster}, c); err != nil {
		return nil, err
	}
	pvs, err := r.Volumes.naming(ctx, c, d.volid)
	if err != nil {
		return nil, fmt.Errorf("asking cluster %s for the reclaim policy of volume %s: %w", cluster, d.volid, err)
	}
	if len(pvs) == 0 || slices.ContainsFunc(pvs, func(p namingVolume) bool { return p.policy != corev1.PersistentVolumeReclaimDelete }) {
		return nil, errVoid{gone: true}
	}
	// The question took a while: the owner may have taken the volume away.
	var now kurnikv1.RetainedVolume
	if err := r.Live.Get(ctx, client.ObjectKeyFromObject(v), &now); err != nil {
		return nil, err
	}
	if now.ResourceVersion != v.ResourceVersion {
		return nil, fmt.Errorf("RetainedVolume %s has changed meanwhile", v.Name)
	}
	return v, nil
}

func (r *VolumeDeletionReconciler) platformClient(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error) {
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	return platformClient(ctx, r.Client, inst, env, nil)
}

// usedBy returns a VM of the tenant whose configuration holds volid, or 0.
// The CSI plugin attaches volumes only to the tenant's VMs. The placeholder,
// the volume's owner, is skipped: it holds a volume only while deleting it.
func usedBy(ctx context.Context, px VolumeAPI, t *kurnikv1.Tenant, volid string, placeholder int) (int, error) {
	rng := t.Status.Proxmox.VMIDRange
	if rng == nil {
		return 0, fmt.Errorf("tenant %s has no VMID range yet", t.Name)
	}
	var vms []struct {
		VMID int    `json:"vmid"`
		Node string `json:"node"`
		Type string `json:"type"`
	}
	if err := px.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &vms); err != nil {
		return 0, err
	}
	for _, v := range vms {
		if v.Type != "qemu" || v.VMID < rng.Start || v.VMID > rng.End || v.VMID == placeholder {
			continue
		}
		// The configuration with pending changes, and as it runs now: a
		// disk being unplugged is in the second until it is gone.
		path := "/nodes/" + url.PathEscape(v.Node) + "/qemu/" + strconv.Itoa(v.VMID) + "/config"
		for _, q := range []url.Values{nil, {"current": {"1"}}} {
			var conf map[string]any
			if err := px.Get(ctx, path, q, &conf); err != nil {
				return 0, err
			}
			for _, val := range conf {
				s, ok := val.(string)
				if ok && (s == volid || strings.HasPrefix(s, volid+",")) {
					return v.VMID, nil
				}
			}
		}
	}
	return 0, nil
}

// tenantOfNamespace reads the Tenant whose namespace ns is, and its
// environment.
func tenantOfNamespace(ctx context.Context, c client.Client, ns string) (*kurnikv1.Tenant, *kurnikv1.ProxmoxEnvironment, error) {
	var n corev1.Namespace
	if err := c.Get(ctx, client.ObjectKey{Name: ns}, &n); err != nil {
		return nil, nil, err
	}
	tenant := n.Labels[LabelTenant]
	if tenant == "" || TenantNamespace(tenant) != ns {
		return nil, nil, errRefused{fmt.Sprintf("namespace %s belongs to no tenant", ns)}
	}
	var t kurnikv1.Tenant
	if err := c.Get(ctx, client.ObjectKey{Name: tenant}, &t); err != nil {
		return nil, nil, fmt.Errorf("reading tenant %s: %w", tenant, err)
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := c.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return nil, nil, err
	}
	return &t, &env, nil
}

// SetupWithManager watches the requests, ConfigMaps labelled
// kurnik.run/volume-delete.
func (r *VolumeDeletionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	isRequest := predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetLabels()[volumeguard.LabelVolumeDelete] != ""
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}, builder.WithPredicates(isRequest)).
		// A cluster that answers slowly must not hold up all others.
		WithOptions(controller.Options{MaxConcurrentReconciles: questions}).
		Named("volume-deletion").
		Complete(r)
}
