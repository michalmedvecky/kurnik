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
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type fakeAccounts struct {
	fakePlaceholders
	vms     []proxmox.VMResource
	owners  map[int]proxmox.PlaceholderOwner
	have    []proxmox.OwnedVolume
	listErr error
	looked  string // where VolumesIn looked
}

func (f *fakeAccounts) Resources(context.Context) (*proxmox.ClusterResources, error) {
	return &proxmox.ClusterResources{VMs: f.vms}, nil
}

func (f *fakeAccounts) VolumesIn(_ context.Context, _ *proxmox.ClusterResources, nodes, storages []string, _, _ int) ([]proxmox.OwnedVolume, error) {
	f.looked = fmt.Sprint(nodes, storages)
	return f.have, f.listErr
}

func (f *fakeAccounts) OwnerOfPlaceholder(_ context.Context, vm proxmox.VMResource) (proxmox.PlaceholderOwner, error) {
	return f.owners[vm.VMID], nil
}

func placeholderVM(id int, tags ...string) proxmox.VMResource {
	return proxmox.VMResource{VMID: id, Node: "pve1", Tags: append([]string{"kurnik-x7k2p", proxmox.TagPlaceholder}, tags...)}
}

// accountsWorld has cluster web on 7390 and the tenant with UID uid-a.
func accountsWorld(t *testing.T) (*TenantReconciler, client.Client, *kurnikv1.Tenant, *kurnikv1.ProxmoxEnvironment) {
	t.Helper()
	cl, _ := placeholderWorld(t, false)
	tenant, env := &kurnikv1.Tenant{}, &kurnikv1.ProxmoxEnvironment{}
	if err := errors.Join(cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, tenant),
		cl.Get(t.Context(), client.ObjectKey{Name: "lab"}, env)); err != nil {
		t.Fatal(err)
	}
	tenant.UID = "uid-a"
	return &TenantReconciler{Client: cl}, cl, tenant, env
}

func TestAccountVolumes(t *testing.T) {
	r, cl, tenant, env := accountsWorld(t)
	known := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: TenantNamespace("team-a"), Name: "vm-7391-pvc-known"},
		Status: kurnikv1.RetainedVolumeStatus{VolumeID: "san:vm-7391-pvc-known", SizeGiB: 5}}
	if err := cl.Create(t.Context(), known); err != nil {
		t.Fatal(err)
	}
	ours := proxmox.PlaceholderOwner{Tenant: "team-a", TenantUID: "uid-a", Cluster: "old", ClusterUID: "c"}
	before := ours
	before.TenantUID = "uid-before"
	px := &fakeAccounts{
		vms: []proxmox.VMResource{placeholderVM(7390), placeholderVM(7391), placeholderVM(7392), placeholderVM(7393),
			placeholderVM(7394, proxmox.TagLostVolumes), placeholderVM(7395), {VMID: 7396, Name: "db"}, placeholderVM(7200)},
		owners: map[int]proxmox.PlaceholderOwner{7391: ours, 7392: ours, 7393: ours, 7394: ours, 7395: before, 7200: before},
		have: []proxmox.OwnedVolume{
			{VolID: "san:vm-7390-pvc-live"},
			{VolID: "san:vm-7391-pvc-known"}, {VolID: "san:vm-7391-pvc-lost-object", Size: gib},
			{VolID: "san:vm-7392-pvc-a"},
			{VolID: "san:vm-7395-pvc-before"},
			{VolID: "san:vm-7396-disk-0"},
			{VolID: "san:vm-7397-pvc-no-owner"},
		},
	}
	acc, err := r.accountVolumes(t.Context(), px, Installation{ID: "x7k2p"}, env, tenant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Only what the placeholder says is this very tenant's gets an object.
	if want := []string{"vm-7391-pvc-lost-object", "vm-7392-pvc-a"}; !slices.Equal(acc.made, want) {
		t.Errorf("made %v, want %v", acc.made, want)
	}
	if v := retainedOf(t, cl)["vm-7392-pvc-a"]; v.Status.FromClusterName != "old" || v.Status.VolumeID != "san:vm-7392-pvc-a" ||
		v.Labels[LabelTenant] != "team-a" {
		t.Errorf("made %+v", v)
	}
	if want := []string{"san:vm-7395-pvc-before", "san:vm-7397-pvc-no-owner"}; !slices.Equal(acc.unclaimed, want) {
		t.Errorf("unclaimed %v, want %v", acc.unclaimed, want)
	}
	if !slices.Equal(acc.foreign, []int{7395}) {
		t.Errorf("foreign %v", acc.foreign)
	}
	// Only the empty placeholder goes, but not the marked one.
	if len(px.deleted) != 1 || !strings.HasPrefix(px.deleted[0], "7393 kurnik-x7k2p-team-a-old-volumes ") {
		t.Errorf("deleted %v", px.deleted)
	}
	if held := tenant.Status.Proxmox.HeldControllerVMIDs; !slices.Equal(held, []int{7391, 7392, 7394, 7395, 7396, 7397}) {
		t.Errorf("held %v", held)
	}

	// The next look makes nothing twice, and the condition names the rest. It
	// counts only once its result is saved.
	tenant.Status.Usage = &kurnikv1.TenantUsage{}
	saved := r.setVolumesAccounted(t.Context(), px, Installation{ID: "x7k2p"}, env, tenant, time.Now())
	if n := len(retainedOf(t, cl)); n != 3 {
		t.Errorf("%d objects, want 3", n)
	}
	c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionVolumesAccounted)
	if c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "vm-7397-pvc-no-owner") || !strings.Contains(c.Message, "VMs 7395 ") {
		t.Errorf("condition %+v", c)
	}
	total := 0
	for _, v := range retainedOf(t, cl) {
		total += v.Status.SizeGiB
	}
	if got := tenant.Status.Usage.RetainedVolumesGiB; got != total || got < 6 {
		t.Errorf("retained %d GiB, want %d", got, total)
	}
	looks := func() bool {
		px.looked = ""
		r.setVolumesAccounted(t.Context(), px, Installation{ID: "x7k2p"}, env, tenant, time.Now())
		return px.looked != ""
	}
	if !looks() {
		t.Error("a look whose result was not saved is not repeated")
	}
	if saved(); looks() {
		t.Error("looked again at once")
	}
}

// A storage or node that the tenant no longer has is searched until it was
// read as empty for a while.
func TestFormerStorages(t *testing.T) {
	r, _, tenant, env := accountsWorld(t)
	px := &fakeAccounts{have: []proxmox.OwnedVolume{{Node: "pve9", VolID: "old:vm-7390-pvc-a", Size: 3 * gib}}}
	env.Spec.Storage = []string{"san", "old"}
	tenant.Spec.Storage = []string{"san", "old"}
	env.Status.Nodes = []string{"pve1", "pve9"}
	if !rememberVolumePlaces(tenant, env) || rememberVolumePlaces(tenant, env) {
		t.Error("the places are new once")
	}
	env.Spec.Storage, env.Status.Nodes = []string{"san"}, []string{"pve1"}
	tenant.Status.Usage = &kurnikv1.TenantUsage{}
	now := time.Now()
	look := func(after time.Duration, want string, former int) {
		t.Helper()
		if _, err := r.accountVolumes(t.Context(), px, Installation{ID: "x7k2p"}, env, tenant, now.Add(after)); err != nil {
			t.Fatal(err)
		}
		if px.looked != want || tenant.Status.Usage.FormerStoragesGiB != former {
			t.Errorf("after %s looked at %s, want %s; %d GiB, want %d", after, px.looked, want, tenant.Status.Usage.FormerStoragesGiB, former)
		}
	}
	both := "[pve1 pve9] [san old]"
	look(0, both, 3)
	look(time.Hour, both, 3)
	px.have = nil
	look(2*time.Hour, both, 0)
	look(2*time.Hour+time.Minute, both, 0)
	look(2*time.Hour+formerStorageKept, both, 0)
	look(3*time.Hour, "[pve1] [san]", 0)

	// A lost one is not searched, but not forgotten either.
	tenant.Status.Proxmox.VolumeStorages = []string{"san", "old"}
	tenant.Annotations = map[string]string{AnnotationLostStorages: "old"}
	for i := range 3 {
		look(time.Duration(4+i)*time.Hour, "[pve1] [san]", 0)
	}
	tenant.Annotations = nil
	look(8*time.Hour, "[pve1] [san old]", 0)
}

// A storage that cannot be read counts as not empty, and the condition says
// how to give it up.
func TestVolumesNotReadable(t *testing.T) {
	r, _, tenant, env := accountsWorld(t)
	px := &fakeAccounts{listErr: fmt.Errorf("listing: %w", &proxmox.StorageError{Storage: "old"})}
	tenant.Status.Proxmox.HeldControllerVMIDs = []int{7399}
	r.setVolumesAccounted(t.Context(), px, Installation{ID: "x7k2p"}, env, tenant, time.Now())
	c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionVolumesAccounted)
	if c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "annotate tenant team-a kurnik.run/lost-storages=old") {
		t.Errorf("condition %+v", c)
	}
	if !slices.Equal(tenant.Status.Proxmox.HeldControllerVMIDs, []int{7399}) {
		t.Error("the held VMIDs were forgotten")
	}
}

// A new tenant does not get VMIDs where a lost tenant's VMs or volumes are.
func TestVMIDRangeSkipsLeftovers(t *testing.T) {
	r, _, _, env := accountsWorld(t)
	env.Spec.VMIDRange = kurnikv1.Range{Start: 7000, End: 7399}
	env.Spec.VMIDsPerTenant = 100
	fresh := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "new"}}
	fresh.Spec.EnvironmentName = "lab"
	px := &fakeAccounts{
		vms:  []proxmox.VMResource{placeholderVM(7090), {VMID: 7105, Name: "somebody's"}, {VMID: 7300, Template: true, Tags: []string{"kurnik-x7k2p"}}},
		have: []proxmox.OwnedVolume{{VolID: "san:vm-7105-disk-0"}},
	}
	allocate := func() (*kurnikv1.Range, error) {
		return r.allocateVMIDs(t.Context(), px, Installation{ID: "x7k2p"}, env, fresh)
	}
	if got, err := allocate(); err != nil || got.Start != 7100 {
		t.Errorf("%+v, %v", got, err)
	}
	px.have = append(px.have, proxmox.OwnedVolume{VolID: "san:vm-7190-pvc-a"})
	if got, err := allocate(); err != nil || got.Start != 7200 {
		t.Errorf("%+v, %v", got, err)
	}
	px.have = append(px.have, proxmox.OwnedVolume{VolID: "san:vm-7290-pvc-a"}, proxmox.OwnedVolume{VolID: "san:vm-7390-pvc-a"})
	if got, err := allocate(); err == nil || !strings.Contains(err.Error(), "volume san:vm-7190-pvc-a") {
		t.Errorf("%+v, %v", got, err)
	}
	px.listErr = errors.New("no route")
	if got, err := allocate(); err == nil {
		t.Errorf("gave %+v although the volumes are unknown", got)
	}
}

func TestMaybeOnLostStorage(t *testing.T) {
	p := &VolumePolicies{Answered: true, Disks: map[string]DiskPolicy{"san:vm-7390-pvc-a": {}}}
	if p.maybeOn(nil) || p.maybeOn([]string{"old"}) || !p.maybeOn([]string{"old", "san"}) {
		t.Error("an answer names the storages")
	}
	if p.Answered = false; p.maybeOn(nil) || !p.maybeOn([]string{"old"}) {
		t.Error("without an answer nobody knows")
	}
}
