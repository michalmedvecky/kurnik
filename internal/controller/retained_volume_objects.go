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
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// FinalizerRetainedVolume keeps a RetainedVolume until its disk is deleted.
const FinalizerRetainedVolume = "kurnik.run/retained-volume"

const (
	// recheckRetained is how often a retained disk is looked for on Proxmox,
	// recheckInUse how often one that a VM still holds.
	recheckRetained = 10 * time.Minute
	recheckInUse    = 30 * time.Second
)

// removable tells which disks the cluster's answer allows to delete with it.
func (p *VolumePolicies) removable(volid string) bool { return p.Answered && p.Disks[volid].Delete }

// maybeOn tells whether the cluster may have volumes on one of the storages.
func (p *VolumePolicies) maybeOn(storages []string) bool {
	if len(storages) == 0 || !p.Answered {
		return len(storages) > 0
	}
	for volid := range p.Disks {
		if storage, _, _ := strings.Cut(volid, ":"); slices.Contains(storages, storage) {
			return true
		}
	}
	return false
}

// diskOfVolume is the disk of storage:disk without directory and extension.
func diskOfVolume(volid string) string {
	_, disk, _ := strings.Cut(volid, ":")
	disk = disk[strings.LastIndex(disk, "/")+1:]
	for _, ext := range []string{".raw", ".qcow2", ".vmdk"} {
		if d, ok := strings.CutSuffix(disk, ext); ok {
			return d
		}
	}
	return disk
}

// retainedVolumeNames are the names an object for the disk may have: the
// disk's own, and one that no other disk has, for a disk whose name is no
// name for an object or is on two storages or nodes.
func retainedVolumeNames(v proxmox.OwnedVolume) []string {
	sum := sha256.Sum256([]byte(v.Node + "/" + v.VolID))
	owner, _ := proxmox.VolumeOwner(v.VolID)
	unique := fmt.Sprintf("vm-%d-%s", owner, hex.EncodeToString(sum[:8]))
	if disk := diskOfVolume(v.VolID); len(validation.IsDNS1123Subdomain(disk)) == 0 {
		return []string{disk, unique}
	}
	return []string{unique}
}

// retainVolume makes the object of a disk that outlives the cluster. It may run
// again for the same disk.
func retainVolume(ctx context.Context, c client.Client, ns string, from proxmox.PlaceholderOwner, v proxmox.OwnedVolume,
	d *VolumeDetails) (string, error) {
	want := kurnikv1.RetainedVolumeStatus{FromClusterName: from.Cluster, FromClusterUID: types.UID(from.ClusterUID), VolumeID: v.VolID, ProxmoxNode: v.Node,
		SizeGiB: ceilGiB(v.Size)}
	if d != nil {
		remember(&want, d)
	}
	setCond(&want.Conditions, 1, "Ready", true, "Retained", "")
	for _, name := range retainedVolumeNames(v) {
		o := &kurnikv1.RetainedVolume{}
		err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, o)
		if apierrors.IsNotFound(err) {
			o = &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name,
				Labels: map[string]string{LabelTenant: from.Tenant}, Finalizers: []string{FinalizerRetainedVolume}}}
			err = c.Create(ctx, o)
		}
		if err != nil {
			return "", err
		}
		switch {
		case o.Status.VolumeID == v.VolID && o.Status.ProxmoxNode == v.Node:
			return name, nil
		case o.Status.VolumeID != "":
			continue // another disk's
		}
		o.Status = want
		return name, c.Status().Update(ctx, o)
	}
	return "", fmt.Errorf("the names for an object of volume %s are taken", v.VolID)
}

// remember writes down what a PersistentVolume said, and tells whether that is
// new.
func remember(s *kurnikv1.RetainedVolumeStatus, d *VolumeDetails) bool {
	before := s.DeepCopy()
	s.ClaimNamespace, s.ClaimName = "", ""
	// The claim is shown in lists: only what can be one.
	if len(validation.IsDNS1123Label(d.ClaimNamespace)) == 0 && len(validation.IsDNS1123Subdomain(d.ClaimName)) == 0 {
		s.ClaimNamespace, s.ClaimName = d.ClaimNamespace, d.ClaimName
	}
	s.PersistentVolume = &kurnikv1.RetainedPersistentVolume{Name: d.Name, StorageClassName: d.StorageClassName,
		AccessModes: d.AccessModes, VolumeMode: d.VolumeMode, MountOptions: d.MountOptions, FSType: d.FSType,
		Attributes: d.Attributes, NodeStageSecret: d.NodeStageSecret, NodeExpandSecret: d.NodeExpandSecret}
	return !equality.Semantic.DeepEqual(before, s)
}

// RetainedVolumeAPI is what a retained volume needs from Proxmox.
type RetainedVolumeAPI interface {
	VolumeAPI
	PlaceholderAPI
	VolumesOf(ctx context.Context, nodes, storages []string, vmid int) ([]proxmox.OwnedVolume, error)
}

// RetainedVolumeReconciler deletes the disk of a deleted RetainedVolume, and
// keeps the status of the others.
type RetainedVolumeReconciler struct {
	client.Client
	// Live reads past the cache whether the namespace is being deleted.
	Live client.Reader
	// Proxmox returns the platform client; nil means platformClient.
	Proxmox func(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (RetainedVolumeAPI, error)
	// Volumes asks a cluster for its PersistentVolumes.
	Volumes *RetainedVolumes
	// Now is time.Now; tests replace it.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=kurnik.run,resources=retainedvolumes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kurnik.run,resources=retainedvolumes/status,verbs=get;update;patch

// Reconcile handles one RetainedVolume.
func (r *RetainedVolumeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var v kurnikv1.RetainedVolume
	if err := r.Get(ctx, req.NamespacedName, &v); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := !v.DeletionTimestamp.IsZero()
	if deleting && !controllerutil.ContainsFinalizer(&v, FinalizerRetainedVolume) {
		return ctrl.Result{}, nil
	}
	if v.Status.VolumeID == "" {
		// The cleanup of its cluster is about to write the status, and makes
		// the object again if this one goes.
		if !deleting {
			return ctrl.Result{}, nil
		}
		controllerutil.RemoveFinalizer(&v, FinalizerRetainedVolume)
		return ctrl.Result{}, r.Update(ctx, &v)
	}
	if gone, err := r.dropLost(ctx, &v); gone || err != nil {
		return ctrl.Result{}, err
	}
	if !deleting && controllerutil.AddFinalizer(&v, FinalizerRetainedVolume) {
		// Owners may write the object: one without it would leave the disk.
		if err := r.Update(ctx, &v); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !deleting {
		if wait, err := r.settle(ctx, &v, v.Spec.ClusterName); wait != nil || err != nil {
			return orZero(wait), err
		}
		return r.look(ctx, &v)
	}
	var ns corev1.Namespace
	if err := uncached(r.Live, r.Client).Get(ctx, client.ObjectKey{Name: v.Namespace}, &ns); err != nil {
		return ctrl.Result{}, err
	}
	if !ns.DeletionTimestamp.IsZero() {
		// Nobody asked for the data to go: somebody deleted the namespace. A
		// tenant's own deletion waits until it has no retained volume.
		logf.FromContext(ctx).Info("a volume stays without its RetainedVolume, because its namespace is being deleted",
			"namespace", v.Namespace, "volume", v.Status.VolumeID)
		controllerutil.RemoveFinalizer(&v, FinalizerRetainedVolume)
		return ctrl.Result{}, r.Update(ctx, &v)
	}
	if wait, err := r.settle(ctx, &v, ""); wait != nil || err != nil {
		return orZero(wait), err
	}
	err := r.deleteDisk(ctx, &v)
	if err == nil {
		logf.FromContext(ctx).Info("deleted a retained volume", "namespace", v.Namespace, "volume", v.Status.VolumeID)
		controllerutil.RemoveFinalizer(&v, FinalizerRetainedVolume)
		return ctrl.Result{}, r.Update(ctx, &v)
	}
	if used, ok := errors.AsType[errInUse](err); ok {
		return ctrl.Result{RequeueAfter: recheckInUse}, r.sayNot(ctx, &v, "InUse", "The volume is deleted once no VM uses it: "+used.Error()+".")
	}
	if refused, ok := errors.AsType[errRefused](err); ok {
		return ctrl.Result{RequeueAfter: recheckRefused}, r.sayNot(ctx, &v, "NotDeleted",
			"kurnik does not delete the volume: "+refused.why+". A platform administrator can put that right; kurnik checks again every 10 minutes.")
	}
	// The error names nodes and addresses; owners read the condition.
	return ctrl.Result{}, errors.Join(err, r.sayNot(ctx, &v, "DeletionFailed",
		"Proxmox did not delete the volume yet; kurnik tries again. A platform administrator can find the cause in the operator's log."))
}

// dropLost lets go of a volume on a storage that is given up as lost. Its
// placeholder stays for good and keeps the VMID from everyone.
func (r *RetainedVolumeReconciler) dropLost(ctx context.Context, v *kurnikv1.RetainedVolume) (bool, error) {
	t, _, err := tenantOfNamespace(ctx, r.Client, v.Namespace)
	if err != nil {
		return false, err
	}
	storage, _, _ := strings.Cut(v.Status.VolumeID, ":")
	if !slices.Contains(lostStorages(t), storage) {
		return false, nil
	}
	w, err := r.world(ctx, v)
	if err != nil {
		return false, err
	}
	if err := giveUpLost(ctx, r.Client, w.px, w.tenant, w.env, w.placeholder(v), true); err != nil {
		return false, err
	}
	logf.FromContext(ctx).Info("dropped a retained volume on a lost storage", "namespace", v.Namespace, "volume", v.Status.VolumeID)
	if controllerutil.RemoveFinalizer(v, FinalizerRetainedVolume) {
		if err := r.Update(ctx, v); err != nil {
			return false, err
		}
	}
	return true, client.IgnoreNotFound(r.Delete(ctx, v))
}

// look finds the disk on Proxmox.
func (r *RetainedVolumeReconciler) look(ctx context.Context, v *kurnikv1.RetainedVolume) (ctrl.Result, error) {
	w, err := r.world(ctx, v)
	if err != nil {
		return ctrl.Result{}, err
	}
	have, err := w.volumes(ctx, v)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.sayNot(ctx, v, "CannotLook", cannotLook(w.tenant, err)))
	}
	i := slices.IndexFunc(have, func(o proxmox.OwnedVolume) bool {
		return o.VolID == v.Status.VolumeID && o.Node == v.Status.ProxmoxNode
	})
	if i < 0 {
		return ctrl.Result{RequeueAfter: recheckRetained}, r.sayNot(ctx, v, "MissingOnProxmox",
			"The volume was not found on Proxmox. A platform administrator can tell why; delete this object if the data is gone for good.")
	}
	before := v.Status.SizeGiB
	v.Status.SizeGiB = ceilGiB(have[i].Size)
	reason, msg := "Retained", ""
	if v.Status.ClusterUID != "" {
		reason, msg = "InCluster", "Cluster "+v.Status.ClusterName+" has the volume."
	}
	return ctrl.Result{RequeueAfter: recheckRetained}, r.say(ctx, v, before != v.Status.SizeGiB, true, reason, msg)
}

// sayNot sets the condition Ready to False.
func (r *RetainedVolumeReconciler) sayNot(ctx context.Context, v *kurnikv1.RetainedVolume, reason, msg string) error {
	return r.say(ctx, v, false, false, reason, msg)
}

// say writes the condition Ready if it is new, or if the status changed.
func (r *RetainedVolumeReconciler) say(ctx context.Context, v *kurnikv1.RetainedVolume, changed, ok bool, reason, msg string) error {
	before := slices.Clone(v.Status.Conditions)
	setCond(&v.Status.Conditions, v.Generation, "Ready", ok, reason, msg)
	if !changed && equality.Semantic.DeepEqual(before, v.Status.Conditions) {
		return nil
	}
	return r.Status().Update(ctx, v)
}

// retainedWorld is what a RetainedVolume belongs to.
type retainedWorld struct {
	tenant *kurnikv1.Tenant
	env    *kurnikv1.ProxmoxEnvironment
	inst   Installation
	px     RetainedVolumeAPI
	vmid   int
}

func (r *RetainedVolumeReconciler) world(ctx context.Context, v *kurnikv1.RetainedVolume) (w retainedWorld, err error) {
	if w.tenant, w.env, err = tenantOfNamespace(ctx, r.Client, v.Namespace); err != nil {
		return w, err
	}
	if w.inst, err = readInstallation(ctx, r.Client); err != nil {
		return w, err
	}
	w.vmid, _ = proxmox.VolumeOwner(v.Status.VolumeID)
	if r.Proxmox != nil {
		w.px, err = r.Proxmox(ctx, w.env)
	} else {
		w.px, err = platformClient(ctx, r.Client, w.inst, w.env, nil)
	}
	return w, err
}

// placeholder is the VM that owns the volume.
func (w retainedWorld) placeholder(v *kurnikv1.RetainedVolume) proxmox.Placeholder {
	return ownedPlaceholder(w.inst, w.tenant, v.Status.FromClusterName, string(v.Status.FromClusterUID), w.vmid)
}

// volumes lists what is on the volume's VMID. The placeholder is made again
// first if someone deleted it by hand: Proxmox shows the platform's token no
// volume whose VMID has no VM.
func (w retainedWorld) volumes(ctx context.Context, v *kurnikv1.RetainedVolume) ([]proxmox.OwnedVolume, error) {
	nodes, storages := searchedNodes(w.tenant, w.env), searchedStorages(w.tenant, w.env)
	if err := w.px.EnsurePlaceholder(ctx, nodes, storages, w.placeholder(v), true); err != nil {
		return nil, err
	}
	return w.px.VolumesOf(ctx, nodes, storages, w.vmid)
}

// deleteDisk deletes the disk with the same checks as one that a cluster
// released, and then the placeholder if it owns no disk any more.
func (r *RetainedVolumeReconciler) deleteDisk(ctx context.Context, v *kurnikv1.RetainedVolume) error {
	w, err := r.world(ctx, v)
	if err != nil {
		return err
	}
	// As the CSI plugin names it: region/node/storage/disk.
	id := "/" + v.Status.ProxmoxNode + "/" + strings.Replace(v.Status.VolumeID, ":", "/", 1)
	d, err := diskToDelete(w.tenant, w.env, id)
	if err != nil {
		return err
	}
	if vm, err := usedBy(ctx, w.px, w.tenant, d.volid, d.owner); err != nil {
		return err
	} else if vm != 0 {
		return errInUse{vm}
	}
	have, err := w.volumes(ctx, v)
	if err != nil {
		return err
	}
	// One that Proxmox no longer has, perhaps because its node is gone, needs
	// no deletion.
	if slices.ContainsFunc(have, func(o proxmox.OwnedVolume) bool { return o.VolID == d.volid && o.Node == d.node }) {
		if err := w.px.DeleteThroughPlaceholder(ctx, d.owner, w.placeholder(v).Tag, d.node, d.volid); err != nil {
			return err
		}
	}
	_, _, err = w.px.DeletePlaceholder(ctx, w.placeholder(v), searchedNodes(w.tenant, w.env), searchedStorages(w.tenant, w.env), true, keepAll)
	return err
}

// errInUse says that a VM holds the volume in its configuration.
type errInUse struct{ vm int }

func (e errInUse) Error() string { return "VM " + strconv.Itoa(e.vm) + " still has it attached" }

// SetupWithManager watches the RetainedVolumes.
func (r *RetainedVolumeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&kurnikv1.RetainedVolume{}).
		// A cluster that answers slowly must not hold up all others.
		WithOptions(controller.Options{MaxConcurrentReconciles: questions}).
		Named("retained-volume").Complete(r)
}

// terminating tells whether err is because the namespace is being deleted.
func terminating(err error) bool {
	return apierrors.HasStatusCause(err, corev1.NamespaceTerminatingCause)
}

// disk is a volume that may be deleted.
type disk struct {
	owner       int // the controller VMID it is named after
	node, volid string
}

// diskToDelete checks that volume id, region/zone/storage/disk, is one of the
// tenant's.
func diskToDelete(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment, id string) (disk, error) {
	cr := t.Status.Proxmox.ControllerVMIDs
	owner := volumeguard.DiskOwner(id)
	if cr == nil || owner < cr.Start || owner > cr.End {
		return disk{}, errRefused{fmt.Sprintf("the volume is not named after one of tenant %s's controller VMIDs", t.Name)}
	}
	p := volumeguard.Policy{VMID: owner, Storages: searchedStorages(t, env)}
	if err := p.Owns(id); err != nil {
		return disk{}, errRefused{err.Error()}
	}
	parts := strings.SplitN(id, "/", 4)
	// The zone is the node of a node-local storage, and empty for a shared
	// one, which every node reaches.
	d := disk{owner: owner, node: parts[1], volid: parts[2] + ":" + parts[3]}
	switch {
	case len(env.Status.Nodes) == 0:
		return disk{}, fmt.Errorf("environment %s lists no Proxmox node", env.Name)
	case d.node != "" && !slices.Contains(searchedNodes(t, env), d.node):
		return disk{}, errRefused{fmt.Sprintf("node %q is not one of environment %s's nodes", d.node, env.Name)}
	}
	return d, nil
}
