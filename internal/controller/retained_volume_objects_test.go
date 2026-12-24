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
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// answer stores what the deleted cluster said about its volumes.
func answer(t *testing.T, cl client.Client, c *unstructured.Unstructured, p VolumePolicies) {
	t.Helper()
	s := &corev1.Secret{}
	if err := cl.Get(t.Context(), client.ObjectKey{Namespace: c.GetNamespace(), Name: volumePoliciesName(c.GetName())}, s); err != nil {
		t.Fatal(err)
	}
	p.ClusterUID, p.Asked = c.GetUID(), *c.GetDeletionTimestamp()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Data[keyPolicies] = b
	if err := cl.Update(t.Context(), s); err != nil {
		t.Fatal(err)
	}
}

func retainedOf(t *testing.T, cl client.Client) map[string]kurnikv1.RetainedVolume {
	t.Helper()
	var l kurnikv1.RetainedVolumeList
	if err := cl.List(t.Context(), &l); err != nil {
		t.Fatal(err)
	}
	out := map[string]kurnikv1.RetainedVolume{}
	for _, v := range l.Items {
		out[v.Name] = v
	}
	return out
}

func TestClusterDeletionRetainsVolumes(t *testing.T) {
	const gone, kept, forgotten = "san:vm-7390-pvc-gone", "san:vm-7390-pvc-kept", "san:7390/vm-7390-pvc-forgotten.raw"
	cl, c := placeholderWorld(t, true)
	answer(t, cl, c, VolumePolicies{Answered: true, Disks: map[string]DiskPolicy{
		gone: {Delete: true},
		kept: {Volume: &VolumeDetails{Name: "pvc-kept", ClaimNamespace: "shop", ClaimName: "db", FSType: "ext4"}},
	}})
	ph := &fakePlaceholders{vols: []string{gone, kept, forgotten}}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ph.stay, []string{kept, forgotten}) {
		t.Errorf("left %v", ph.stay)
	}
	got := retainedOf(t, cl)
	v, ok := got["vm-7390-pvc-kept"]
	if s := v.Status; len(got) != 2 || !ok || s.VolumeID != kept || s.ProxmoxNode != "pve1" || s.SizeGiB != 4 ||
		s.FromClusterName != "web" || s.ClaimNamespace != "shop" || s.ClaimName != "db" || s.PersistentVolume.FSType != "ext4" ||
		!meta.IsStatusConditionTrue(s.Conditions, "Ready") || !slices.Contains(v.Finalizers, FinalizerRetainedVolume) {
		t.Errorf("retained %+v", got)
	}
	if v := got["vm-7390-pvc-forgotten"]; v.Status.VolumeID != forgotten || v.Status.PersistentVolume != nil {
		t.Errorf("a disk without a PersistentVolume: %+v", v)
	}
	if events := strings.Join(drain(rec), "\n"); !strings.Contains(events, "Normal VolumesDeleted ") ||
		!strings.Contains(events, "Normal VolumesRetained 2 volumes") {
		t.Errorf("events %s", events)
	}
}

// Without an answer nothing is deleted, whatever the answer lists.
func TestClusterDeletionWithoutAnswerRetainsAll(t *testing.T) {
	const a, b = "san:vm-7390-pvc-a", "nas:vm-7390-pvc-a"
	cl, c := placeholderWorld(t, true)
	answer(t, cl, c, VolumePolicies{Why: "no route", Disks: map[string]DiskPolicy{a: {Delete: true}}})
	ph := &fakePlaceholders{vols: []string{a, b}}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	// Two disks of one name have an object each.
	seen := map[string]bool{}
	for _, v := range retainedOf(t, cl) {
		seen[v.Status.VolumeID] = true
	}
	if len(ph.stay) != 2 || len(seen) != 2 || !seen[a] || !seen[b] {
		t.Errorf("left %v, objects %v", ph.stay, seen)
	}
}

func TestRetainIsRepeatable(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	retain := func(v proxmox.OwnedVolume) (string, error) {
		return retainVolume(t.Context(), cl, c.GetNamespace(), proxmox.PlaceholderOwner{Tenant: "team-a", Cluster: "web"}, v, nil)
	}
	v := proxmox.OwnedVolume{VolID: "san:vm-7390-pvc-UPPER_case", Size: 1}
	for range 2 {
		if _, err := retain(v); err != nil {
			t.Fatal(err)
		}
	}
	if got := retainedOf(t, cl); len(got) != 1 {
		t.Errorf("objects %v", got)
	}
	// A pass that stopped between the object and its status is finished.
	half := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "vm-7390-pvc-half"}}
	if err := cl.Create(t.Context(), half); err != nil {
		t.Fatal(err)
	}
	v.VolID = "san:vm-7390-pvc-half"
	if name, err := retain(v); err != nil || name != half.Name ||
		retainedOf(t, cl)[half.Name].Status.VolumeID != v.VolID {
		t.Errorf("%s, %v, objects %v", name, err, retainedOf(t, cl))
	}
}

// refusesCreate is the API server for a namespace that is being deleted.
type refusesCreate struct{ client.Client }

func (refusesCreate) Create(context.Context, client.Object, ...client.CreateOption) error {
	err := apierrors.NewForbidden(schema.GroupResource{Resource: "retainedvolumes"}, "v", errors.New("being terminated"))
	err.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: corev1.NamespaceTerminatingCause}}
	return err
}

// The cleanup ends although no object can be made; the disk stays.
func TestClusterDeletionInDeletedNamespace(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	answer(t, cl, c, VolumePolicies{Answered: true})
	ph := &fakePlaceholders{vols: []string{"san:vm-7390-pvc-a"}}
	if _, err := reconcileWith(t, refusesCreate{cl}, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(c), c.DeepCopy()); !apierrors.IsNotFound(err) || len(ph.stay) != 1 {
		t.Errorf("%v, left %v", err, ph.stay)
	}
}

// fakeRetainedPVE adds to the placeholders what else a retained volume needs.
type fakeRetainedPVE struct {
	fakePlaceholders
	fakeVolumes
	have []proxmox.OwnedVolume
}

func (f *fakeRetainedPVE) VolumesOf(context.Context, []string, []string, int) ([]proxmox.OwnedVolume, error) {
	return f.have, nil
}

// deletedRetainedVolume makes a RetainedVolume and deletes it, alone or with
// its namespace.
func deletedRetainedVolume(t *testing.T, cl client.Client, ns, volid string, withNamespace bool) *kurnikv1.RetainedVolume {
	t.Helper()
	v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "v", Finalizers: []string{FinalizerRetainedVolume}},
		Status: kurnikv1.RetainedVolumeStatus{FromClusterName: "web", VolumeID: volid}}
	if err := errors.Join(cl.Create(t.Context(), v), cl.Delete(t.Context(), v)); err != nil {
		t.Fatal(err)
	}
	if !withNamespace {
		return v
	}
	n := &corev1.Namespace{}
	if err := cl.Get(t.Context(), client.ObjectKey{Name: ns}, n); err != nil {
		t.Fatal(err)
	}
	n.Finalizers = []string{"kubernetes"}
	if err := errors.Join(cl.Update(t.Context(), n), cl.Delete(t.Context(), n)); err != nil {
		t.Fatal(err)
	}
	return v
}

// staleNamespaces is a cache that has not heard of a namespace's deletion yet.
type staleNamespaces struct{ client.Client }

func (s staleNamespaces) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	err := s.Client.Get(ctx, key, o, opts...)
	if n, ok := o.(*corev1.Namespace); ok {
		n.DeletionTimestamp = nil
	}
	return err
}

func TestRetainedVolumeDeletion(t *testing.T) {
	const volid = "san:vm-7390-pvc-a"
	for name, c := range map[string]struct {
		volid   string
		vms     []map[string]any
		err     error
		reason  string // of the condition while the object stays; "" when it goes
		fails   bool
		nsGone  bool // the whole namespace is being deleted
		missing bool // Proxmox does not have the disk
		lost    bool // its storage is given up
	}{
		"free":               {volid: volid},
		"gone already":       {volid: volid, missing: true},
		"storage lost":       {volid: volid, lost: true},
		"a VM holds it":      {volid: volid, vms: []map[string]any{{"vmid": 7301, "node": "pve1", "type": "qemu"}}, reason: "InUse"},
		"Proxmox fails":      {volid: volid, err: errors.New("no route"), reason: "DeletionFailed", fails: true},
		"not the tenant's":   {volid: "san:vm-7200-pvc-a", reason: "NotDeleted"},
		"never got a status": {},
		"namespace deleted":  {volid: volid, nsGone: true},
	} {
		t.Run(name, func(t *testing.T) {
			cl, cluster := placeholderWorld(t, false)
			tenant := &kurnikv1.Tenant{}
			if err := cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, tenant); err != nil {
				t.Fatal(err)
			}
			tenant.Status.Proxmox.VMIDRange = &kurnikv1.Range{Start: 7300, End: 7399}
			if err := cl.Status().Update(t.Context(), tenant); err != nil {
				t.Fatal(err)
			}
			v := deletedRetainedVolume(t, cl, cluster.GetNamespace(), c.volid, c.nsGone)
			have := []proxmox.OwnedVolume{{VolID: c.volid}}
			if c.missing {
				have = nil
			}
			if c.lost {
				tenant.Annotations = map[string]string{AnnotationLostStorages: "tape, san"}
				if err := cl.Update(t.Context(), tenant); err != nil {
					t.Fatal(err)
				}
			}
			px := &fakeRetainedPVE{have: have, fakePlaceholders: fakePlaceholders{err: c.err}, fakeVolumes: fakeVolumes{vms: c.vms,
				configs: map[string]map[string]any{"/nodes/pve1/qemu/7301/config": {"scsi1": volid + ",size=1G"}}}}
			r := &RetainedVolumeReconciler{Client: staleNamespaces{cl}, Live: cl,
				Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (RetainedVolumeAPI, error) { return px, nil }}
			if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(v)}); (err != nil) != c.fails {
				t.Fatal(err)
			}
			err := cl.Get(t.Context(), client.ObjectKeyFromObject(v), v)
			if c.reason != "" {
				cond := meta.FindStatusCondition(v.Status.Conditions, "Ready")
				if err != nil || len(px.fakeVolumes.deleted) != 0 || cond == nil || cond.Reason != c.reason || strings.Contains(cond.Message, "route") {
					t.Errorf("%v, deleted %v, condition %+v", err, px.fakeVolumes.deleted, cond)
				}
				return
			}
			if !apierrors.IsNotFound(err) {
				t.Errorf("the object stays: %v", err)
			}
			if c.volid == "" || c.nsGone {
				if len(px.ensured)+len(px.fakeVolumes.deleted)+len(px.fakePlaceholders.deleted) != 0 {
					t.Errorf("Proxmox was changed: %+v", px)
				}
				return
			}
			if c.lost {
				err := cl.Get(t.Context(), client.ObjectKeyFromObject(tenant), tenant)
				if held := tenant.Status.Proxmox.HeldControllerVMIDs; err != nil || !slices.Equal(held, []int{7390}) ||
					!slices.Equal(px.lost, held) || len(px.fakeVolumes.deleted)+len(px.fakePlaceholders.deleted) != 0 {
					t.Errorf("%v, held %v, %+v", err, held, px)
				}
				return
			}
			// The disk went through its placeholder, which goes when it is empty.
			through := []string{"7390 kurnik-x7k2p  " + volid}
			if c.missing {
				through = nil
			}
			if !slices.Equal(px.fakeVolumes.deleted, through) || len(px.ensured) != 1 || !px.adopt[0] ||
				!slices.Equal(px.fakePlaceholders.deleted, []string{"7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p/volume_owners kurnik-x7k2p [pve1 pve2] [san]"}) {
				t.Errorf("deleted %v, placeholder made %v, deleted %v", px.fakeVolumes.deleted, px.ensured, px.fakePlaceholders.deleted)
			}
		})
	}
}

func TestRetainedVolumeCondition(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "v"},
		Status: kurnikv1.RetainedVolumeStatus{VolumeID: "san:vm-7390-pvc-a"}}
	if err := cl.Create(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	px := &fakeRetainedPVE{}
	r := &RetainedVolumeReconciler{Client: cl,
		Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (RetainedVolumeAPI, error) { return px, nil }}
	for _, there := range []bool{true, false, true} {
		px.have = nil
		if there {
			px.have = []proxmox.OwnedVolume{{VolID: "san:vm-7390-pvc-a", Size: 5 << 30}}
		}
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(v)}); err != nil {
			t.Fatal(err)
		}
		if err := cl.Get(t.Context(), client.ObjectKeyFromObject(v), v); err != nil {
			t.Fatal(err)
		}
		if meta.IsStatusConditionTrue(v.Status.Conditions, "Ready") != there || v.Status.SizeGiB != 5 {
			t.Errorf("on Proxmox %v: %+v", there, v.Status)
		}
	}
}

// A tenant is not deleted under its retained volumes.
func TestTenantDeletionWaitsForRetainedVolumes(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	c.SetFinalizers(nil)
	if err := cl.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "vm-7390-pvc-a"}}
	if err := cl.Create(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	tenant := &kurnikv1.Tenant{}
	if err := cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Finalizers = []string{FinalizerProxmox}
	r := &TenantReconciler{Client: cl}
	// No Proxmox client: nothing may be asked of it.
	res, err := r.delete(t.Context(), tenant, nil, proxmox.TenantPlan{}, Installation{}, nil, c.GetNamespace())
	cond := meta.FindStatusCondition(tenant.Status.Conditions, "Ready")
	if err != nil || res.RequeueAfter == 0 || cond == nil || !strings.Contains(cond.Message, "1 retained volume(s): vm-7390-pvc-a") {
		t.Errorf("%+v, %v, condition %+v", res, err, cond)
	}
}

// The VMID of a deleted cluster is not given away under its volumes.
func TestRetainedVolumesKeepControllerVMID(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	tenant := &kurnikv1.Tenant{}
	tenant.Name = "team-a"
	tenant.Spec.Quota.Quota = kurnikv1.Quota{VCPUs: 100, MemoryGiB: 100, DiskGiB: 100, Clusters: 100}
	tenant.Status.Proxmox.ControllerVMIDs = &kurnikv1.Range{Start: 7390, End: 7392}
	fresh := c.DeepCopy()
	fresh.SetName("new")
	r := &ClusterReconciler{Client: cl}
	// web has 7390.
	for i, want := range []int{7391, 7392, 0} {
		id, reason, msg, err := r.decide(t.Context(), fresh, tenant, kurnikv1.Quota{})
		if err != nil || id != want || (want == 0) != (reason == "NoControllerVMID" && strings.Contains(msg, "get retainedvolumes")) {
			t.Fatalf("got %d %s %q %v, want %d", id, reason, msg, err, want)
		}
		v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: fmt.Sprint("v", i)},
			Status: kurnikv1.RetainedVolumeStatus{VolumeID: fmt.Sprintf("san:vm-%d-pvc-a", id)}}
		if err := cl.Create(t.Context(), v); err != nil {
			t.Fatal(err)
		}
	}
}
