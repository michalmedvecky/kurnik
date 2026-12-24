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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type fakePlaceholders struct {
	ensured []string
	adopt   []bool
	orphans bool // the VMID owns volumes
	deleted []string
	vols    []string // volumes of the VMID
	stay    []string // those that DeletePlaceholder was told to leave
	lost    []int    // VMIDs marked by MarkLostVolumes
	err     error
}

func (f *fakePlaceholders) EnsurePlaceholder(_ context.Context, nodes, storages []string, p proxmox.Placeholder, adopt bool) error {
	f.ensured = append(f.ensured, fmt.Sprintf("%v %v %d %s %s %s", nodes, storages, p.VMID, p.Name, p.Pool, p.Tag))
	f.adopt = append(f.adopt, adopt)
	if f.orphans && !adopt {
		return fmt.Errorf("%w: VMID 7390 owns [san:vm-7390-pvc-old]", proxmox.ErrOrphanVolumes)
	}
	return f.err
}

func (f *fakePlaceholders) DeletePlaceholder(_ context.Context, p proxmox.Placeholder, nodes, storages []string, adopt bool,
	remove func(string) bool) (deleted []string, stay []proxmox.OwnedVolume, err error) {
	if f.orphans && !adopt {
		return nil, nil, proxmox.ErrOrphanVolumes
	}
	f.deleted = append(f.deleted, fmt.Sprintf("%d %s %s %s %v %v", p.VMID, p.Name, p.Pool, p.Tag, nodes, storages))
	f.stay = nil
	for _, v := range f.vols {
		if remove(v) {
			deleted = append(deleted, v)
			continue
		}
		f.stay = append(f.stay, v)
		stay = append(stay, proxmox.OwnedVolume{Node: "pve1", VolID: v, Size: 3<<30 + 1})
	}
	return deleted, stay, f.err
}

func (f *fakePlaceholders) MarkLostVolumes(_ context.Context, _, _ []string, p proxmox.Placeholder, adopt bool) error {
	if f.orphans && !adopt {
		return proxmox.ErrOrphanVolumes
	}
	f.lost = append(f.lost, p.VMID)
	return f.err
}

func reconcileWith(t *testing.T, cl client.Client, c *unstructured.Unstructured, ph *fakePlaceholders,
	rec *record.FakeRecorder) (ctrl.Result, error) {
	t.Helper()
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: rec,
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
}

// controllerSecrets lists the configuration Secrets written for the cluster's controllers.
func controllerSecrets(t *testing.T, cl client.Client, ns string) []string {
	t.Helper()
	var list corev1.SecretList
	if err := cl.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range list.Items {
		if strings.HasPrefix(s.Name, "web-proxmox-") {
			out = append(out, s.Name)
		}
	}
	return out
}

// policiesOf is the stored answer of a cluster whose one volume may go.
func policiesOf(t *testing.T, c *unstructured.Unstructured) []byte {
	t.Helper()
	b, err := json.Marshal(VolumePolicies{Answered: true, ClusterUID: c.GetUID(), Asked: *c.GetDeletionTimestamp(),
		Disks: map[string]DiskPolicy{"san:vm-7390-pvc-a": {Delete: true}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func placeholderWorld(t *testing.T, deleting bool) (client.Client, *unstructured.Unstructured) {
	t.Helper()
	s := vmFirewallScheme(t)
	machine := schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: gvkCluster.Version, Kind: "Machine"}
	s.AddKnownTypeWithName(machine, &unstructured.Unstructured{})
	s.AddKnownTypeWithName(machine.GroupVersion().WithKind("MachineList"), &unstructured.UnstructuredList{})
	ns := TenantNamespace("team-a")
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(ns)
	c.SetName("web")
	c.SetUID("uid-web")
	c.SetLabels(map[string]string{LabelTenant: "team-a"})
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue, AnnotationControllerVMID: "7390"})
	c.SetFinalizers([]string{FinalizerVolumes})
	if deleting {
		now := metav1.NewTime(time.Now().Truncate(time.Second))
		c.SetDeletionTimestamp(&now)
	}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	tenant.Spec.EnvironmentName = "lab"
	tenant.Spec.Storage = []string{"san"}
	tenant.Status.Proxmox.ControllerVMIDs = &kurnikv1.Range{Start: 7390, End: 7399}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	env.Spec.Storage = []string{"san"}
	env.Status.Nodes = []string{"pve1", "pve2"}
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{LabelTenant: "team-a"}}}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "x7k2p"}}
	kc := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-kubeconfig"},
		Data: map[string][]byte{"value": []byte("the kubeconfig")}}
	objs := make([]client.Object, 0, 8)
	objs = append(objs, c, tenant, env, nsObj, inst, kc)
	for _, comp := range []string{"ccm", "csi"} {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: SecretName(comp)},
			Data: map[string][]byte{"url": []byte("https://192.0.2.10:8006"), "token": []byte("t"), "secret": []byte("s")}})
	}
	if deleting {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: volumePoliciesName("web")},
			Data: map[string][]byte{keyPolicies: policiesOf(t, c)}})
	}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&kurnikv1.RetainedVolume{}, &kurnikv1.Tenant{}).Build()
	return cl, c
}

func TestClusterGetsPlaceholder(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{}
	var woken []string
	kept := NewRetainedVolumes(cl)
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: record.NewFakeRecorder(10), Volumes: kept,
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil },
		WakeTenant:   func(tenant string) { woken = append(woken, tenant) }}
	// The second pass finds the placeholder again: the tenant was woken
	// once, to grant the CSI user the VMID.
	for range 2 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
			t.Fatal(err)
		}
	}
	key := client.ObjectKeyFromObject(c)
	if k, _ := kept.kubeconfigs.Load(key); k == nil || string(k.(kubeconfigOf).value) != "the kubeconfig" {
		t.Errorf("the kubeconfig is not kept for the cluster's deletion: %v", k)
	}
	// The guard knows its cluster by the UID, and may read which cluster has a
	// retained volume, whether or not the tenant's own reconcile got so far.
	var csi appsv1.Deployment
	var role rbacv1.Role
	if err := errors.Join(cl.Get(t.Context(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, &csi),
		cl.Get(t.Context(), client.ObjectKey{Namespace: c.GetNamespace(), Name: VolumeGuardServiceAccount}, &role)); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(csi.Spec.Template.Spec.Containers, func(ct corev1.Container) bool {
		return ct.Name == "volume-guard" && slices.Contains(ct.Args, "--cluster-uid=uid-web")
	}) {
		t.Error("the guard does not know its cluster's UID")
	}
	if !slices.ContainsFunc(role.Rules, func(p rbacv1.PolicyRule) bool {
		return slices.Contains(p.Resources, "retainedvolumes") && slices.Equal(p.Verbs, []string{"list"})
	}) {
		t.Errorf("the guard's rights: %+v", role.Rules)
	}
	want := "[pve1 pve2] [san] 7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p/volume_owners kurnik-x7k2p"
	if len(ph.ensured) != 2 || ph.ensured[0] != want {
		t.Errorf("ensured %v, want %s", ph.ensured, want)
	}
	if !slices.Equal(woken, []string{"team-a"}) {
		t.Errorf("woken %v, want team-a once", woken)
	}
	if err := errors.Join(cl.Update(t.Context(), latest(t, cl, c)), cl.Delete(t.Context(), c)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if k, _ := kept.kubeconfigs.Load(key); k != nil {
		t.Error("the kubeconfig is kept after the cluster is gone")
	}
}

// latest is c as it is now, without finalizers.
func latest(t *testing.T, cl client.Client, c *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	c.SetFinalizers(nil)
	return c
}

func TestClusterPlaceholderOverForeignVM(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{err: fmt.Errorf("%w: VM 7390 is \"db\"", proxmox.ErrForeignVM)}
	rec := record.NewFakeRecorder(10)
	r := &ClusterControllersReconciler{Client: cl, VolumeGuardImage: "guard", Recorder: rec,
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "holds a VM kurnik did not make") {
		t.Error("no event naming the foreign VM")
	}
	var deps corev1.SecretList
	_ = cl.List(context.Background(), &deps, client.InNamespace(c.GetNamespace()))
	for _, d := range deps.Items {
		if strings.HasPrefix(d.Name, "web-proxmox-") {
			t.Errorf("controller config %s written over a foreign VM", d.Name)
		}
	}
}

func TestClusterDeletionDeletesPlaceholder(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{}
	r := &ClusterControllersReconciler{Client: cl, Recorder: record.NewFakeRecorder(10),
		Placeholders: func(context.Context, *kurnikv1.ProxmoxEnvironment) (PlaceholderAPI, error) { return ph, nil }}
	r.woken.Store(7390, struct{}{})
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
		t.Fatal(err)
	}
	want := "7390 kurnik-x7k2p-team-a-web-volumes kurnik-x7k2p/volume_owners kurnik-x7k2p [pve1 pve2] [san]"
	if !slices.Equal(ph.deleted, []string{want}) {
		t.Errorf("deleted %v", ph.deleted)
	}
	// The next cluster on this VMID wakes the tenant again.
	if _, seen := r.woken.Load(7390); seen {
		t.Error("the deleted placeholder's VMID is still marked as woken")
	}
}

// Nothing is deleted before the cluster was asked for its volumes' policies,
// but nothing waits forever either.
func TestClusterDeletionWaitsForPolicies(t *testing.T) {
	cl, c := placeholderWorld(t, true)

	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: volumePoliciesName("web")}}
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(s), s); err != nil {
		t.Fatal(err)
	}
	// Another cluster's of the same name do not count.
	before := c.DeepCopy()
	before.SetUID("uid-before")
	s.Data[keyPolicies] = policiesOf(t, before)
	if err := cl.Update(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	ph := &fakePlaceholders{}
	res, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10))
	if err != nil || res.RequeueAfter == 0 || len(ph.deleted) != 0 {
		t.Errorf("res %+v, err %v, deleted %v", res, err, ph.deleted)
	}

	// Nothing can be stored in a namespace that is being deleted.
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.GetNamespace()}}
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(ns), ns); err != nil {
		t.Fatal(err)
	}
	ns.Finalizers = []string{"kubernetes"}
	if err := cl.Update(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil || len(ph.deleted) != 1 {
		t.Errorf("err %v, deleted %v", err, ph.deleted)
	}
	if events := drain(rec); len(events) != 1 || !strings.HasPrefix(events[0], "Warning VolumePoliciesUnknown ") {
		t.Errorf("events %q", events)
	}
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(s), s); !apierrors.IsNotFound(err) {
		t.Errorf("the policies stay after the cluster: %v", err)
	}

	// Nor when it fails for long.
	cl, c = placeholderWorld(t, true)
	if err := cl.Delete(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	r := &ClusterControllersReconciler{Client: cl}
	if p, err := r.settledPolicies(t.Context(), c); err != nil || p != nil {
		t.Errorf("gave up at once: %+v, %v", p, err)
	}
	c.SetDeletionTimestamp(&metav1.Time{Time: time.Now().Add(-policiesGiveUp - time.Minute)})
	if p, err := r.settledPolicies(t.Context(), c); err != nil || p == nil || p.Answered {
		t.Errorf("held forever: %+v, %v", p, err)
	}
}

// A deletion held by kurnik.run/volumes says what happened in events, which
// the owner sees, not only in the operator's log (issue #78).
func TestClusterDeletionReportsCleanup(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{vols: []string{"san:vm-7390-pvc-a"}, err: errors.New("Proxmox answered 500")}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err == nil {
		t.Fatal("a failed cleanup returned no error")
	}
	events := drain(rec)
	if len(events) != 2 ||
		!strings.HasPrefix(events[0], "Normal VolumesDeleted kurnik deleted 1 volumes of this cluster: san:vm-7390-pvc-a.") ||
		!strings.HasPrefix(events[1], "Warning VolumeCleanupFailed kurnik cannot yet delete this cluster's volumes: Proxmox answered 500.") ||
		!strings.Contains(events[1], "Proxmox answered 500") {
		t.Errorf("events %q", events)
	}
	var held unstructured.Unstructured
	held.SetGroupVersionKind(gvkCluster)
	if err := cl.Get(context.Background(), client.ObjectKeyFromObject(c), &held); err != nil ||
		!slices.Contains(held.GetFinalizers(), FinalizerVolumes) {
		t.Fatalf("finalizer gone after a failed cleanup: %v %v", held.GetFinalizers(), err)
	}

	ph.err = nil
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil {
		t.Fatal(err)
	}
	if events := drain(rec); len(events) != 1 || !strings.HasPrefix(events[0], "Normal VolumesDeleted ") {
		t.Errorf("events %q", events)
	}
}

func drain(rec *record.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

// The placeholder takes the VMID before the control plane is up.
func TestPlaceholderBeforeKubeconfig(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	kc := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web-kubeconfig"}}
	if err := cl.Delete(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	ph := &fakePlaceholders{}
	res, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10))
	if err != nil || res.RequeueAfter == 0 || len(ph.ensured) != 1 {
		t.Fatalf("res %+v, err %v, ensured %v", res, err, ph.ensured)
	}
	if got := controllerSecrets(t, cl, c.GetNamespace()); len(got) != 0 {
		t.Errorf("controllers configured before the kubeconfig: %v", got)
	}
}

// Proxmox not answering holds back a cluster's first CSI controller, but not
// new tokens for controllers that run already.
func TestPlaceholderErrorKeepsRunningControllers(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{err: errors.New("connection refused")}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err == nil {
		t.Fatal("no error")
	}
	if got := controllerSecrets(t, cl, c.GetNamespace()); len(got) != 0 {
		t.Fatalf("first controllers configured without a placeholder: %v", got)
	}
	ph.err = nil
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	tok := &corev1.Secret{}
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: SecretName("csi")}, tok); err != nil {
		t.Fatal(err)
	}
	tok.Data["secret"] = []byte("rotated")
	if err := cl.Update(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	ph.err = errors.New("connection refused")
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err == nil {
		t.Error("the placeholder error was dropped")
	}
	conf := &corev1.Secret{}
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, conf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf.Data["config.yaml"]), "rotated") {
		t.Error("the rotated token did not reach the running CSI controller")
	}
}

// A foreign VM on the VMID: its volumes are not the cluster's, and the
// cluster is not kept for them.
func TestClusterDeletionOverForeignVM(t *testing.T) {
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{err: fmt.Errorf("%w: VM 7390 is \"db\"", proxmox.ErrForeignVM)}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "VolumesNotDeleted") {
		t.Error("no event")
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gvkCluster)
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(c), got)
	if err == nil && slices.Contains(got.GetFinalizers(), FinalizerVolumes) {
		t.Error("the cluster is kept")
	}
}

// Volumes that the VMID owned before the cluster are not given to its tenant
// when the cluster goes.
func TestClusterDeletionOverUnknownVolumes(t *testing.T) {
	ctx := t.Context()
	cl, c := placeholderWorld(t, true)
	ph := &fakePlaceholders{orphans: true, vols: []string{"san:vm-7390-pvc-old"}}
	rec := record.NewFakeRecorder(10)
	if _, err := reconcileWith(t, cl, c, ph, rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 1 || !strings.Contains(<-rec.Events, "VolumesNotDeleted") {
		t.Error("no event")
	}
	if got := retainedOf(t, cl); len(got) != 0 {
		t.Errorf("the tenant got %v", got)
	}
	var tenants kurnikv1.TenantList
	if err := cl.List(ctx, &tenants); err != nil || len(tenants.Items) != 1 ||
		!slices.Contains(tenants.Items[0].Status.Proxmox.HeldControllerVMIDs, 7390) {
		t.Errorf("the VMID is free again: %v", err)
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gvkCluster)
	err := cl.Get(ctx, client.ObjectKeyFromObject(c), got)
	if err == nil && slices.Contains(got.GetFinalizers(), FinalizerVolumes) {
		t.Error("the cluster is kept")
	}
}

// A cluster that ran a CSI controller before (made before placeholders
// existed) adopts the volumes on its VMID; a new one is held back, and the
// event suggests deleting nothing.
func TestPlaceholderAdoptsOwnVolumes(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{orphans: true}
	rec := record.NewFakeRecorder(10)
	res, err := reconcileWith(t, cl, c, ph, rec)
	if err != nil || res.RequeueAfter != 5*time.Minute || len(ph.adopt) != 1 || ph.adopt[0] {
		t.Fatalf("new cluster: res %+v, err %v, adopt %v", res, err, ph.adopt)
	}
	ev := <-rec.Events
	if !strings.Contains(ev, "already owns volumes") || !strings.Contains(ev, "kurnik deletes nothing") {
		t.Errorf("event %q", ev)
	}
	if got := controllerSecrets(t, cl, c.GetNamespace()); len(got) != 0 {
		t.Fatalf("controllers configured over another cluster's volumes: %v", got)
	}

	// The same cluster as one made before placeholders: its CSI
	// configuration exists, owned by it.
	old := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web-proxmox-csi",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta2", Kind: "Cluster", Name: "web", UID: "uid-web"}}}}
	if err := cl.Create(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	if !ph.adopt[1] {
		t.Error("the existing cluster did not adopt its volumes")
	}
	var dep appsv1.Deployment
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, &dep); err != nil {
		t.Errorf("the existing cluster's CSI controller: %v", err)
	}

	// A Secret of an earlier cluster of the same name does not count.
	if err := cl.Get(context.Background(), client.ObjectKeyFromObject(old), old); err != nil {
		t.Fatal(err)
	}
	old.OwnerReferences = []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta2", Kind: "Cluster", Name: "web", UID: "uid-earlier"}}
	if err := cl.Update(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if ok, err := (&ClusterControllersReconciler{Client: cl}).hadCSI(context.Background(), c); err != nil || ok {
		t.Errorf("hadCSI with another UID: %v, %v", ok, err)
	}
}

// A foreign VM on the VMID stops a running CSI controller.
func TestPlaceholderForeignVMStopsCSI(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ph := &fakePlaceholders{}
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	ph.err = fmt.Errorf("%w: VM 7390 is \"db\"", proxmox.ErrForeignVM)
	if _, err := reconcileWith(t, cl, c, ph, record.NewFakeRecorder(10)); err != nil {
		t.Fatal(err)
	}
	var dep appsv1.Deployment
	err := cl.Get(context.Background(), client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}, &dep)
	if err == nil {
		t.Error("the CSI controller still runs")
	}
}

// A CA added, changed or removed reaches the controllers' configuration and
// restarts them; without one their pods stay as they were.
func TestCAReachesControllers(t *testing.T) {
	cl, c := placeholderWorld(t, false)
	ctx := context.Background()
	templates := map[string]string{}
	for _, ca := range []string{"", "A", "B", ""} {
		tok := &corev1.Secret{}
		if err := cl.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: SecretName("csi")}, tok); err != nil {
			t.Fatal(err)
		}
		delete(tok.Data, "root_ca")
		if ca != "" {
			tok.Data["root_ca"] = []byte(ca)
		}
		if err := cl.Update(ctx, tok); err != nil {
			t.Fatal(err)
		}
		if _, err := reconcileWith(t, cl, c, &fakePlaceholders{}, record.NewFakeRecorder(10)); err != nil {
			t.Fatal(err)
		}
		key := client.ObjectKey{Namespace: c.GetNamespace(), Name: "web-proxmox-csi"}
		conf, dep := &corev1.Secret{}, &appsv1.Deployment{}
		if err := errors.Join(cl.Get(ctx, key, conf), cl.Get(ctx, key, dep)); err != nil {
			t.Fatal(err)
		}
		if got := string(conf.Data["root_ca.pem"]); got != ca {
			t.Errorf("CA %q: the controllers' Secret has %q", ca, got)
		}
		raw, err := json.Marshal(dep.Spec.Template)
		if err != nil {
			t.Fatal(err)
		}
		template := string(raw)
		if strings.Contains(template, "SSL_CERT_FILE") != (ca != "") {
			t.Errorf("CA %q: pod template %s", ca, template)
		}
		if had, ok := templates[ca]; ok && had != template {
			t.Errorf("CA %q: the pod template changed from\n%s\nto\n%s", ca, had, template)
		}
		for other, had := range templates {
			if other != ca && had == template {
				t.Errorf("CA %q and %q have the same pod template", ca, other)
			}
		}
		templates[ca] = template
	}
}
