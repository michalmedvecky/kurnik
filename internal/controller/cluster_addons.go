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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// Images of the Proxmox controllers that run per cluster in the management
// cluster (decision 0010: Proxmox tokens never enter a tenant's cluster).
// The node half of the CSI plugin runs in the tenant cluster from the
// cluster's add-on set and holds no Proxmox credentials.
//
// Images are pinned by the digest of the index for all platforms; the tag is
// for the reader. Those of registry.k8s.io are in the promotion manifests of
// github.com/kubernetes/k8s.io.
var (
	ImageCCM = "ghcr.io/sergelogvinov/proxmox-cloud-controller-manager:v0.16.1" +
		"@sha256:474dbfd3be5c2e0866e520bc6ddb60b7accef554ca7401488eee35252cdf8734"
	ImageCSI = "ghcr.io/sergelogvinov/proxmox-csi-controller:v0.23.0" +
		"@sha256:11dcf6c087015b3df5db17fe47bd7a6e499a15471cdbbfdfd53ab52dab83399b"
	ImageAttacher = "registry.k8s.io/sig-storage/csi-attacher:v4.13.0" +
		"@sha256:d1a26170efed45491074ca4545c81844eee2b9043fb885ac01fb4aed6f8b72d2"
	ImageProvisioner = "registry.k8s.io/sig-storage/csi-provisioner:v6.4.0" +
		"@sha256:6ebe60fd8ed67a7f8a90d34402e9e706b274e53612d6fa5fbb8285728db622e2"
	ImageResizer = "registry.k8s.io/sig-storage/csi-resizer:v2.3.0" +
		"@sha256:48fb3deb93cd848e3c8998b6368f4322c93bb5ce4a90d1307b6dda0dbefb9a0e"
)

// ClusterControllersReconciler runs the Proxmox cloud controller and the CSI
// controller of every granted Cluster next to it, in the tenant namespace,
// with the tenant's own tokens and the cluster's kubeconfig.
type ClusterControllersReconciler struct {
	client.Client
	// VolumeGuardImage is the image of the volume guard, which sits in
	// front of each CSI controller (decision 0011).
	VolumeGuardImage string
	Recorder         record.EventRecorder
	// Placeholders returns the Proxmox client that makes and removes
	// placeholder VMs; nil means the platform client of env (tests
	// replace it).
	Placeholders func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error)
	// WakeTenant, when set, reconciles a Tenant at once. It is called the
	// first time this process sees a cluster's placeholder, so that the
	// tenant controller grants the CSI user that VMID, which it does only
	// once the VMID holds a VM (decision 0030).
	WakeTenant func(tenant string)
	// Volumes, when set, is told each cluster's kubeconfig, for the time when
	// the cluster is deleted.
	Volumes *RetainedVolumes
	woken   sync.Map // controller VMID -> struct{}
}

// PlaceholderAPI is the part of the Proxmox client that keeps a cluster's
// placeholder VM (decision 0030, point 2).
type PlaceholderAPI interface {
	EnsurePlaceholder(ctx context.Context, nodes, storages []string, p proxmox.Placeholder, adopt bool) error
	DeletePlaceholder(ctx context.Context, p proxmox.Placeholder, nodes, storages []string, adopt bool,
		remove func(volid string) bool) (deleted []string, stay []proxmox.OwnedVolume, err error)
	MarkLostVolumes(ctx context.Context, nodes, storages []string, p proxmox.Placeholder, adopt bool) error
}

// placeholderOf is the placeholder VM of a cluster: its name and pool come
// from the installation and the Tenant, never from the Cluster.
func placeholderOf(inst Installation, tenant, cluster string, vmid int) proxmox.Placeholder {
	return proxmox.Placeholder{VMID: vmid, Name: proxmox.PlaceholderName(inst.Prefix(), tenant, cluster),
		Pool: proxmox.VolumeOwnerPool(inst.Prefix()), Tag: installationTag(inst.ID)}
}

// ownedPlaceholder is placeholderOf with the UIDs that go into its notes.
func ownedPlaceholder(inst Installation, t *kurnikv1.Tenant, cluster, clusterUID string, vmid int) proxmox.Placeholder {
	p := placeholderOf(inst, t.Name, cluster, vmid)
	p.Owner = proxmox.PlaceholderOwner{Tenant: t.Name, TenantUID: string(t.UID), Cluster: cluster, ClusterUID: clusterUID}
	return p
}

func (r *ClusterControllersReconciler) placeholders(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) {
	if r.Placeholders != nil {
		return r.Placeholders(ctx, env)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	return platformClient(ctx, r.Client, inst, env, nil)
}

// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile keeps the controllers of one Cluster in place.
func (r *ClusterControllersReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		if apierrors.IsNotFound(err) {
			r.Volumes.forgetKubeconfig(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	ann := c.GetAnnotations()
	tenantName := c.GetLabels()[LabelTenant]
	if !c.GetDeletionTimestamp().IsZero() {
		return r.cleanup(ctx, c)
	}
	if ann[AnnotationGranted] != valueTrue || tenantName == "" {
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(c, FinalizerVolumes) {
		if err := r.Update(ctx, c); err != nil {
			return ctrl.Result{}, err
		}
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var vars []any
	vars, _, _ = unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var kv struct {
		EnvironmentName string   `json:"environmentName"`
		Storage         []string `json:"storage"`
	}
	variable(vars, "kurnik", &kv)
	controllerVMID, _ := strconv.Atoi(ann[AnnotationControllerVMID])
	if r.VolumeGuardImage == "" {
		r.event(c, "VolumeGuardMissing", "kurnik starts no CSI controller for this cluster, so its volumes are not "+
			"provisioned: the operator runs without --volume-guard-image. Install with kurnik init, which sets it.")
		return ctrl.Result{}, nil
	}
	// The guard is the boundary between clusters' volumes, so it checks
	// the VMID like the cleanup does, not only the webhook.
	if cr := t.Status.Proxmox.ControllerVMIDs; cr == nil || controllerVMID < cr.Start || controllerVMID > cr.End {
		r.event(c, "VolumeGuardMissing", fmt.Sprintf("kurnik starts no CSI controller for this cluster: its controller "+
			"VMID %d is not one of tenant %s's; see the annotation %s", controllerVMID, t.Name, AnnotationControllerVMID))
		return ctrl.Result{}, nil
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return ctrl.Result{}, err
	}
	nodes := env.Spec.Nodes
	if len(nodes) == 0 {
		nodes = env.Status.Nodes
	}
	if len(nodes) == 0 {
		r.event(c, "VolumeGuardMissing", "kurnik starts no CSI controller for this cluster yet: environment "+
			env.Name+" lists no Proxmox node, so the volume guard could not count the tenant's volumes")
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	// Made before the control plane is up, so the VMID is taken early.
	stop, phErr, err := r.placeholder(ctx, c, &t, &env, nodes, controllerVMID)
	if stop != nil || err != nil {
		return *stopOr(stop), err
	}
	// The kubeconfig appears once the control plane is initialised.
	var kc corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-kubeconfig"}, &kc); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	r.Volumes.keepKubeconfig(c, kc.Data["value"])
	guard := guardSpec{Image: r.VolumeGuardImage, VMID: controllerVMID, Storages: tenantStorages(&t, &env),
		Tenant: t.Name, Controllers: *t.Status.Proxmox.ControllerVMIDs, Nodes: nodes, Namespace: c.GetNamespace(), ClusterUID: c.GetUID()}

	// Before the guard that needs it: the tenant's own reconcile may be held up
	// long before it gets there.
	if err := ensureGuardRole(ctx, r.Client, &t, c.GetNamespace()); err != nil {
		return ctrl.Result{}, err
	}
	owner := metav1.OwnerReference{
		APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster,
		Name: c.GetName(), UID: c.GetUID(), Controller: new(true),
	}
	for _, comp := range []string{proxmox.ComponentCCM, proxmox.ComponentCSI} {
		var tok corev1.Secret
		if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: SecretName(comp)}, &tok); err != nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, client.IgnoreNotFound(err)
		}
		conf, err := cloudConfig(comp, &tok, kv.EnvironmentName, controllerVMID)
		if err != nil {
			return ctrl.Result{}, err
		}
		ca := tok.Data[keyRootCA]
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + "-proxmox-" + comp}}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sec, func() error {
			sec.Labels = map[string]string{LabelTenant: tenantName, LabelClusterName: c.GetName()}
			sec.OwnerReferences = []metav1.OwnerReference{owner}
			sec.Data = map[string][]byte{"config.yaml": conf}
			if len(ca) > 0 {
				sec.Data[proxmoxCAFile] = ca
			}
			return nil
		}); err != nil {
			return ctrl.Result{}, err
		}
		dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + "-proxmox-" + comp}}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
			dep.Labels = map[string]string{LabelTenant: tenantName, LabelClusterName: c.GetName()}
			dep.OwnerReferences = []metav1.OwnerReference{owner}
			sel := map[string]string{labelAppName: "proxmox-" + comp, labelInstance: c.GetName()}
			dep.Spec.Replicas = ptr.To[int32](1)
			dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: sel}
			dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
			dep.Spec.Template.Labels = sel
			dep.Spec.Template.Annotations = map[string]string{"kurnik.run/config-hash": hash(conf)}
			dep.Spec.Template.Spec = controllerPod(comp, c.GetName(), guard)
			if len(ca) > 0 {
				dep.Spec.Template.Annotations["kurnik.run/ca-hash"] = hash(ca)
				trustProxmoxCA(&dep.Spec.Template.Spec)
			}
			return nil
		}); err != nil {
			return ctrl.Result{}, err
		}
	}
	if phErr != nil {
		return ctrl.Result{}, phErr
	}
	logf.FromContext(ctx).V(1).Info("cluster controllers in place", "cluster", req.NamespacedName)
	// Again now and then: a placeholder deleted by hand, or a foreign VM
	// on the VMID, is noticed without a change to the Cluster.
	return ctrl.Result{RequeueAfter: placeholderRecheck}, nil
}

// placeholderRecheck is how often a cluster's placeholder VM is checked.
const placeholderRecheck = 10 * time.Minute

func stopOr(r *ctrl.Result) *ctrl.Result {
	if r == nil {
		return &ctrl.Result{}
	}
	return r
}

// placeholder makes sure the cluster's placeholder VM is there; it owns the
// cluster's volumes on Proxmox, and without it the CSI controller would name
// volumes after a VMID someone else may use. stop, when set, ends Reconcile
// with that result. soft is an error to return only after the controllers'
// configuration is updated: Proxmox not answering must not hold back new
// tokens of controllers that run already, whose placeholder was made
// before; a cluster whose CSI controller does not run yet waits for it.
func (r *ClusterControllersReconciler) placeholder(ctx context.Context, c *unstructured.Unstructured,
	t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment, nodes []string, vmid int) (stop *ctrl.Result, soft, err error) {
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, nil, err
	}
	ph, err := r.placeholders(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	adopt, err := r.hadCSI(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	phErr := ph.EnsurePlaceholder(ctx, nodes, env.Spec.Storage, ownedPlaceholder(inst, t, c.GetName(), string(c.GetUID()), vmid), adopt)
	csi := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + "-proxmox-csi"}}
	switch {
	case phErr == nil:
		if _, seen := r.woken.LoadOrStore(vmid, struct{}{}); !seen && r.WakeTenant != nil {
			r.WakeTenant(t.Name)
		}
		return nil, nil, nil
	case errors.Is(phErr, proxmox.ErrForeignVM):
		// The VMID is not, or no longer, the cluster's own: no CSI
		// controller may name volumes after it.
		if err := r.Delete(ctx, csi); client.IgnoreNotFound(err) != nil {
			return nil, nil, err
		}
		r.event(c, "PlaceholderBlocked", fmt.Sprintf("kurnik runs no CSI controller for this cluster: its "+
			"controller VMID %d holds a VM kurnik did not make (%v). Free that VMID on Proxmox, or remove the "+
			"VMID from the environment's range.", vmid, phErr))
		return &ctrl.Result{RequeueAfter: 5 * time.Minute}, nil, nil
	case errors.Is(phErr, proxmox.ErrOrphanVolumes):
		// Only a cluster that never ran a CSI controller gets here, so no
		// controller of its own is running.
		r.event(c, "PlaceholderBlocked", fmt.Sprintf("kurnik starts no CSI controller for this new cluster: its "+
			"controller VMID %d already owns volumes (%v), which the cluster would take over. They may hold data "+
			"of another cluster: an admin finds out whose they are before anything else, and either frees the VMID "+
			"or removes it from the environment's range. kurnik deletes nothing here.", vmid, phErr))
		return &ctrl.Result{RequeueAfter: 5 * time.Minute}, nil, nil
	default:
		err := r.Get(ctx, client.ObjectKeyFromObject(csi), csi)
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("placeholder VM of cluster %s: %w", c.GetName(), phErr),
				client.IgnoreNotFound(err))
		}
		return nil, fmt.Errorf("placeholder VM of cluster %s: %w", c.GetName(), phErr), nil
	}
}

// hadCSI tells whether kurnik configured a CSI controller for this very
// Cluster before: its configuration Secret, owned by the Cluster's UID. Its
// volumes on the controller VMID are then its own, also those made before
// placeholder VMs existed. Tenant owners cannot write Secrets, and the
// Secret goes with the Cluster.
func (r *ClusterControllersReconciler) hadCSI(ctx context.Context, c *unstructured.Unstructured) (bool, error) {
	var sec corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-proxmox-csi"}, &sec)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(sec.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == c.GetUID() }), nil
}

// Volumes of the controllers' pods.
const (
	kubeconfigVolume  = "kubeconfig"
	cloudConfigVolume = "cloud-config"
)

// FinalizerVolumes keeps a Cluster until its CSI volumes are deleted.
const FinalizerVolumes = "kurnik.run/volumes"

// cleanup deletes the cluster's CSI volumes once all its machines are gone,
// except those that its user wants to keep, which get a RetainedVolume each.
// Volumes are owned by the cluster's controller VMID, so nothing else can
// match. The platform token does it: the CSI token cannot delete on a shared
// storage without reaching every tenant's disks (spike S2/S3 finding).
func (r *ClusterControllersReconciler) cleanup(ctx context.Context, c *unstructured.Unstructured) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(c, FinalizerVolumes) {
		return ctrl.Result{}, nil
	}
	if machines, err := machinesOf(ctx, r.Client, c); err != nil {
		return ctrl.Result{}, err
	} else if machines > 0 {
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	// VolumePolicyReconciler asks the cluster, and gives up in the end.
	policies, err := r.settledPolicies(ctx, c)
	if err != nil {
		return ctrl.Result{}, err
	} else if policies == nil {
		return ctrl.Result{RequeueAfter: policiesRetry}, nil
	}
	// The CSI controller goes first, with its pods, so that it makes no
	// volume after the placeholder's volumes are listed.
	csi := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + "-proxmox-csi"}}
	if err := r.Delete(ctx, csi, client.PropagationPolicy(metav1.DeletePropagationForeground)); err == nil {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	vmid, _ := strconv.Atoi(c.GetAnnotations()[AnnotationControllerVMID])
	if vmid > 0 {
		deleted, retained, err := r.deleteVolumes(ctx, c, vmid, policies)
		if len(deleted) > 0 {
			r.normalEvent(c, "VolumesDeleted", fmt.Sprintf("kurnik deleted %d volumes of this cluster: %s.",
				len(deleted), strings.Join(deleted, ", ")))
		}
		if len(retained) > 0 {
			r.normalEvent(c, "VolumesRetained", fmt.Sprintf("%d volumes of this cluster stay and count against the quota: %s. "+
				"See them with: kubectl -n %s get retainedvolumes", len(retained), listed(retained), c.GetNamespace()))
		}
		switch {
		case errors.Is(err, proxmox.ErrForeignVM):
			// The VM on the VMID is not kurnik's, so its volumes are not
			// the cluster's to delete; the cluster need not wait for them.
			r.event(c, "VolumesNotDeleted", fmt.Sprintf("kurnik deleted none of this cluster's volumes: %v. "+
				"Volumes named vm-%d-... are left to whoever owns that VM.", err, vmid))
		case errors.Is(err, proxmox.ErrOrphanVolumes):
			// Somebody else's perhaps: no RetainedVolume gives them to this
			// tenant, and no other cluster of it gets the VMID.
			t, _, terr := tenantOfNamespace(ctx, r.Client, c.GetNamespace())
			if terr != nil {
				return ctrl.Result{}, terr
			}
			if err := holdControllerVMID(ctx, r.Client, t.Name, vmid); err != nil {
				return ctrl.Result{}, err
			}
			r.event(c, "VolumesNotDeleted", fmt.Sprintf("kurnik deleted no volumes: %v. Nothing says that they are this "+
				"cluster's. A platform administrator finds out whose they are.", err))
		case apierrors.IsConflict(err):
			// Somebody changed a RetainedVolume just now: look at it again.
			return ctrl.Result{RequeueAfter: policiesRetry}, nil
		case err != nil:
			// The cluster stays until its volumes are gone, so say why
			// (issue #78): the owner sees the events, not the operator log.
			r.event(c, "VolumeCleanupFailed", fmt.Sprintf("kurnik cannot yet delete this cluster's volumes: %v. "+
				"The cluster stays until they are deleted; kurnik retries.", err))
			return ctrl.Result{}, err
		}
	}
	// Requests to delete a volume of the cluster are moot once its volumes
	// are gone, refused ones included (decision 0027).
	var reqs corev1.ConfigMapList
	if err := r.List(ctx, &reqs, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{volumeguard.LabelVolumeDelete: c.GetName()}); err != nil {
		return ctrl.Result{}, err
	}
	for i := range reqs.Items {
		if err := r.Delete(ctx, &reqs.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	// Cluster API checks the whole cluster against its class on this
	// update too: a field the class no longer declares would keep the
	// cluster from going.
	if ok, err := classTakesNodePrefixes(ctx, r.Client, c); err != nil {
		return ctrl.Result{}, err
	} else if !ok {
		// A failure here shows as Cluster API's refusal of the Update.
		dropUndeclaredNodePrefixes(c)
	}
	controllerutil.RemoveFinalizer(c, FinalizerVolumes)
	if err := r.Update(ctx, c); err != nil {
		return ctrl.Result{}, err
	}
	r.Volumes.forgetKubeconfig(client.ObjectKeyFromObject(c))
	// One that stays after a failure here is replaced by the next cluster of
	// this name.
	answer := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: volumePoliciesName(c.GetName())}}
	return ctrl.Result{}, client.IgnoreNotFound(r.Delete(ctx, answer))
}

// deleteVolumes deletes the volumes owned by the cluster's controller VMID
// that policies allows, and makes a RetainedVolume for each of the others.
// Everything that decides what is deleted comes from the Tenant and the
// ProxmoxEnvironment, never from the Cluster, which its owner may edit: the
// VMID must be one of the tenant's controller VMIDs, and the storages are the
// tenant's that the environment also lists.
func (r *ClusterControllersReconciler) deleteVolumes(ctx context.Context, c *unstructured.Unstructured,
	vmid int, policies *VolumePolicies) (deleted, retained []string, err error) {
	t, env, err := tenantOfNamespace(ctx, r.Client, c.GetNamespace())
	if err != nil {
		return nil, nil, fmt.Errorf("not deleting volumes of VMID %d: %w", vmid, err)
	}
	cr := t.Status.Proxmox.ControllerVMIDs
	if cr == nil || vmid < cr.Start || vmid > cr.End {
		return nil, nil, fmt.Errorf("controller VMID %d is not one of tenant %s's; not deleting its volumes", vmid, t.Name)
	}
	storages, nodes := searchedStorages(t, env), searchedNodes(t, env)
	if len(env.Status.Nodes) == 0 {
		return nil, nil, fmt.Errorf("environment %s lists no Proxmox node", env.Name)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, nil, err
	}
	px, err := r.placeholders(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	// The volumes on the tenant's storages go one by one through the
	// placeholder's configuration, then the placeholder if none stays. What
	// was deleted before a failure is reported too.
	ph := ownedPlaceholder(inst, t, c.GetName(), string(c.GetUID()), vmid)
	// Volumes on the VMID are this cluster's if its CSI controller ran, or if
	// the placeholder says so.
	adopt, err := r.hadCSI(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	if policies.maybeOn(lostWithVolumes(t)) {
		if err := giveUpLost(ctx, r.Client, px, t, env, ph, adopt); err != nil {
			return nil, nil, err
		}
	}
	// Those that it took over from an earlier cluster, too.
	kept, err := r.settleTaken(ctx, c, policies)
	if err != nil {
		return nil, nil, err
	}
	deleted, stay, err := px.DeletePlaceholder(ctx, ph, nodes, storages, adopt, policies.removable)
	if err == nil {
		// The next cluster on this VMID gets a new placeholder, whose
		// grant the tenant must make again: wake it then too.
		r.woken.Delete(vmid)
	}
	if len(deleted) > 0 {
		logf.FromContext(ctx).Info("deleted the cluster's volumes", "cluster", c.GetName(), "volumes", deleted)
	}
	retained = kept
	for _, v := range stay {
		name, rerr := retainVolume(ctx, r.Client, c.GetNamespace(), ph.Owner, v, policies.Disks[v.VolID].Volume)
		if terminating(rerr) {
			// Nothing can be made in a namespace that is being deleted. The
			// volume stays on Proxmox all the same, with its placeholder.
			logf.FromContext(ctx).Info("a volume stays without a RetainedVolume", "cluster", c.GetName(), "volume", v.VolID)
			name, rerr = diskOfVolume(v.VolID), nil
		}
		if rerr != nil {
			return deleted, nil, errors.Join(err, rerr)
		}
		retained = append(retained, name)
	}
	return deleted, retained, err
}

func (r *ClusterControllersReconciler) normalEvent(c *unstructured.Unstructured, reason, msg string) {
	logf.Log.Info(msg, "cluster", c.GetName(), "namespace", c.GetNamespace())
	if r.Recorder != nil {
		r.Recorder.Event(c, corev1.EventTypeNormal, reason, msg)
	}
}

func (r *ClusterControllersReconciler) event(c *unstructured.Unstructured, reason, msg string) {
	logf.Log.Info(msg, "cluster", c.GetName(), "namespace", c.GetNamespace())
	if r.Recorder != nil {
		r.Recorder.Event(c, corev1.EventTypeWarning, reason, msg)
	}
}

// tenantStorages are the tenant's storages that its environment also
// lists: never what a Cluster, which its owner may edit, says.
func tenantStorages(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment) []string {
	storages := make([]string, 0, len(t.Spec.Storage))
	for _, st := range t.Spec.Storage {
		if slices.Contains(env.Spec.Storage, st) {
			storages = append(storages, st)
		}
	}
	return storages
}

// guardSpec is what the volume guard of one cluster enforces.
type guardSpec struct {
	Image       string
	VMID        int
	Storages    []string
	Tenant      string
	Controllers kurnikv1.Range
	Nodes       []string
	// Namespace is the tenant namespace, where the guard asks for deletions.
	Namespace  string
	ClusterUID types.UID
}

// cloudConfig is the config file both Proxmox controllers read.
func cloudConfig(comp string, tok *corev1.Secret, region string, controllerVMID int) ([]byte, error) {
	url := strings.TrimRight(string(tok.Data[keyURL]), "/")
	if !strings.HasSuffix(url, "/api2/json") {
		url += "/api2/json"
	}
	features := map[string]any{"provider": "capmox"}
	if comp == "csi" {
		if controllerVMID == 0 {
			return nil, fmt.Errorf("cluster has no controller VMID")
		}
		features["controllerVmID"] = controllerVMID // the key the plugin reads; its config.md says controllerVMID
	}
	return yaml.Marshal(map[string]any{
		"features": features,
		"clusters": []any{map[string]any{
			keyURL:         url,
			keyInsecure:    string(tok.Data[keyInsecure]) == valueTrue,
			"token_id":     string(tok.Data["token"]),
			"token_secret": string(tok.Data["secret"]),
			"region":       region,
		}},
	})
}

// proxmoxCAFile is the CA of the Proxmox API in the Secret with the
// controllers' config, mounted beside it.
const proxmoxCAFile = "root_ca.pem"

// trustProxmoxCA makes the containers that talk to Proxmox, those that mount
// the cloud config, verify its certificate against the environment's CA. The
// cloud controller manager has no option for a CA; all of them are Go programs
// that verify against the system's roots, and Go reads those from this file.
func trustProxmoxCA(spec *corev1.PodSpec) {
	for i := range spec.Containers {
		c := &spec.Containers[i]
		if slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == cloudConfigVolume }) {
			c.Env = append(c.Env, corev1.EnvVar{Name: "SSL_CERT_FILE", Value: "/etc/proxmox/" + proxmoxCAFile},
				// Without it the image's public CAs, in Go's default
				// directories, would count too.
				corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/proxmox"})
		}
	}
}

func controllerPod(comp, cluster string, guard guardSpec) corev1.PodSpec {
	kubeconfig := "/etc/kubernetes/kubeconfig"
	restricted := &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		ReadOnlyRootFilesystem:   new(true),
		RunAsNonRoot:             new(true),
		RunAsUser:                ptr.To[int64](65532),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
	mounts := []corev1.VolumeMount{
		{Name: kubeconfigVolume, MountPath: "/etc/kubernetes", ReadOnly: true},
		{Name: cloudConfigVolume, MountPath: "/etc/proxmox", ReadOnly: true},
	}
	volumes := []corev1.Volume{
		{Name: kubeconfigVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: cluster + "-kubeconfig", Items: []corev1.KeyToPath{{Key: "value", Path: kubeconfigVolume}},
		}}},
		{Name: cloudConfigVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: cluster + "-proxmox-" + comp,
		}}},
	}
	container := func(name, image string, args ...string) corev1.Container {
		return corev1.Container{
			Name: name, Image: image, Args: args, SecurityContext: restricted, VolumeMounts: mounts,
		}
	}
	spec := corev1.PodSpec{
		AutomountServiceAccountToken: new(false),
		EnableServiceLinks:           new(false),
		Volumes:                      volumes,
	}
	if comp == "ccm" {
		spec.Containers = []corev1.Container{container("cloud-controller-manager", ImageCCM,
			"--v=2",
			"--cloud-provider=proxmox",
			"--cloud-config=/etc/proxmox/config.yaml",
			"--controllers=cloud-node,cloud-node-lifecycle",
			"--kubeconfig="+kubeconfig,
			"--authentication-kubeconfig="+kubeconfig,
			"--authorization-kubeconfig="+kubeconfig,
			"--leader-elect-resource-namespace=kube-system",
			"--leader-elect-resource-name=cloud-controller-manager-proxmox",
			"--secure-port=10258",
			"--authorization-always-allow-paths=/healthz,/livez,/readyz,/metrics",
		)}
		return spec
	}
	// The sidecars call the volume guard on /csi; only the guard reaches
	// the CSI controller, on /plugin.
	sock := "--csi-address=unix:///csi/csi.sock"
	common := []string{"--v=2", sock, "--kubeconfig=" + kubeconfig, "--timeout=" + csiCallTime.String(),
		"--leader-election", "--leader-election-namespace=kube-system"}
	// Only the guard mounts the service account's token.
	spec.ServiceAccountName = VolumeGuardServiceAccount
	spec.Volumes = append(spec.Volumes,
		corev1.Volume{Name: "guard-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To[int64](3600)}},
				{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
					Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
				{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{
					{Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}}}},
			}}}},
		corev1.Volume{Name: "socket-dir", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		corev1.Volume{Name: "plugin-dir", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	socketMount := corev1.VolumeMount{Name: "socket-dir", MountPath: "/csi"}
	pluginMount := corev1.VolumeMount{Name: "plugin-dir", MountPath: "/plugin"}
	// The sidecars talk to the tenant cluster and the guard: they get the
	// kubeconfig and the socket, not the Proxmox token.
	withSock := func(ct corev1.Container) corev1.Container {
		ct.VolumeMounts = []corev1.VolumeMount{mounts[0], socketMount}
		return ct
	}
	plugin := container("csi-controller", ImageCSI, "-v=2", "--csi-address=unix:///plugin/csi.sock",
		"--cloud-config=/etc/proxmox/config.yaml", "--kubeconfig="+kubeconfig)
	plugin.VolumeMounts = append(append([]corev1.VolumeMount{}, plugin.VolumeMounts...), pluginMount)
	spec.Containers = []corev1.Container{
		plugin,
		{
			Name: "volume-guard", Image: guard.Image, Command: []string{"/volume-guard"},
			Args: []string{"--listen=/csi/csi.sock", "--upstream=unix:///plugin/csi.sock",
				"--controller-vmid=" + strconv.Itoa(guard.VMID), "--storages=" + strings.Join(guard.Storages, ","),
				"--tenant=" + guard.Tenant, "--nodes=" + strings.Join(guard.Nodes, ","),
				fmt.Sprintf("--controller-vmids=%d-%d", guard.Controllers.Start, guard.Controllers.End),
				"--proxmox-config=/etc/proxmox/config.yaml", "--namespace=" + guard.Namespace, "--cluster=" + cluster,
				"--cluster-uid=" + string(guard.ClusterUID)},
			// The guard reads the tenant's quota with its own account, and
			// Proxmox with the CSI token; it changes neither.
			SecurityContext: restricted, VolumeMounts: []corev1.VolumeMount{socketMount, pluginMount, mounts[1],
				{Name: "guard-token", MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true}},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"),
					corev1.ResourceMemory: resource.MustParse("16Mi")},
				Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
			},
		},
		withSock(container("csi-attacher", ImageAttacher, append(common, "--default-fstype=ext4")...)),
		withSock(provisioner(container("csi-provisioner", ImageProvisioner, append(common, "--default-fstype=ext4",
			"--feature-gates=Topology=true", "--enable-capacity", "--capacity-ownerref-level=-1")...))),
		withSock(container("csi-resizer", ImageResizer, append(common, "--handle-volume-inuse-error=false")...)),
	}
	return spec
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// provisioner publishes storage capacity in the tenant cluster: the CSIDriver
// asks the scheduler to check it. Outside that cluster the objects get no
// owner and live in kube-system.
func provisioner(c corev1.Container) corev1.Container {
	c.Env = []corev1.EnvVar{
		{Name: "NAMESPACE", Value: "kube-system"},
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
	}
	return c
}

// SetupWithManager sets up the controller with the Manager.
func (r *ClusterControllersReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	// The volume guard's storages come from the Tenant and the
	// environment: a change there reaches the guards at once.
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Owns(&appsv1.Deployment{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.secretToClusters)).
		Watches(&kurnikv1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.clustersOf),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&kurnikv1.ProxmoxEnvironment{}, handler.EnqueueRequestsFromMapFunc(r.clustersOf),
			builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, nodesChanged))).
		Named("cluster-controllers").
		Complete(r)
}

// nodesChanged passes an environment whose list of nodes changed: the
// volume guards read volumes on each.
var nodesChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, ok1 := e.ObjectOld.(*kurnikv1.ProxmoxEnvironment)
	n, ok2 := e.ObjectNew.(*kurnikv1.ProxmoxEnvironment)
	return ok1 && ok2 && !slices.Equal(o.Status.Nodes, n.Status.Nodes)
}}

// clustersOf lists the Clusters of a Tenant, or of every tenant for an
// environment.
func (r *ClusterControllersReconciler) clustersOf(ctx context.Context, o client.Object) []ctrl.Request {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkCluster.GroupVersion().WithKind("ClusterList"))
	opts := []client.ListOption{client.HasLabels{LabelTenant}}
	if _, ok := o.(*kurnikv1.Tenant); ok {
		opts = []client.ListOption{client.InNamespace(TenantNamespace(o.GetName())), client.MatchingLabels{LabelTenant: o.GetName()}}
	}
	if err := r.List(ctx, l, opts...); err != nil {
		logf.FromContext(ctx).Error(err, "listing clusters")
		return nil
	}
	reqs := make([]ctrl.Request, 0, len(l.Items))
	for _, c := range l.Items {
		reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&c)})
	}
	return reqs
}

// secretToClusters maps a kubeconfig Secret to its Cluster, and a tenant's
// CSI or cloud controller token to every cluster of the tenant: a rotated
// token reaches the controllers' copies at once (tenant_tokens.go).
func (r *ClusterControllersReconciler) secretToClusters(ctx context.Context, o client.Object) []ctrl.Request {
	if reqs := kubeconfigToCluster(ctx, o); reqs != nil {
		return reqs
	}
	t := o.GetLabels()[LabelTenant]
	if t == "" || o.GetNamespace() != TenantNamespace(t) ||
		(o.GetName() != SecretName(proxmox.ComponentCSI) && o.GetName() != SecretName(proxmox.ComponentCCM)) {
		return nil
	}
	return r.clustersOf(ctx, &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: t}})
}

// kubeconfigToCluster maps a CAPI kubeconfig Secret to its Cluster.
func kubeconfigToCluster(_ context.Context, o client.Object) []ctrl.Request {
	name, ok := strings.CutSuffix(o.GetName(), "-kubeconfig")
	if !ok || o.GetLabels()[LabelClusterName] != name {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
}
