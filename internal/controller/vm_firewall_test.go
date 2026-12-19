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
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// fakeVMFirewall records what the reconciler asks Proxmox to write.
type fakeVMFirewall struct {
	calls   []proxmox.VMFirewall
	changed []string
	nicFlag bool
	err     error
}

func (f *fakeVMFirewall) HostAddresses(context.Context) ([]string, error) {
	return []string{"192.0.2.10/32"}, nil
}

func (f *fakeVMFirewall) EnsureVMFirewall(_ context.Context, v proxmox.VMFirewall) ([]string, bool, error) {
	f.calls = append(f.calls, v)
	return f.changed, f.nicFlag, f.err
}

// vmFirewallScheme knows ProxmoxMachine and Cluster as unstructured types.
func vmFirewallScheme(t *testing.T) *runtime.Scheme {
	s := testScheme(t)
	for _, gvk := range []schema.GroupVersionKind{gvkProxmoxMachine, gvkCluster} {
		s.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		s.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	return s
}

func fwMachine(name string, vmid int64, node, cluster string) *unstructured.Unstructured {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(gvkProxmoxMachine)
	pm.SetNamespace(TenantNamespace("team-a"))
	pm.SetName(name)
	if cluster != "" {
		pm.SetLabels(map[string]string{LabelClusterName: cluster})
	}
	if vmid != 0 {
		_ = unstructured.SetNestedField(pm.Object, vmid, "spec", "virtualMachineID")
	}
	if node != "" {
		_ = unstructured.SetNestedField(pm.Object, node, "status", "proxmoxNode")
	}
	return pm
}

func fwCluster(native *bool) *unstructured.Unstructured {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	vars := []any{map[string]any{"name": "workerReplicas", "value": int64(2)}}
	if native != nil {
		vars = append(vars, map[string]any{"name": VariableNativeRouting, "value": *native})
	}
	_ = unstructured.SetNestedSlice(c.Object, vars, "spec", "topology", "variables")
	return c
}

type fwWorld struct {
	tenant  *kurnikv1.Tenant
	ns      *corev1.Namespace
	objects []client.Object
	seen    map[int64]time.Time // VMIDs the reconciler saw before, and when
}

func newFwWorld() *fwWorld {
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	tenant.Spec.EnvironmentName = "lab"
	tenant.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "198.51.100.0/24"}}
	tenant.Status.Proxmox.MachineVMIDs = &kurnikv1.Range{Start: 7300, End: 7389}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: TenantNamespace("team-a"),
		Labels: map[string]string{LabelTenant: "team-a"}}}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "x7k2p"}}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	return &fwWorld{tenant: tenant, ns: ns, objects: []client.Object{inst, env}}
}

// run reconciles pm with the objects of w and returns what happened.
func (w *fwWorld) run(t *testing.T, px *fakeVMFirewall, pm *unstructured.Unstructured, more ...client.Object) (ctrl.Result, []string, error) {
	t.Helper()
	objs := append([]client.Object{w.tenant, w.ns, pm}, w.objects...)
	objs = append(objs, more...)
	cl := fake.NewClientBuilder().WithScheme(vmFirewallScheme(t)).WithObjects(objs...).Build()
	rec := record.NewFakeRecorder(10)
	r := &VMFirewallReconciler{Client: cl, Recorder: rec,
		Firewall: func(context.Context, Installation, *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error) {
			return px, nil
		}}
	for id, at := range w.seen {
		r.firstSeen.Store(id, at)
	}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pm)})
	close(rec.Events)
	var events []string
	for e := range rec.Events {
		events = append(events, e)
	}
	return res, events, err
}

func TestVMFirewallWritesTenantRules(t *testing.T) {
	w := newFwWorld()
	other := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}}
	other.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "203.0.113.0/24"}}
	px := &fakeVMFirewall{changed: []string{"rules", "options"}}
	res, events, err := w.run(t, px, fwMachine("web-md-1", 7301, "pve1", "web"), fwCluster(nil), other)
	if err != nil {
		t.Fatal(err)
	}
	if len(px.calls) != 1 {
		t.Fatalf("EnsureVMFirewall called %d times", len(px.calls))
	}
	v := px.calls[0]
	if v.Node != "pve1" || v.VMID != 7301 || !slices.Equal(v.Own, []string{"198.51.100.0/24"}) {
		t.Errorf("firewall = %+v, want pve1/7301 with team-a's subnet", v)
	}
	// Every tenant's subnet, and the hosts, are on every VM.
	if !slices.Equal(v.Tenants, []string{"198.51.100.0/24", "203.0.113.0/24"}) {
		t.Errorf("tenant subnets = %v", v.Tenants)
	}
	if !slices.Contains(v.Hosts, "192.0.2.10/32") {
		t.Errorf("host addresses = %v", v.Hosts)
	}
	// Tunnel mode (the default): the VM may send from its tenant's subnet only.
	if !slices.Equal(v.Sources, []string{"198.51.100.0/24"}) {
		t.Errorf("sources = %v", v.Sources)
	}
	if res.RequeueAfter != VMFirewallResync {
		t.Errorf("requeue after %v, want %v to put back drift", res.RequeueAfter, VMFirewallResync)
	}
	if len(events) != 1 || !strings.Contains(events[0], "FirewallWritten") {
		t.Errorf("events = %v", events)
	}
}

// The platform writes the devices the machine asks for, on the tenant's
// bridge only.
func TestVMFirewallNICs(t *testing.T) {
	w := newFwWorld()
	w.tenant.Status.Proxmox.Vnet = "kx7k0001"
	pm := fwMachine("web-md-1", 7301, "pve1", "web")
	_ = unstructured.SetNestedSlice(pm.Object, []any{
		map[string]any{"name": "net0", "bridge": "kx7k0001", "model": "virtio", "firewall": true, "mtu": int64(1450)},
	}, "spec", "network", "networkDevices")
	px := &fakeVMFirewall{}
	if _, _, err := w.run(t, px, pm, fwCluster(nil)); err != nil {
		t.Fatal(err)
	}
	if len(px.calls) != 1 || len(px.calls[0].NICs) != 1 {
		t.Fatalf("calls = %+v", px.calls)
	}
	n := px.calls[0].NICs[0]
	if n.Name != "net0" || n.Bridge != "kx7k0001" || n.Model != "virtio" || n.MTU == nil || *n.MTU != 1450 || n.VLAN != nil {
		t.Errorf("NIC = %+v", n)
	}

	_ = unstructured.SetNestedSlice(pm.Object, []any{map[string]any{"bridge": "vmbr0"}}, "spec", "network", "networkDevices")
	px = &fakeVMFirewall{}
	_, events, err := w.run(t, px, pm, fwCluster(nil))
	if err != nil || len(px.calls) != 0 {
		t.Fatalf("a device on another bridge: calls %d, err %v", len(px.calls), err)
	}
	if len(events) != 1 || !strings.Contains(events[0], `bridge "vmbr0"`) {
		t.Errorf("events = %v", events)
	}
	for dev, want := range map[string]string{
		`{"name":"net1","bridge":"kx7k0001"}`:                  "one network device",
		`{"name":"net0","bridge":"kx7k0001","firewall":false}`: "firewall off",
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(dev), &m)
		_ = unstructured.SetNestedSlice(pm.Object, []any{m}, "spec", "network", "networkDevices")
		px = &fakeVMFirewall{}
		res, events, _ := w.run(t, px, pm, fwCluster(nil))
		if len(px.calls) != 0 || len(events) != 1 || !strings.Contains(events[0], want) || res.RequeueAfter == 0 {
			t.Errorf("%s: calls %d, events %v, requeue %v", dev, len(px.calls), events, res.RequeueAfter)
		}
	}
	w.tenant.Status.Proxmox.Vnet = "vmbr0.100"
	_ = unstructured.SetNestedSlice(pm.Object, []any{map[string]any{"bridge": "vmbr0.100"}}, "spec", "network", "networkDevices")
	px = &fakeVMFirewall{}
	if _, events, _ := w.run(t, px, pm, fwCluster(nil)); len(px.calls) != 0 || len(events) != 1 ||
		!strings.Contains(events[0], "cannot read") {
		t.Errorf("a bridge CAPMOX cannot read: calls %d, events %v", len(px.calls), events)
	}
}

// A VM still locked by its clone is tried again soon, without an error.
func TestVMFirewallLockedByClone(t *testing.T) {
	w := newFwWorld()
	px := &fakeVMFirewall{err: errors.New("network device net0: proxmox PUT /nodes/pve1/qemu/7301/config: 500 VM is locked (clone)")}
	res, events, err := w.run(t, px, fwMachine("web-md-1", 7301, "pve1", "web"), fwCluster(nil))
	if err != nil || res.RequeueAfter != 10*time.Second || len(events) != 0 {
		t.Errorf("res %v, err %v, events %v", res, err, events)
	}
}

// A new VM not yet in its tenant's pool is refused to the narrow platform
// token: tried again soon, quietly. An old VM's refusal is an error.
func TestVMFirewallRefusedBeforePoolJoin(t *testing.T) {
	refused := &proxmox.APIError{Status: http.StatusForbidden, Message: "Permission check failed (/vms/7301, VM.Audit)"}
	// The machine may be old: the clone starts when bootstrap data exists.
	m := fwMachine("web-md-1", 7301, "pve1", "web")
	m.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
	res, events, err := newFwWorld().run(t, &fakeVMFirewall{err: refused}, m, fwCluster(nil))
	if err != nil || res.RequeueAfter != 10*time.Second || len(events) != 0 {
		t.Errorf("new VM: res %v, err %v, events %v", res, err, events)
	}
	w := newFwWorld()
	w.seen = map[int64]time.Time{7301: time.Now().Add(-time.Hour)}
	if _, _, err := w.run(t, &fakeVMFirewall{err: refused}, m, fwCluster(nil)); err == nil {
		t.Error("an old VM's refusal is not reported")
	}
}

func TestVMFirewallRoutingMode(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name    string
		cluster client.Object
		filter  bool
	}{
		{"native routing", fwCluster(&yes), false},
		{"tunnel set explicitly", fwCluster(&no), true},
		{"cluster gone", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newFwWorld()
			px := &fakeVMFirewall{}
			var more []client.Object
			if tc.cluster != nil {
				more = append(more, tc.cluster)
			}
			if _, _, err := w.run(t, px, fwMachine("web-md-1", 7301, "pve1", "web"), more...); err != nil {
				t.Fatal(err)
			}
			if len(px.calls) != 1 || (len(px.calls[0].Sources) > 0) != tc.filter {
				t.Errorf("calls = %+v, want IP filter %v", px.calls, tc.filter)
			}
		})
	}
}

// Nothing is written while the VM is not cloned, is going away, or does not
// belong to the tenant's machine range.
func TestVMFirewallLeavesAlone(t *testing.T) {
	cases := []struct {
		name    string
		pm      func() *unstructured.Unstructured
		world   func(*fwWorld)
		warning string // a Warning event that must be recorded, or ""
	}{
		{name: "not cloned yet", pm: func() *unstructured.Unstructured { return fwMachine("m", 0, "", "web") }},
		{name: "no node yet", pm: func() *unstructured.Unstructured { return fwMachine("m", 7301, "", "web") }},
		{name: "being deleted", pm: func() *unstructured.Unstructured {
			pm := fwMachine("m", 7301, "pve1", "web")
			now := metav1.Now()
			pm.SetDeletionTimestamp(&now)
			pm.SetFinalizers([]string{"proxmoxmachine.infrastructure.cluster.x-k8s.io"})
			return pm
		}},
		{name: "namespace of no tenant", pm: func() *unstructured.Unstructured { return fwMachine("m", 7301, "pve1", "web") },
			world: func(w *fwWorld) { w.ns.Labels = nil }},
		{name: "VMID of another tenant", pm: func() *unstructured.Unstructured { return fwMachine("m", 7200, "pve1", "web") },
			warning: "outside tenant team-a's VMID range"},
		{name: "controller VMID", pm: func() *unstructured.Unstructured { return fwMachine("m", 7390, "pve1", "web") },
			warning: "outside tenant team-a's VMID range"},
		{name: "tenant has no range yet", pm: func() *unstructured.Unstructured { return fwMachine("m", 7301, "pve1", "web") },
			world: func(w *fwWorld) { w.tenant.Status.Proxmox.MachineVMIDs = nil }, warning: "outside tenant team-a's VMID range"},
		{name: "tenant has no subnet", pm: func() *unstructured.Unstructured { return fwMachine("m", 7301, "pve1", "web") },
			world: func(w *fwWorld) { w.tenant.Spec.Network.Subnets = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newFwWorld()
			if tc.world != nil {
				tc.world(w)
			}
			px := &fakeVMFirewall{}
			_, events, err := w.run(t, px, tc.pm())
			if err != nil {
				t.Fatal(err)
			}
			if len(px.calls) != 0 {
				t.Errorf("firewall written: %+v", px.calls)
			}
			warned := len(events) == 1 && strings.HasPrefix(events[0], corev1.EventTypeWarning) &&
				strings.Contains(events[0], tc.warning)
			if tc.warning != "" && !warned || tc.warning == "" && len(events) != 0 {
				t.Errorf("events = %v, want warning %q", events, tc.warning)
			}
		})
	}
}

func TestVMFirewallFailure(t *testing.T) {
	w := newFwWorld()
	px := &fakeVMFirewall{err: errors.New("ipset missing")}
	_, events, err := w.run(t, px, fwMachine("web-md-1", 7301, "pve1", "web"))
	if err == nil {
		t.Fatal("a failed write is not retried")
	}
	if len(events) != 1 || !strings.Contains(events[0], "FirewallFailed") || !strings.Contains(events[0], "not Ready") {
		t.Errorf("events = %v", events)
	}
}

// The machine range is inclusive: its first and last VMID are written.
func TestVMFirewallRangeEdges(t *testing.T) {
	for _, id := range []int64{7300, 7389} {
		w := newFwWorld()
		px := &fakeVMFirewall{}
		if _, _, err := w.run(t, px, fwMachine("m", id, "pve1", "web")); err != nil {
			t.Fatal(err)
		}
		if len(px.calls) != 1 || px.calls[0].VMID != int(id) {
			t.Errorf("VMID %d: calls = %+v", id, px.calls)
		}
	}
}

// A NIC without the firewall flag is reported: CAPMOX runs without kurnik's patch.
func TestVMFirewallNICFlag(t *testing.T) {
	w := newFwWorld()
	px := &fakeVMFirewall{nicFlag: true}
	_, events, err := w.run(t, px, fwMachine("web-md-1", 7301, "pve1", "web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !strings.Contains(events[0], "FirewallFlagMissing") {
		t.Errorf("events = %v", events)
	}
}

// A change of a Cluster reaches only its own machines.
func TestVMFirewallMachinesOf(t *testing.T) {
	s := vmFirewallScheme(t)
	other := fwMachine("db-md-1", 7310, "pve1", "db")
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(
		fwMachine("web-md-1", 7301, "pve1", "web"), fwMachine("web-cp-1", 7302, "pve1", "web"), other).Build()
	r := &VMFirewallReconciler{Client: cl}
	reqs := r.machinesOf(context.Background(), fwCluster(nil))
	names := make([]string, 0, len(reqs))
	for _, q := range reqs {
		names = append(names, q.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"web-cp-1", "web-md-1"}) {
		t.Errorf("machines = %v", names)
	}
}

// fwHarness is one reconciler over one fake API server, for tests that
// need several passes.
type fwHarness struct {
	t   *testing.T
	cl  client.Client
	rec *record.FakeRecorder
	px  *fakeVMFirewall
	r   *VMFirewallReconciler
	pm  *unstructured.Unstructured
}

func newFwHarness(t *testing.T, w *fwWorld, pm *unstructured.Unstructured, fns *interceptor.Funcs, more ...client.Object) *fwHarness {
	t.Helper()
	objs := append([]client.Object{w.tenant, w.ns, pm}, w.objects...)
	objs = append(objs, more...)
	b := fake.NewClientBuilder().WithScheme(vmFirewallScheme(t)).WithObjects(objs...).
		WithStatusSubresource(&kurnikv1.Tenant{})
	if fns != nil {
		b = b.WithInterceptorFuncs(*fns)
	}
	h := &fwHarness{t: t, cl: b.Build(), rec: record.NewFakeRecorder(20), px: &fakeVMFirewall{}, pm: pm}
	h.r = &VMFirewallReconciler{Client: h.cl, Recorder: h.rec,
		Firewall: func(context.Context, Installation, *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error) {
			return h.px, nil
		}}
	return h
}

// pass reconciles once with changed as Proxmox's answer and returns the
// events and the error.
func (h *fwHarness) pass(changed ...string) ([]string, error) {
	h.t.Helper()
	h.px.changed = changed
	_, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.pm)})
	var events []string
	for len(h.rec.Events) > 0 {
		events = append(events, <-h.rec.Events)
	}
	return events, err
}

func (h *fwHarness) mustPass(changed ...string) []string {
	h.t.Helper()
	ev, err := h.pass(changed...)
	if err != nil {
		h.t.Fatal(err)
	}
	return ev
}

func (h *fwHarness) isolated() *metav1.Condition {
	h.t.Helper()
	var got kurnikv1.Tenant
	if err := h.cl.Get(context.Background(), client.ObjectKey{Name: "team-a"}, &got); err != nil {
		h.t.Fatal(err)
	}
	return meta.FindStatusCondition(got.Status.Conditions, ConditionIsolated)
}

func hasEvent(events []string, prefix string) bool {
	return slices.ContainsFunc(events, func(e string) bool { return strings.HasPrefix(e, prefix) })
}

// A change after kurnik's own write of the same firewall is someone else's:
// kurnik puts it back, warns, and marks the tenant not isolated (decision
// 0030).
func TestVMFirewallPutsBackChange(t *testing.T) {
	h := newFwHarness(t, newFwWorld(), fwMachine("web-md-1", 7301, "pve1", "web"), nil, fwCluster(nil))
	if ev := h.mustPass("rules", "options"); len(ev) != 1 || !hasEvent(ev, "Normal FirewallWritten") {
		t.Fatalf("first write: events = %v", ev)
	}
	if c := h.isolated(); c != nil {
		t.Fatalf("first write must not touch Isolated, got %+v", c)
	}
	if ev := h.mustPass(); len(ev) != 0 {
		t.Fatalf("clean pass: events = %v", ev)
	}
	ev := h.mustPass("options")
	if len(ev) != 1 || !hasEvent(ev, "Warning "+ReasonFirewallChanged) || !strings.Contains(ev[0], "credentialsRef") {
		t.Fatalf("put back: events = %v", ev)
	}
	c := h.isolated()
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != ReasonFirewallChanged || !strings.Contains(c.Message, "VM 7301") {
		t.Fatalf("Isolated = %+v, want False/%s naming VM 7301", c, ReasonFirewallChanged)
	}
}

// kurnik's own changes are not someone else's: a new routing mode, a pass
// that failed half way, a new machine on a reused VMID.
func TestVMFirewallOwnChangesNoWarning(t *testing.T) {
	t.Run("routing mode", func(t *testing.T) {
		h := newFwHarness(t, newFwWorld(), fwMachine("web-md-1", 7301, "pve1", "web"), nil, fwCluster(nil))
		h.mustPass("rules")
		on := true
		if err := h.cl.Update(context.Background(), withResourceVersion(t, h.cl, fwCluster(&on))); err != nil {
			t.Fatal(err)
		}
		if ev := h.mustPass("ipset", "options"); hasEvent(ev, "Warning") {
			t.Errorf("events = %v", ev)
		}
	})
	t.Run("failed pass", func(t *testing.T) {
		h := newFwHarness(t, newFwWorld(), fwMachine("web-md-1", 7301, "pve1", "web"), nil, fwCluster(nil))
		h.mustPass("rules")
		h.px.err = errors.New("rules: 500")
		if _, err := h.pass("options"); err == nil {
			t.Fatal("want the error")
		}
		h.px.err = nil
		if ev := h.mustPass("rules"); hasEvent(ev, "Warning") {
			t.Errorf("completing a failed pass: events = %v", ev)
		}
		// From here on a change is foreign again.
		if ev := h.mustPass("options"); !hasEvent(ev, "Warning "+ReasonFirewallChanged) {
			t.Errorf("after recovery: events = %v", ev)
		}
	})
	t.Run("reused VMID", func(t *testing.T) {
		h := newFwHarness(t, newFwWorld(), fwMachine("web-md-1", 7301, "pve1", "web"), nil, fwCluster(nil))
		h.mustPass("rules")
		ctx := context.Background()
		if err := h.cl.Delete(ctx, h.pm.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		h.mustPass() // NotFound forgets the machine
		pm := fwMachine("web-md-1", 7301, "pve1", "web")
		pm.SetUID("second")
		if err := h.cl.Create(ctx, pm); err != nil {
			t.Fatal(err)
		}
		if ev := h.mustPass("rules", "options"); hasEvent(ev, "Warning") {
			t.Errorf("new VM on a reused VMID: events = %v", ev)
		}
	})
}

// A change whose condition could not be written is retried on the next
// pass, even though the firewall is back by then.
func TestVMFirewallRetriesCondition(t *testing.T) {
	fail := true
	fns := &interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
		if fail {
			return errors.New("apiserver down")
		}
		return c.SubResource(sub).Update(ctx, obj, opts...)
	}}
	h := newFwHarness(t, newFwWorld(), fwMachine("web-md-1", 7301, "pve1", "web"), fns, fwCluster(nil))
	h.mustPass("rules")
	if _, err := h.pass("options"); err == nil {
		t.Fatal("want the error of the condition write")
	}
	fail = false
	h.mustPass()
	if c := h.isolated(); c == nil || c.Reason != ReasonFirewallChanged {
		t.Fatalf("Isolated = %+v, want %s after the retry", c, ReasonFirewallChanged)
	}
}

// The hold runs from the change, also when Isolated was False already.
func TestVMFirewallHoldStartsAtChange(t *testing.T) {
	w := newFwWorld()
	old := metav1.NewTime(time.Now().Add(-3 * time.Hour))
	w.tenant.Status.Conditions = []metav1.Condition{{Type: ConditionIsolated, Status: metav1.ConditionFalse,
		Reason: "FirewallUnknown", LastTransitionTime: old}}
	h := newFwHarness(t, w, fwMachine("web-md-1", 7301, "pve1", "web"), nil, fwCluster(nil))
	h.mustPass("rules")
	h.mustPass("options")
	c := h.isolated()
	if c == nil || c.Reason != ReasonFirewallChanged || time.Since(c.LastTransitionTime.Time) > time.Minute {
		t.Fatalf("Isolated = %+v, want %s from now", c, ReasonFirewallChanged)
	}
}

func TestTenantRequeueEndsHold(t *testing.T) {
	now := time.Now()
	tn := &kurnikv1.Tenant{}
	if d := tenantRequeue(tn, now); d != 10*time.Minute {
		t.Errorf("no hold: %v", d)
	}
	tn.Status.Conditions = []metav1.Condition{{Type: ConditionIsolated, Status: metav1.ConditionFalse,
		Reason: ReasonFirewallChanged, LastTransitionTime: metav1.NewTime(now.Add(-FirewallChangedHold + 2*time.Minute))}}
	if d := tenantRequeue(tn, now); d < time.Minute || d > 3*time.Minute {
		t.Errorf("hold ends in 2m: requeue %v", d)
	}
}

// The tenant controller keeps FirewallChanged for a while, then reports
// isolation again.
func TestSetIsolatedHoldsFirewallChanged(t *testing.T) {
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	meta.SetStatusCondition(&env.Status.Conditions, metav1.Condition{Type: ConditionFirewallOn,
		Status: metav1.ConditionTrue, Reason: "On"})
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{{time.Minute, ReasonFirewallChanged}, {FirewallChangedHold + time.Minute, "FirewallRules"}} {
		tn := &kurnikv1.Tenant{}
		tn.Status.Conditions = []metav1.Condition{{Type: ConditionIsolated, Status: metav1.ConditionFalse,
			Reason: ReasonFirewallChanged, LastTransitionTime: metav1.NewTime(time.Now().Add(-tc.age))}}
		setIsolated(tn, env)
		if c := meta.FindStatusCondition(tn.Status.Conditions, ConditionIsolated); c.Reason != tc.want {
			t.Errorf("after %v: reason %s, want %s", tc.age, c.Reason, tc.want)
		}
	}
}

// withResourceVersion copies the stored resource version into o, for an
// Update.
func withResourceVersion(t *testing.T, cl client.Client, o *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	cur := &unstructured.Unstructured{}
	cur.SetGroupVersionKind(o.GroupVersionKind())
	if err := cl.Get(context.Background(), client.ObjectKeyFromObject(o), cur); err != nil {
		t.Fatal(err)
	}
	o.SetResourceVersion(cur.GetResourceVersion())
	return o
}

// A new tenant is network-ready only once every other tenant's VMs drop its
// subnets; its own VMs do not count.
func TestVMFirewallUncovered(t *testing.T) {
	w := newFwWorld()
	pm := fwMachine("web-md-1", 7301, "pve1", "web")
	newcomer := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}}
	newcomer.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "203.0.113.0/24"}}
	objs := append([]client.Object{w.tenant, w.ns, pm}, w.objects...)
	cl := fake.NewClientBuilder().WithScheme(vmFirewallScheme(t)).WithObjects(objs...).Build()
	px := &fakeVMFirewall{}
	r := &VMFirewallReconciler{Client: cl, Recorder: record.NewFakeRecorder(10),
		Firewall: func(context.Context, Installation, *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error) {
			return px, nil
		}}
	ctx := context.Background()
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pm)}
	subnets := []string{"203.0.113.0/24"}
	// Never written since the operator started: not known to drop it.
	if left, err := r.Uncovered(ctx, "team-b", subnets); err != nil || len(left) != 1 {
		t.Fatalf("before any pass: %v, %v", left, err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if left, _ := r.Uncovered(ctx, "team-b", subnets); len(left) != 1 || !strings.Contains(left[0], "VM 7301") {
		t.Errorf("written before team-b existed: %v", left)
	}
	if left, _ := r.Uncovered(ctx, "team-a", subnets); len(left) != 0 {
		t.Errorf("the tenant's own VMs count: %v", left)
	}
	if err := cl.Create(ctx, newcomer); err != nil {
		t.Fatal(err)
	}
	// A failed pass leaves it uncovered.
	px.err = errors.New("node offline")
	_, _ = r.Reconcile(ctx, req)
	if left, _ := r.Uncovered(ctx, "team-b", subnets); len(left) != 1 {
		t.Errorf("after a failed pass: %v", left)
	}
	px.err = nil
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if left, _ := r.Uncovered(ctx, "team-b", subnets); len(left) != 0 {
		t.Errorf("after a pass with team-b: %v", left)
	}
}

type fakeCover []string

func (f fakeCover) Uncovered(context.Context, string, []string) ([]string, error) { return f, nil }

// A tenant waits for other tenants' VMs once per spec, not on every pass.
func TestTenantWaitsForFirewalls(t *testing.T) {
	r := &TenantReconciler{Firewalls: fakeCover{"VM 7301 (tenant-team-a/web-md-1)"}}
	tn := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-b", Generation: 2}}
	if err := r.firewallsCover(context.Background(), tn); err == nil || !strings.Contains(err.Error(), "VM 7301") {
		t.Errorf("err = %v", err)
	}
	setCond(&tn.Status.Conditions, 2, "NetworkReady", true, "Ready", "")
	if err := r.firewallsCover(context.Background(), tn); err != nil {
		t.Errorf("checked again after it was network-ready: %v", err)
	}
	tn.Generation = 3
	if err := r.firewallsCover(context.Background(), tn); err == nil {
		t.Error("a changed spec is not checked")
	}
}
