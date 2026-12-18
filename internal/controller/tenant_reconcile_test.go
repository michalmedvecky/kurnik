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
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// When EnsureTenant fails after creating tokens, every new token gets its
// Secret, with the endpoint, except a rotation's new token: the previous
// one still works.
func TestSaveReplacements(t *testing.T) {
	ctx := context.Background()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	env.Spec.Endpoint.URLs = []string{"https://pve.example.org:8006/"}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	r := &TenantReconciler{Client: cl}
	ns := TenantNamespace("team-a")
	st := &proxmox.TenantState{
		NewTokens: map[string]proxmox.Token{
			proxmox.ComponentCAPMOX: {ID: "kurnik-x7k2p-team-a@pve!capmox", Name: "capmox", Secret: "s1"},
			proxmox.ComponentCSI:    {ID: "kurnik-x7k2p-team-a@pve!csi-2", Name: "csi-2", Secret: "s2"},
			proxmox.ComponentCCM:    {ID: "kurnik-x7k2p-team-a@pve!ccm-3", Name: "ccm-3", Secret: "s3"},
		},
		Tokens: map[string][]string{"capmox": {"capmox"}, "csi": {"csi-2"}, "ccm": {"ccm-3", "ccm-2"}},
	}
	states := map[string]*tokenState{"capmox": {}, "csi": {want: proxmox.TokenWant{Current: "csi"}},
		"ccm": {want: proxmox.TokenWant{Current: "ccm-2", Rotate: true}}}
	if err := r.saveReplacements(ctx, tenant, ns, env, states, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	for comp, tok := range st.NewTokens {
		var s corev1.Secret
		err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: SecretName(comp)}, &s)
		if comp == proxmox.ComponentCCM {
			if err == nil {
				t.Errorf("the rotation's new ccm token was handed out: %s", s.Data["token"])
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", comp, err)
		}
		if string(s.Data["token"]) != tok.ID || string(s.Data["secret"]) != tok.Secret ||
			string(s.Data["url"]) != "https://pve.example.org:8006" {
			t.Errorf("%s: %s", comp, s.Data)
		}
	}
	if err := r.saveReplacements(ctx, tenant, ns, env, states, &proxmox.TenantState{}, time.Now()); err != nil {
		t.Errorf("no new tokens: %v", err)
	}
}

func TestHostAddressCache(t *testing.T) {
	ctx := context.Background()
	var c hostAddressCache
	calls := 0
	answer := []string{"192.0.2.11/32"}
	var fail error
	read := func(context.Context) ([]string, error) {
		calls++
		if fail != nil {
			return nil, fail
		}
		return slices.Clone(answer), nil
	}
	t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	version := "uid-1/1"
	get := func(env string, at time.Time) ([]string, error) { return c.get(ctx, env, version, at, read) }

	got, err := get("lab", t0)
	if err != nil || !slices.Equal(got, answer) || calls != 1 {
		t.Fatalf("first read: %v %v, %d calls", got, err, calls)
	}
	// Many tenants of one environment within the TTL: one read.
	for i := range 5 {
		if _, err := get("lab", t0.Add(time.Duration(i)*10*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("%d reads within the TTL, want 1", calls)
	}
	// A caller that changes the slice does not change the cache.
	got[0] = "203.0.113.1/32"
	if again, _ := get("lab", t0.Add(time.Second)); again[0] != answer[0] {
		t.Errorf("the cache was changed through a returned slice: %v", again)
	}
	// Another environment reads its own.
	if _, err := get("other", t0); err != nil || calls != 2 {
		t.Errorf("other environment: %v, %d calls", err, calls)
	}
	// After the TTL the addresses are read again.
	answer = []string{"192.0.2.12/32"}
	if got, _ := get("lab", t0.Add(hostAddressTTL)); !slices.Equal(got, answer) || calls != 3 {
		t.Errorf("after the TTL: %v, %d calls", got, calls)
	}
	// A clock that went back does not keep an entry forever.
	_, _ = get("lab", t0.Add(-time.Hour))
	if calls != 4 {
		t.Errorf("clock went back: %d calls", calls)
	}
	// A changed spec (new endpoints) or a new object of the same name is
	// read again at once.
	version = "uid-1/2"
	if _, err := get("lab", t0.Add(-time.Hour+time.Second)); err != nil || calls != 5 {
		t.Errorf("new version: %v, %d calls", err, calls)
	}
	// Errors are not kept: the next call reads again.
	fail = errors.New("node pve2 unreachable")
	later := t0.Add(10 * time.Minute)
	if _, err := get("lab", later); err == nil {
		t.Fatal("the error was swallowed")
	}
	fail = nil
	if _, err := get("lab", later.Add(time.Second)); err != nil || calls != 7 {
		t.Errorf("after an error: %v, %d calls", err, calls)
	}
}

func TestSetIsolated(t *testing.T) {
	cases := []struct {
		name   string
		cond   *metav1.Condition
		want   metav1.ConditionStatus
		reason string
	}{
		{"environment not checked yet", nil, metav1.ConditionFalse, "FirewallUnknown"},
		{"environment unknown", &metav1.Condition{Type: ConditionFirewallOn, Status: metav1.ConditionUnknown, Reason: "Checking"},
			metav1.ConditionFalse, "FirewallUnknown"},
		{"datacenter firewall off", &metav1.Condition{Type: ConditionFirewallOn, Status: metav1.ConditionFalse,
			Reason: "DatacenterFirewallOff", Message: "off"}, metav1.ConditionFalse, "DatacenterFirewallOff"},
		{"firewall on", &metav1.Condition{Type: ConditionFirewallOn, Status: metav1.ConditionTrue, Reason: "On"},
			metav1.ConditionTrue, "FirewallRules"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
			env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
			if tc.cond != nil {
				meta.SetStatusCondition(&env.Status.Conditions, *tc.cond)
			}
			setIsolated(tenant, env, "kurnik-x7k2p-abc")
			c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionIsolated)
			if c == nil || c.Status != tc.want || c.Reason != tc.reason {
				t.Fatalf("Isolated = %+v, want %s/%s", c, tc.want, tc.reason)
			}
			if c.Status == metav1.ConditionFalse && !strings.Contains(c.Message, "not") {
				t.Errorf("message does not say what is missing: %q", c.Message)
			}
		})
	}
}

// A tenant hears of its environment's firewall being turned on or off.
func TestFirewallOnChanged(t *testing.T) {
	env := func(s metav1.ConditionStatus) *kurnikv1.ProxmoxEnvironment {
		e := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
		if s != "" {
			meta.SetStatusCondition(&e.Status.Conditions, metav1.Condition{Type: ConditionFirewallOn, Status: s, Reason: "R"})
		}
		return e
	}
	cases := []struct {
		name     string
		old, new metav1.ConditionStatus
		want     bool
	}{
		{"first report", "", metav1.ConditionTrue, true},
		{"turned off", metav1.ConditionTrue, metav1.ConditionFalse, true},
		{"unchanged", metav1.ConditionTrue, metav1.ConditionTrue, false},
		{"still not reported", "", "", false},
	}
	for _, tc := range cases {
		if got := firewallOnChanged.Update(event.UpdateEvent{ObjectOld: env(tc.old), ObjectNew: env(tc.new)}); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if firewallOnChanged.Create(event.CreateEvent{Object: env(metav1.ConditionTrue)}) {
		t.Error("a create passes; the generation predicate already handles it")
	}
}

// A tenant whose status names its flat pool was made before parent pools
// and keeps that pool: moving would replace its clusters' nodes (product
// owner, 2026-12-18). A new tenant, or one already nested, gets the nested
// pool.
func TestTenantPlanKeepsFlatPool(t *testing.T) {
	inst := Installation{ID: "x7k2p"}
	env := &kurnikv1.ProxmoxEnvironment{}
	for status, want := range map[string]string{
		"":                    "kurnik-x7k2p/team-a",
		"kurnik-x7k2p/team-a": "kurnik-x7k2p/team-a",
		"kurnik-x7k2p-team-a": "kurnik-x7k2p-team-a",
	} {
		tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
		tenant.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "198.51.100.0/24"}}
		tenant.Status.Proxmox.Pool = status
		if got := (&TenantReconciler{}).plan(inst, env, tenant).Pool(); got != want {
			t.Errorf("status pool %q: pool %q, want %q", status, got, want)
		}
	}
}

// A tenant whose status names its one user keeps it with its tokens; a new
// one gets a user per token (decision 0030, point 6), and its status names
// no user.
func TestTenantPlanKeepsOneUser(t *testing.T) {
	inst := Installation{ID: "x7k2p"}
	env := &kurnikv1.ProxmoxEnvironment{}
	for status, want := range map[string]bool{"": true, "kurnik-x7k2p-team-a@pve": false} {
		tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
		tenant.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "198.51.100.0/24"}}
		tenant.Status.Proxmox.User = status
		p := (&TenantReconciler{}).plan(inst, env, tenant)
		if p.ComponentUsers != want {
			t.Errorf("status user %q: ComponentUsers=%v", status, p.ComponentUsers)
		}
		if got := statusUser(p); got != status {
			t.Errorf("status user %q written back as %q", status, got)
		}
	}
}
