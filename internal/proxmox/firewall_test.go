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

package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fwFake keeps firewall state the way Proxmox does: a new rule goes to the
// top, a group or ipset must be empty (or forced) to be deleted.
type fwFake struct {
	ipsets  map[string][]ipsetEntry
	rules   map[string][]fwRule // group or "vm/<id>" -> rules
	options map[string]url.Values
	changes int
}

func newFwFake() *fwFake {
	return &fwFake{ipsets: map[string][]ipsetEntry{}, rules: map[string][]fwRule{}, options: map[string]url.Values{}}
}

func (f *fwFake) rulesKey(p string) (string, bool) {
	if g, ok := strings.CutPrefix(p, "/cluster/firewall/groups/"); ok {
		return g, true
	}
	if rest, ok := strings.CutPrefix(p, "/nodes/pve1/qemu/"); ok {
		id, tail, _ := strings.Cut(rest, "/")
		if tail == "firewall/rules" || strings.HasPrefix(tail, "firewall/rules/") {
			return "vm/" + id + strings.TrimPrefix(tail, "firewall/rules"), true
		}
	}
	return "", false
}

func (f *fwFake) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json"))
	reply := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = w.Write([]byte(`{"data":` + string(b) + `}`))
	}
	notFound := func() { http.Error(w, `{"message":"no such object"}`, http.StatusInternalServerError) }
	if r.Method != http.MethodGet {
		f.changes++
	}
	switch {
	case p == "/cluster/firewall/ipset" && r.Method == http.MethodPost:
		f.ipsets[r.Form.Get("name")] = []ipsetEntry{}
		reply(nil)
	case p == "/cluster/firewall/groups" && r.Method == http.MethodPost:
		f.rules[r.Form.Get("group")] = []fwRule{}
		reply(nil)
	case strings.HasPrefix(p, "/cluster/firewall/ipset/"):
		name, cidr, _ := strings.Cut(strings.TrimPrefix(p, "/cluster/firewall/ipset/"), "/")
		entries, ok := f.ipsets[name]
		if !ok {
			notFound()
			return
		}
		switch {
		case r.Method == http.MethodGet:
			reply(entries)
		case r.Method == http.MethodPost:
			f.ipsets[name] = append(entries, ipsetEntry{CIDR: r.Form.Get("cidr"), Comment: r.Form.Get("comment")})
			reply(nil)
		case cidr != "":
			f.ipsets[name] = slices.DeleteFunc(entries, func(e ipsetEntry) bool { return e.CIDR == cidr })
			reply(nil)
		case len(entries) > 0 && r.URL.Query().Get("force") != "1":
			http.Error(w, `{"message":"IPSet is not empty"}`, http.StatusInternalServerError)
		default:
			delete(f.ipsets, name)
			reply(nil)
		}
	case strings.HasSuffix(p, "/firewall/options"):
		if r.Method == http.MethodPut {
			f.options[p] = r.PostForm
			reply(nil)
			return
		}
		o := f.options[p]
		e, _ := strconv.Atoi(o.Get("enable"))
		reply(map[string]any{"enable": e, "policy_in": o.Get("policy_in")})
	default:
		key, ok := f.rulesKey(p)
		if !ok {
			notFound()
			return
		}
		name, pos, hasPos := strings.Cut(key, "/")
		if strings.HasPrefix(key, "vm/") {
			parts := strings.SplitN(key, "/", 3)
			name, pos, hasPos = parts[0]+"/"+parts[1], "", len(parts) == 3
			if hasPos {
				pos = parts[2]
			}
		}
		rules, exists := f.rules[name]
		if !exists && !strings.HasPrefix(name, "vm/") {
			notFound()
			return
		}
		switch {
		case r.Method == http.MethodGet:
			for i := range rules {
				rules[i].Pos = i
			}
			reply(rules)
		case r.Method == http.MethodPost:
			e, _ := strconv.Atoi(r.Form.Get("enable"))
			nr := fwRule{Type: r.Form.Get("type"), Action: r.Form.Get("action"), Source: r.Form.Get("source"), Enable: e}
			f.rules[name] = append([]fwRule{nr}, rules...)
			reply(nil)
		case hasPos:
			i, _ := strconv.Atoi(pos)
			f.rules[name] = slices.Delete(rules, i, i+1)
			reply(nil)
		case len(rules) > 0:
			http.Error(w, `{"message":"Security group is not empty"}`, http.StatusInternalServerError)
		default:
			delete(f.rules, name)
			reply(nil)
		}
	}
}

func fwClient(t *testing.T, f *fwFake) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
}

func fwPlan(tenant, cidr string) TenantPlan {
	return TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: tenant, SubnetCIDR: cidr}
}

func TestTenantFirewall(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	a, b := fwPlan("team-a", "192.0.2.0/24"), fwPlan("team-b", "198.51.100.0/24")
	for _, p := range []TenantPlan{a, b, a} {
		if err := c.EnsureTenantFirewall(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(a.FirewallGroup()); got != maxGroupName {
		t.Errorf("group name %q has %d characters", a.FirewallGroup(), got)
	}
	if a.FirewallGroup() == b.FirewallGroup() {
		t.Error("two tenants share a group")
	}
	want := []fwRule{
		{Pos: 0, Type: "in", Action: "ACCEPT", Source: "+kurnik-x7k2p-team-a", Enable: 1},
		{Pos: 1, Type: "in", Action: "DROP", Source: "+kurnik-x7k2p-tenants", Enable: 1},
	}
	var got []fwRule
	if err := c.Get(ctx, pathFwGroups+a.FirewallGroup(), nil, &got); err != nil || !slices.Equal(got, want) {
		t.Fatalf("group rules = %+v, %v", got, err)
	}
	if n := len(f.ipsets["kurnik-x7k2p-tenants"]); n != 2 {
		t.Errorf("tenants ipset has %d entries", n)
	}
	// Reconciling an unchanged tenant changes nothing.
	before := f.changes
	if err := c.EnsureTenantFirewall(ctx, a); err != nil {
		t.Fatal(err)
	}
	if f.changes != before {
		t.Errorf("an unchanged tenant made %d changes", f.changes-before)
	}
	// A new subnet replaces the old one.
	a.SubnetCIDR = "203.0.113.0/24"
	if err := c.EnsureTenantFirewall(ctx, a); err != nil {
		t.Fatal(err)
	}
	if e := f.ipsets["kurnik-x7k2p-team-a"]; len(e) != 1 || e[0].CIDR != a.SubnetCIDR {
		t.Errorf("team-a ipset = %+v", e)
	}
	if e := f.ipsets["kurnik-x7k2p-tenants"]; len(e) != 2 {
		t.Errorf("tenants ipset = %+v", e)
	}
	// Deleting one tenant keeps the other's; deleting the last removes all.
	if err := c.DeleteTenantFirewall(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.rules[a.FirewallGroup()]; ok {
		t.Error("team-a group stays")
	}
	if e := f.ipsets["kurnik-x7k2p-tenants"]; len(e) != 1 || e[0].CIDR != b.SubnetCIDR {
		t.Errorf("tenants ipset after team-a = %+v", e)
	}
	if err := c.DeleteTenantFirewall(ctx, b); err != nil {
		t.Fatal(err)
	}
	if len(f.ipsets) != 0 || len(f.rules) != 0 {
		t.Errorf("left: ipsets %v, groups %v", f.ipsets, f.rules)
	}
	// Deleting again is fine.
	if err := c.DeleteTenantFirewall(ctx, b); err != nil {
		t.Fatal(err)
	}
}

func TestVMFirewall(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	group := fwPlan("team-a", "192.0.2.0/24").FirewallGroup()
	// A clone of a template that carries other rules.
	f.rules["vm/104001"] = []fwRule{{Type: "in", Action: "ACCEPT", Enable: 1}}
	changed, err := c.EnsureVMFirewall(ctx, "pve1", 104001, group)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if r := f.rules["vm/104001"]; len(r) != 1 || r[0].Type != "group" || r[0].Action != group {
		t.Errorf("VM rules = %+v", r)
	}
	o := f.options["/nodes/pve1/qemu/104001/firewall/options"]
	if o.Get("enable") != "1" || o.Get("policy_in") != "ACCEPT" {
		t.Errorf("VM options = %v", o)
	}
	changed, err = c.EnsureVMFirewall(ctx, "pve1", 104001, group)
	if err != nil || changed {
		t.Errorf("second run: changed=%v err=%v", changed, err)
	}
	if _, err := c.EnsureVMFirewall(ctx, "pve1", 2001, group); err == nil {
		t.Error("a VM outside the range was changed")
	}
}
