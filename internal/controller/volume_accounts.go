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
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// AnnotationLostStorages on a Tenant names, with commas between them, storages
// that a platform administrator gave up as lost. kurnik no longer looks for
// the tenant's volumes there and drops the RetainedVolumes of those it knew,
// but gives their VMIDs to nobody.
const AnnotationLostStorages = "kurnik.run/lost-storages"

// ConditionVolumesAccounted on a Tenant is False when kurnik cannot say whose
// a volume on one of the tenant's controller VMIDs is, or cannot look.
const ConditionVolumesAccounted = "VolumesAccounted"

// formerStorageKept is for how long a storage that the tenant no longer has
// must be read as empty before kurnik stops looking there: a volume may still
// be in the making.
const formerStorageKept = 10 * time.Minute

func lostStorages(t *kurnikv1.Tenant) []string {
	return strings.FieldsFunc(t.Annotations[AnnotationLostStorages], func(r rune) bool { return r == ',' || r == ' ' })
}

// lostStoragesChanged lets a Tenant through whose annotation was changed.
var lostStoragesChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return e.ObjectOld.GetAnnotations()[AnnotationLostStorages] != e.ObjectNew.GetAnnotations()[AnnotationLostStorages]
}}

// union appends to a what it lacks of b.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// searchedStorages are where volumes of the tenant may be: its storages, and
// those it had before, without the lost ones.
func searchedStorages(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment) []string {
	lost := lostStorages(t)
	return slices.DeleteFunc(union(tenantStorages(t, env), t.Status.Proxmox.VolumeStorages),
		func(s string) bool { return slices.Contains(lost, s) })
}

// environmentNodes are the nodes whose VMs the environment may use:
// status.nodes also has those that an administrator left out.
func environmentNodes(env *kurnikv1.ProxmoxEnvironment) []string {
	return orElse(env.Spec.Nodes, env.Status.Nodes)
}

// searchedNodes are the environment's nodes, and those it had before.
func searchedNodes(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment) []string {
	return union(environmentNodes(env), t.Status.Proxmox.VolumeNodes)
}

// volumeAccountAPI is what accountVolumes needs from Proxmox.
type volumeAccountAPI interface {
	PlaceholderAPI
	Resources(ctx context.Context) (*proxmox.ClusterResources, error)
	VolumesIn(ctx context.Context, res *proxmox.ClusterResources, nodes, storages []string, first, last int) ([]proxmox.OwnedVolume, error)
	OwnerOfPlaceholder(ctx context.Context, vm proxmox.VMResource) (proxmox.PlaceholderOwner, error)
}

// volumeAccounts is what accountVolumes found.
type volumeAccounts struct {
	made      []string // RetainedVolumes made for volumes that had none
	unclaimed []string // volumes nobody can say whose they are
	foreign   []int    // VMIDs with a placeholder of another tenant or time
}

// ownerless is what is on the tenant's controller VMIDs, on Proxmox and here.
type ownerless struct {
	vms   map[int]proxmox.VMResource
	live  map[int]bool // VMIDs of clusters, whatever else these say of themselves
	vols  []proxmox.OwnedVolume
	items []kurnikv1.RetainedVolume
}

// readVolumeAccounts reads it all. The order matters. A cluster gets its VMID
// before its placeholder, so the clusters are read after the VMs. A volume gets
// its object before its cluster goes, and loses it after the volume is gone, so
// the volumes are read last.
func (r *TenantReconciler) readVolumeAccounts(ctx context.Context, px volumeAccountAPI, env *kurnikv1.ProxmoxEnvironment,
	t *kurnikv1.Tenant) (o ownerless, err error) {
	ids := t.Status.Proxmox.ControllerVMIDs
	res, err := px.Resources(ctx)
	if err != nil {
		return o, err
	}
	o.vms, o.live = map[int]proxmox.VMResource{}, map[int]bool{}
	for _, vm := range res.VMs {
		if vm.VMID >= ids.Start && vm.VMID <= ids.End {
			o.vms[vm.VMID] = vm
		}
	}
	reader, ns := uncached(r.APIReader, r.Client), client.InNamespace(TenantNamespace(t.Name))
	clusters := &unstructured.UnstructuredList{}
	clusters.SetGroupVersionKind(gvkCluster)
	if err := reader.List(ctx, clusters, ns); err != nil {
		return o, err
	}
	for _, c := range clusters.Items {
		if id, err := strconv.Atoi(c.GetAnnotations()[AnnotationControllerVMID]); err == nil {
			o.live[id] = true
		}
	}
	var objects kurnikv1.RetainedVolumeList
	if err := reader.List(ctx, &objects, ns); err != nil {
		return o, err
	}
	o.items = objects.Items
	o.vols, err = px.VolumesIn(ctx, res, searchedNodes(t, env), searchedStorages(t, env), ids.Start, ids.End)
	return o, err
}

// accountVolumes finds what Proxmox has on the tenant's controller VMIDs that
// belongs to no cluster (decision 0045): after a restore of the management
// cluster, or when a namespace was deleted, a volume may have no
// RetainedVolume. It makes one if the placeholder names this very Tenant,
// deletes such a placeholder that owns nothing, and reports the rest.
func (r *TenantReconciler) accountVolumes(ctx context.Context, px volumeAccountAPI, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant, now time.Time) (out volumeAccounts, err error) {
	if t.Status.Proxmox.ControllerVMIDs == nil {
		return out, nil
	}
	found, err := r.readVolumeAccounts(ctx, px, env, t)
	if err != nil {
		return out, err
	}
	isPlaceholder := func(vm proxmox.VMResource) bool { return proxmox.IsPlaceholder(vm, installationTag(inst.ID)) }
	known := map[string]bool{} // volumes with an object
	owned := map[int]bool{}    // VMIDs that own a volume
	for i := range found.items {
		s := &found.items[i].Status
		known[s.ProxmoxNode+"/"+s.VolumeID] = true
		id, _ := proxmox.VolumeOwner(s.VolumeID)
		owned[id] = true
	}
	ours := map[int]proxmox.PlaceholderOwner{} // placeholders of this very Tenant
	held := map[int]bool{}
	for id, vm := range found.vms {
		if found.live[id] {
			continue
		}
		held[id] = true
		if !isPlaceholder(vm) {
			continue
		}
		o, err := px.OwnerOfPlaceholder(ctx, vm)
		if err != nil {
			return out, err
		}
		if o.TenantUID == string(t.UID) && o.Tenant == t.Name {
			ours[id] = o
		} else if !owned[id] && !slices.Contains(vm.Tags, proxmox.TagLostVolumes) {
			out.foreign = append(out.foreign, id)
		}
	}
	slices.Sort(out.foreign)
	for _, v := range found.vols {
		id, _ := proxmox.VolumeOwner(v.VolID)
		vm, there := found.vms[id]
		if found.live[id] || (there && !isPlaceholder(vm)) {
			continue // a cluster's, or the disks of somebody's VM
		}
		owned[id], held[id] = true, true
		if known[v.Node+"/"+v.VolID] {
			continue
		}
		o, mine := ours[id]
		if !mine {
			out.unclaimed = append(out.unclaimed, v.VolID)
			continue
		}
		name, err := r.claim(ctx, t, o, v)
		if err != nil {
			return out, err
		}
		out.made = append(out.made, name)
	}
	for id, o := range ours {
		if owned[id] || slices.Contains(found.vms[id].Tags, proxmox.TagLostVolumes) {
			continue
		}
		// It looks for volumes again itself, and leaves the VM if there is one.
		_, stay, err := px.DeletePlaceholder(ctx, placeholderOf(inst, t.Name, o.Cluster, id), searchedNodes(t, env),
			searchedStorages(t, env), true, keepAll)
		if err != nil {
			return out, err
		}
		if len(stay) == 0 {
			delete(held, id)
		}
	}
	t.Status.Proxmox.HeldControllerVMIDs = slices.Sorted(maps.Keys(held))
	r.forgetEmpty(t, env, found.vols, found.items, now)
	return out, nil
}

// claim makes the object of a volume that has none. Somebody may have deleted
// the namespace of a Tenant that is being deleted.
func (r *TenantReconciler) claim(ctx context.Context, t *kurnikv1.Tenant, from proxmox.PlaceholderOwner, v proxmox.OwnedVolume) (string, error) {
	ns := TenantNamespace(t.Name)
	if err := r.ensureNamespace(ctx, t, ns); err != nil {
		return "", err
	}
	return retainVolume(ctx, r.Client, ns, from, v, nil)
}

func keepAll(string) bool { return false }

// forgetEmpty drops the storages and nodes that the tenant no longer has and
// that hold no volume of it, and counts what the others hold.
func (r *TenantReconciler) forgetEmpty(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment, vols []proxmox.OwnedVolume,
	objects []kurnikv1.RetainedVolume, now time.Time) {
	st := &t.Status.Proxmox
	current, nodes := tenantStorages(t, env), environmentNodes(env)
	used := map[string]bool{}
	var former int64
	note := func(node, volid string) string {
		storage, _, _ := strings.Cut(volid, ":")
		used["storage "+storage], used["node "+node] = true, true
		return storage
	}
	for _, v := range vols {
		if storage := note(v.Node, v.VolID); !slices.Contains(current, storage) {
			former += v.Size
		}
	}
	retained := 0
	for i := range objects {
		note(objects[i].Status.ProxmoxNode, objects[i].Status.VolumeID)
		retained += objects[i].Status.SizeGiB
	}
	lost := lostStorages(t) // never read, so never empty
	keep := func(kind string, have, had []string) []string {
		return slices.DeleteFunc(union(have, had), func(s string) bool {
			key := string(t.UID) + " " + kind + s
			if slices.Contains(have, s) || slices.Contains(lost, s) || used[kind+s] {
				r.emptySince.Delete(key)
				return false
			}
			since, _ := r.emptySince.LoadOrStore(key, now)
			if now.Sub(since.(time.Time)) < formerStorageKept {
				return false
			}
			r.emptySince.Delete(key)
			return true
		})
	}
	st.VolumeStorages = keep("storage ", current, st.VolumeStorages)
	st.VolumeNodes = keep("node ", nodes, st.VolumeNodes)
	if t.Status.Usage != nil {
		t.Status.Usage.FormerStoragesGiB = ceilGiB(former)
		t.Status.Usage.RetainedVolumesGiB = retained
	}
}

// rememberVolumePlaces adds the tenant's storages and nodes to its status
// before anything can be made on them, and tells whether one was new.
func rememberVolumePlaces(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment) bool {
	st := &t.Status.Proxmox
	storages, nodes := union(st.VolumeStorages, tenantStorages(t, env)), union(st.VolumeNodes, environmentNodes(env))
	grown := len(storages) > len(st.VolumeStorages) || len(nodes) > len(st.VolumeNodes)
	st.VolumeStorages, st.VolumeNodes = storages, nodes
	return grown
}

// setVolumesAccounted runs accountVolumes at most once per measureInterval and
// writes the condition. done is called once the status is saved: a sweep whose
// result was lost to a conflict has to run again.
func (r *TenantReconciler) setVolumesAccounted(ctx context.Context, px volumeAccountAPI, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant, now time.Time) (done func()) {
	done = func() {}
	key := string(t.UID) + " " + t.Annotations[AnnotationLostStorages]
	if at, ok := r.accounted.Load(key); ok && now.Sub(at.(time.Time)) < measureInterval {
		return done
	}
	acc, err := r.accountVolumes(ctx, px, inst, env, t, now)
	if err != nil {
		logf.FromContext(ctx).Error(err, "looking for volumes without a cluster", "tenant", t.Name)
		setCond(&t.Status.Conditions, t.Generation, ConditionVolumesAccounted, false, "CannotLook", cannotLook(t, err))
		return done
	}
	if len(acc.made) > 0 {
		logf.FromContext(ctx).Info("made RetainedVolumes for volumes without one", "tenant", t.Name, "volumes", acc.made)
	}
	msg := acc.problem()
	reason := "Accounted"
	if msg != "" {
		reason = "UnknownOwner"
	}
	setCond(&t.Status.Conditions, t.Generation, ConditionVolumesAccounted, msg == "", reason, msg)
	return func() { r.accounted.Store(key, now) }
}

func (a volumeAccounts) problem() string {
	var out []string
	if len(a.unclaimed) > 0 {
		out = append(out, "Proxmox has volumes on this tenant's controller VMIDs that belong to no cluster and no RetainedVolume, and "+
			"nothing says whose they are: "+listed(a.unclaimed)+". kurnik does not touch them. A platform administrator finds out "+
			"whose they are, and deletes them on Proxmox when nobody needs them.")
	}
	if len(a.foreign) > 0 {
		ids := make([]string, 0, len(a.foreign))
		for _, id := range a.foreign {
			ids = append(ids, strconv.Itoa(id))
		}
		out = append(out, "The placeholder VMs "+strings.Join(ids, ", ")+" on this tenant's controller VMIDs are of another tenant, or "+
			"do not say whose they are. No cluster gets these VMIDs until a platform administrator has deleted the VMs on Proxmox.")
	}
	return strings.Join(out, " ")
}

// cannotLook is for owners too, so it names a storage but no address or node.
func cannotLook(t *kurnikv1.Tenant, err error) string {
	if s, ok := errors.AsType[*proxmox.StorageError](err); ok && s.Node != "" {
		return fmt.Sprintf("The tenant may have volumes on storage %s of a Proxmox node that is offline. A platform administrator can "+
			"find its name in the operator's log, and brings it back, or removes it from the Proxmox cluster if it is lost.", s.Storage)
	} else if ok {
		return fmt.Sprintf("The tenant may have volumes on storage %s, which could not be read. A platform administrator can find the "+
			"cause in the operator's log. If the storage is lost for good: kubectl annotate tenant %s %s=%s", s.Storage, t.Name,
			AnnotationLostStorages, strings.Join(append(lostStorages(t), s.Storage), ","))
	}
	return "Proxmox could not be asked for the tenant's volumes. A platform administrator can find the cause in the operator's log."
}

// holdControllerVMID keeps a VMID from new clusters at once: the tenant's next
// reconcile finds it on Proxmox.
func holdControllerVMID(ctx context.Context, c client.Client, tenant string, vmid int) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var t kurnikv1.Tenant
		if err := c.Get(ctx, types.NamespacedName{Name: tenant}, &t); err != nil {
			return err
		}
		st := &t.Status.Proxmox
		if slices.Contains(st.HeldControllerVMIDs, vmid) {
			return nil
		}
		st.HeldControllerVMIDs = append(st.HeldControllerVMIDs, vmid)
		slices.Sort(st.HeldControllerVMIDs)
		return c.Status().Update(ctx, &t)
	})
}

// lostWithVolumes are the lost storages that the tenant ever had.
func lostWithVolumes(t *kurnikv1.Tenant) []string {
	return slices.DeleteFunc(lostStorages(t), func(s string) bool {
		return !slices.Contains(t.Status.Proxmox.VolumeStorages, s) && !slices.Contains(t.Spec.Storage, s)
	})
}

// giveUpLost marks a placeholder that may own volumes on a lost storage. adopt
// says that its volumes are known to be ph.Owner's.
func giveUpLost(ctx context.Context, c client.Client, px PlaceholderAPI, t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment,
	ph proxmox.Placeholder, adopt bool) error {
	if err := holdControllerVMID(ctx, c, t.Name, ph.VMID); err != nil {
		return err
	}
	return px.MarkLostVolumes(ctx, searchedNodes(t, env), searchedStorages(t, env), ph, adopt)
}

// vmidLeftovers tells why no tenant may get the VMIDs from first to last: "" if
// this installation has nothing there.
func vmidLeftovers(res *proxmox.ClusterResources, vols []proxmox.OwnedVolume, tag string, first, last int) string {
	vms := map[int]bool{}
	for _, vm := range res.VMs {
		vms[vm.VMID] = true
		if vm.VMID >= first && vm.VMID <= last && !vm.Template && slices.Contains(vm.Tags, tag) {
			return fmt.Sprintf("VM %d", vm.VMID)
		}
	}
	for _, v := range vols {
		if id, _ := proxmox.VolumeOwner(v.VolID); id >= first && id <= last && !vms[id] {
			return "volume " + v.VolID
		}
	}
	return ""
}

// tenantTimes are the reconciler's notes on when it looked; losing them with a
// restart only makes it look again.
type tenantTimes struct {
	accounted  sync.Map // tenant UID and lost storages: time of the last accountVolumes
	emptySince sync.Map // tenant UID and storage or node: time.Time
}
