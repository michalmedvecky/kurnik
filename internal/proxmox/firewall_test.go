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
	"errors"
	"fmt"
	"maps"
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
	ipsets   map[string][]ipsetEntry // cluster ipsets by name, VM ipsets by "<vmid>/<name>"
	rules    map[string][]fwRule     // group or "vm/<id>" -> rules
	options  map[string]url.Values
	net0     map[string]string // vmid -> net0
	comments map[string]string // group -> comment
	changes  int
	failOnce string // a DELETE of this path fails once
	forbid   bool   // datacenter firewall changes are refused, as without Sys.Modify
	pending  bool   // device changes stay pending, as on a running VM
}

func newFwFake() *fwFake {
	return &fwFake{ipsets: map[string][]ipsetEntry{}, rules: map[string][]fwRule{}, options: map[string]url.Values{},
		net0: map[string]string{}, comments: map[string]string{}}
}

// ipsetPath maps a cluster or VM ipset path to the fake's key and the rest.
func ipsetPath(p string) (prefix, rest string, ok bool) {
	if rest, ok := strings.CutPrefix(p, "/cluster/firewall/ipset"); ok {
		return "", strings.TrimPrefix(rest, "/"), true
	}
	if r, ok := strings.CutPrefix(p, "/nodes/pve1/qemu/"); ok {
		id, tail, _ := strings.Cut(r, "/")
		if rest, ok := strings.CutPrefix(tail, "firewall/ipset"); ok {
			return id + "/", strings.TrimPrefix(rest, "/"), true
		}
	}
	return "", "", false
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

// config answers a VM's configuration: its network devices. net0 is kept
// under the VMID, other devices under "<vmid>/<device>".
func (f *fwFake) config(r *http.Request, id string) map[string]string {
	if r.Method == http.MethodPut && !f.pending {
		for k := range r.Form {
			f.net0[id+"/"+k] = r.Form.Get(k)
		}
		if r.Form.Has("net0") {
			f.net0[id] = r.Form.Get("net0")
		}
	}
	cfg := map[string]string{"net0": f.net0[id]}
	for k, v := range f.net0 {
		if key, ok := strings.CutPrefix(k, id+"/"); ok && key != "net0" {
			cfg[key] = v
		}
	}
	return cfg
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
	if f.forbid && r.Method != http.MethodGet && strings.HasPrefix(p, "/cluster/firewall") {
		http.Error(w, `{"message":"Permission check failed (/, Sys.Modify)"}`, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodDelete && p == f.failOnce {
		f.failOnce = ""
		http.Error(w, `{"message":"try again"}`, http.StatusServiceUnavailable)
		return
	}
	pre, rest, isIPSet := ipsetPath(p)
	switch {
	case isIPSet && rest == "" && pre == "" && r.Method == http.MethodGet:
		out := []map[string]string{}
		for n := range f.ipsets {
			if !strings.Contains(n, "/") {
				out = append(out, map[string]string{"name": n})
			}
		}
		reply(out)
	case isIPSet && rest == "" && r.Method == http.MethodPost:
		f.ipsets[pre+r.Form.Get("name")] = []ipsetEntry{}
		reply(nil)
	case p == "/cluster/firewall/groups" && r.Method == http.MethodPost:
		f.rules[r.Form.Get("group")] = []fwRule{}
		f.comments[r.Form.Get("group")] = r.Form.Get("comment")
		reply(nil)
	case p == "/cluster/firewall/groups":
		var out []map[string]string
		for g := range f.rules {
			if !strings.HasPrefix(g, "vm/") {
				out = append(out, map[string]string{"group": g, "comment": f.comments[g]})
			}
		}
		reply(out)
	case strings.HasSuffix(p, "/config"):
		reply(f.config(r, strings.Split(p, "/")[4]))
	case isIPSet:
		f.serveIPSet(w, r, pre, rest, reply, notFound)
	case strings.HasSuffix(p, "/firewall/options"):
		if r.Method == http.MethodPut {
			o := f.options[p]
			if o == nil {
				o = url.Values{}
			}
			maps.Copy(o, r.PostForm)
			f.options[p] = o
			reply(nil)
			return
		}
		o := f.options[p]
		e, _ := strconv.Atoi(o.Get("enable"))
		ipf, _ := strconv.Atoi(o.Get("ipfilter"))
		reply(map[string]any{"enable": e, "policy_in": o.Get("policy_in"), "ipfilter": ipf})
	default:
		f.serveRules(w, r, p, reply, notFound)
	}
}

func (f *fwFake) serveIPSet(w http.ResponseWriter, r *http.Request, pre, rest string, reply func(any),
	notFound func()) {
	name, cidr, _ := strings.Cut(rest, "/")
	name = pre + name
	entries, ok := f.ipsets[name]
	if !ok {
		notFound()
		return
	}
	switch {
	case r.Method == http.MethodGet:
		reply(entries)
	case r.Method == http.MethodPost:
		cidr := hostCIDR(r.Form.Get("cidr")) // as Proxmox lists it
		if slices.ContainsFunc(entries, func(e ipsetEntry) bool { return e.CIDR == cidr }) {
			http.Error(w, `{"message":"address already exists"}`, http.StatusBadRequest)
			return
		}
		f.ipsets[name] = append(entries, ipsetEntry{CIDR: cidr, Comment: r.Form.Get("comment")})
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
}

func fwClient(t *testing.T, f *fwFake) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
}

func fwPlan(tenant, cidr string) TenantPlan {
	return TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: tenant, SubnetCIDR: cidr,
		ProxmoxAddresses: []string{"192.0.2.1/32", "198.51.100.10/32"}}
}

// Datacenter objects of a tenant made before decision 0030, point 4: deleting
// one tenant keeps the other's; deleting the last removes all.
func TestDeleteLegacyTenantFirewall(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	a, b := fwPlan("team-a", "192.0.2.0/24"), fwPlan("team-b", "198.51.100.0/24")
	for _, p := range []TenantPlan{a, b} {
		if err := c.legacyTenantFirewall(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(a.FirewallGroup()); got != maxGroupName {
		t.Errorf("group name %q has %d characters", a.FirewallGroup(), got)
	}
	if err := c.DeleteTenantFirewall(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.rules[a.FirewallGroup()]; ok {
		t.Error("team-a group stays")
	}
	if e := f.ipsets["kurnik-x7k2p-_tenants"]; len(e) != 1 || e[0].CIDR != b.SubnetCIDR {
		t.Errorf("tenants ipset after team-a = %+v", e)
	}
	// A failure while the last tenant goes leaves nothing behind on retry.
	f.failOnce = pathFwIPSet + "kurnik-x7k2p-_proxmox"
	if err := c.DeleteTenantFirewall(ctx, b); err == nil {
		t.Fatal("the failed delete of the Proxmox hosts ipset is not reported")
	}
	if err := c.DeleteTenantFirewall(ctx, b); err != nil {
		t.Fatal(err)
	}
	if len(f.ipsets) != 0 || len(f.rules) != 0 {
		t.Errorf("left: ipsets %v, groups %v", f.ipsets, f.rules)
	}
	// Deleting again, or a tenant that never had them, is fine, and needs
	// no right on the datacenter firewall.
	f.forbid = true
	if err := c.DeleteTenantFirewall(ctx, b); err != nil {
		t.Fatal(err)
	}
}

// Without Sys.Modify the old objects stay, named, and the tenant can go.
func TestDeleteLegacyTenantFirewallForbidden(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	a := fwPlan("team-a", "192.0.2.0/24")
	if err := c.legacyTenantFirewall(ctx, a); err != nil {
		t.Fatal(err)
	}
	f.forbid = true
	err := c.DeleteTenantFirewall(ctx, a)
	left, ok := errors.AsType[*LegacyFirewallLeft](err)
	if !ok || !strings.Contains(err.Error(), a.FirewallGroup()) || !strings.Contains(err.Error(), a.IPSet()) {
		t.Fatalf("err = %v", err)
	}
	if len(left.Objects) == 0 {
		t.Error("no objects named")
	}
}

// vmFw is a VM firewall of team-a, with team-b as the other tenant.
func vmFw(vmid int) VMFirewall {
	return VMFirewall{Prefix: "kurnik-x7k2p-", Node: "pve1", VMID: vmid, Own: []string{"192.0.2.0/24"},
		Tenants: []string{"192.0.2.0/24", "198.51.100.0/24"}, Hosts: []string{"192.0.2.1/32", "198.51.100.10/32"}}
}

var wantVMRules = []fwRule{
	{Pos: 0, Type: "in", Action: "ACCEPT", Source: "+guest/kurnik-x7k2p-own", Enable: 1},
	{Pos: 1, Type: "in", Action: "DROP", Source: "+guest/kurnik-x7k2p-tenants", Enable: 1},
	{Pos: 2, Type: "out", Action: "DROP", Dest: "+guest/kurnik-x7k2p-proxmox", Enable: 1},
}

// The VM holds its tenant's rules and ipsets itself; an exception for host
// access goes ahead of the drop, and taking it away closes it again.
func TestVMFirewallRules(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	v := vmFw(104003)
	f.options["/nodes/pve1/qemu/104003/firewall/options"] = url.Values{"enable": {"1"}, "policy_in": {"DROP"}}
	f.net0["104003"] = "virtio=BC:24:11:00:00:03,bridge=kx7k0001,firewall=1"
	if _, _, err := c.EnsureVMFirewall(ctx, v); err != nil {
		t.Fatal(err)
	}
	if r := f.rules["vm/104003"]; !slices.Equal(withPos(r), wantVMRules) {
		t.Errorf("VM rules = %+v", r)
	}
	if e := f.ipsets["104003/kurnik-x7k2p-tenants"]; len(e) != 2 {
		t.Errorf("tenants ipset = %+v", e)
	}
	if e := f.ipsets["104003/kurnik-x7k2p-proxmox"]; len(e) != 2 || e[0].CIDR != "192.0.2.1" {
		t.Errorf("hosts ipset = %+v", e)
	}
	// Unchanged: nothing written.
	if ch, _, err := c.EnsureVMFirewall(ctx, v); err != nil || len(ch) != 0 {
		t.Errorf("unchanged VM: changed %v, %v", ch, err)
	}
	// A new tenant and a changed host: only the ipsets change.
	v.Tenants = append(v.Tenants, "203.0.113.0/24")
	v.Hosts = []string{"192.0.2.1/32", "2001:db8::1/128"}
	ch, _, err := c.EnsureVMFirewall(ctx, v)
	if err != nil || !slices.Equal(ch, []string{"kurnik-x7k2p-tenants", "kurnik-x7k2p-proxmox"}) {
		t.Errorf("new tenant: changed %v, %v", ch, err)
	}
	if e := f.ipsets["104003/kurnik-x7k2p-proxmox"]; len(e) != 2 || e[1].CIDR != "2001:db8::1" {
		t.Errorf("hosts ipset = %+v", e)
	}
	// Host access.
	v.HostAccess = []HostRule{{Proto: "udp", Dport: "53"}, {Proto: "icmp"}}
	if _, _, err := c.EnsureVMFirewall(ctx, v); err != nil {
		t.Fatal(err)
	}
	hosts := "+guest/kurnik-x7k2p-proxmox"
	wantOpen := append(slices.Clone(wantVMRules[:2]),
		fwRule{Pos: 2, Type: "out", Action: "ACCEPT", Dest: hosts, Proto: "udp", Dport: "53", Enable: 1},
		fwRule{Pos: 3, Type: "out", Action: "ACCEPT", Dest: hosts, Proto: "icmp", Enable: 1},
		fwRule{Pos: 4, Type: "out", Action: "DROP", Dest: hosts, Enable: 1})
	if r := f.rules["vm/104003"]; !slices.Equal(withPos(r), wantOpen) {
		t.Errorf("VM rules with host access = %+v", r)
	}
	v.HostAccess = nil
	if _, _, err := c.EnsureVMFirewall(ctx, v); err != nil {
		t.Fatal(err)
	}
	if r := f.rules["vm/104003"]; !slices.Equal(withPos(r), wantVMRules) {
		t.Errorf("VM rules after host access is taken away = %+v", r)
	}
	// Link-local alone is no known host, and a VM without subnets gets
	// nothing: both fail and change nothing.
	before := f.changes
	only := v
	only.Hosts = []string{linkLocal6}
	if _, _, err := c.EnsureVMFirewall(ctx, only); err == nil {
		t.Error("a VM is opened with no known Proxmox host address")
	}
	only = v
	only.Own = nil
	if _, _, err := c.EnsureVMFirewall(ctx, only); err == nil || f.changes != before {
		t.Errorf("a VM without its tenant's subnets: %v, %d writes", err, f.changes-before)
	}
}

// withPos numbers rules as Proxmox lists them.
func withPos(r []fwRule) []fwRule {
	out := slices.Clone(r)
	for i := range out {
		out[i].Pos = i
	}
	return out
}

func TestVMFirewall(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	v := vmFw(104001)
	v.Sources = []string{"192.0.2.0/24"}
	// A clone of a closed template that carries a stray rule, with a NIC
	// without the firewall flag.
	f.rules["vm/104001"] = []fwRule{{Type: "in", Action: "ACCEPT", Enable: 1}}
	f.options["/nodes/pve1/qemu/104001/firewall/options"] = url.Values{"enable": {"1"}, "policy_in": {"DROP"}}
	f.net0["104001"] = "virtio=BC:24:11:00:00:01,bridge=kx7k0001,firewall=0"
	changed, nicFlag, err := c.EnsureVMFirewall(ctx, v)
	if err != nil || !nicFlag || len(changed) != 7 {
		t.Fatalf("changed=%v nicFlag=%v err=%v", changed, nicFlag, err)
	}
	if r := f.rules["vm/104001"]; !slices.Equal(withPos(r), wantVMRules) {
		t.Errorf("VM rules = %+v", r)
	}
	if e := f.ipsets["104001/ipfilter-net0"]; len(e) != 1 || e[0].CIDR != v.Sources[0] {
		t.Errorf("ipfilter-net0 = %+v", e)
	}
	if n := f.net0["104001"]; n != "virtio=BC:24:11:00:00:01,bridge=kx7k0001,firewall=1" {
		t.Errorf("net0 = %s", n)
	}
	o := f.options["/nodes/pve1/qemu/104001/firewall/options"]
	if o.Get("enable") != "1" || o.Get("policy_in") != "ACCEPT" || o.Get("ipfilter") != "1" {
		t.Errorf("VM options = %v", o)
	}
	changed, nicFlag, err = c.EnsureVMFirewall(ctx, v)
	if err != nil || len(changed) != 0 || nicFlag {
		t.Errorf("second run: changed=%v nicFlag=%v err=%v", changed, nicFlag, err)
	}
	// Drift on an open VM: it is closed while the rules are put back.
	f.rules["vm/104001"] = nil
	before := len(f.options)
	changed, _, err = c.EnsureVMFirewall(ctx, v)
	if err != nil || !slices.Equal(changed, []string{"rules", "options"}) || len(f.options) != before {
		t.Errorf("drift: changed=%v err=%v", changed, err)
	}
	// Without sources the IP filter goes off.
	v.Sources = nil
	if _, _, err := c.EnsureVMFirewall(ctx, v); err != nil {
		t.Fatal(err)
	}
	if o := f.options["/nodes/pve1/qemu/104001/firewall/options"]; o.Get("ipfilter") != "0" {
		t.Errorf("ipfilter = %q", o.Get("ipfilter"))
	}
	if _, ok := f.ipsets["104001/ipfilter-net0"]; ok {
		t.Error("ipfilter-net0 stays, and Proxmox filters on it whatever the option says")
	}
	v.VMID = 2001
	if _, _, err := c.EnsureVMFirewall(ctx, v); err == nil {
		t.Error("a VM outside the range was changed")
	}
}

// The platform writes the VM's network devices, so the CAPMOX token needs no
// VM.Config.Network; the MAC address of a device it keeps.
func TestVMFirewallWritesNICs(t *testing.T) {
	f := newFwFake()
	c := fwClient(t, f)
	ctx := context.Background()
	mtu := 1450
	v := vmFw(104002)
	v.NICs = []NIC{{Name: "net0", Bridge: "kx7k0001"}, {Name: "net1", Model: "e1000", Bridge: "kx7k0001", MTU: &mtu}}
	f.options["/nodes/pve1/qemu/104002/firewall/options"] = url.Values{"enable": {"1"}, "policy_in": {"DROP"}}
	// A fresh clone: the template's net0 on another bridge, no net1.
	f.net0["104002"] = "virtio=BC:24:11:00:00:02,bridge=vmbr0"
	changed, nicFlag, err := c.EnsureVMFirewall(ctx, v)
	if err != nil || nicFlag || !slices.Contains(changed, "net0") || !slices.Contains(changed, "net1") {
		t.Fatalf("changed=%v nicFlag=%v err=%v", changed, nicFlag, err)
	}
	if n := f.net0["104002"]; n != "virtio=BC:24:11:00:00:02,bridge=kx7k0001,firewall=1" {
		t.Errorf("net0 = %s", n)
	}
	if n := f.net0["104002/net1"]; n != "e1000,bridge=kx7k0001,mtu=1450,firewall=1" {
		t.Errorf("net1 = %s", n)
	}
	changed, _, err = c.EnsureVMFirewall(ctx, v)
	if err != nil || len(changed) != 0 {
		t.Errorf("second run: changed=%v err=%v", changed, err)
	}
	// The flag taken off, by anyone: put back, the VM closed meanwhile.
	f.net0["104002"] = "virtio=BC:24:11:00:00:02,bridge=kx7k0001,firewall=0"
	if changed, _, err = c.EnsureVMFirewall(ctx, v); err != nil || !slices.Contains(changed, "net0") {
		t.Errorf("flag off: changed=%v err=%v", changed, err)
	}
	// On a running VM the change stays pending: the VM stays closed.
	f.pending = true
	f.net0["104002"] = "virtio=BC:24:11:00:00:02,bridge=kx7k0001,firewall=0"
	if _, _, err := c.EnsureVMFirewall(ctx, v); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Errorf("pending device: err=%v", err)
	}
	if o := f.options["/nodes/pve1/qemu/104002/firewall/options"]; o.Get("policy_in") != "DROP" {
		t.Errorf("VM options while the device is pending = %v", o)
	}
	f.pending = false
	v.NICs = []NIC{{Name: "eth0", Bridge: "kx7k0001"}}
	if _, _, err := c.EnsureVMFirewall(ctx, v); err == nil {
		t.Error("a device name Proxmox does not know was written")
	}
}

func TestNICMatchesWhatCAPMOXCompares(t *testing.T) {
	vlan, q := 100, 4
	n := NIC{Name: "net0", Bridge: "vmbr1", VLAN: &vlan, Queues: &q}
	for cur, want := range map[string]bool{
		"virtio=A6:23:64:4D:84:CB,bridge=vmbr1,tag=100,queues=4,firewall=1": true,
		"virtio=A6:23:64:4D:84:CB,bridge=vmbr1,firewall=1,queues=4,tag=100": true,
		"virtio=A6:23:64:4D:84:CB,bridge=vmbr1,tag=100,queues=4":            false,
		"virtio=A6:23:64:4D:84:CB,bridge=vmbr2,tag=100,queues=4,firewall=1": false,
		"e1000=A6:23:64:4D:84:CB,bridge=vmbr1,tag=100,queues=4,firewall=1":  false,
		"virtio=A6:23:64:4D:84:CB,bridge=vmbr1,queues=4,firewall=1":         false,
		"": false,
	} {
		if got := n.matches(cur); got != want {
			t.Errorf("matches(%q) = %v, want %v", cur, got, want)
		}
	}
	if got := n.value("virtio=A6:23:64:4D:84:CB,bridge=vmbr0"); got != "virtio=A6:23:64:4D:84:CB,bridge=vmbr1,tag=100,queues=4,firewall=1" {
		t.Errorf("value = %s", got)
	}
}

func TestHostAddresses(t *testing.T) {
	answers := map[string]string{
		"/api2/json/cluster/status": `{"data":[{"type":"cluster","name":"lab"},` +
			`{"type":"node","name":"pve1","ip":"192.0.2.11","online":1},{"type":"node","name":"pve2","ip":"192.0.2.12","online":0}]}`,
		"/api2/json/nodes/pve1/network": `{"data":[{"iface":"vmbr0","address":"192.0.2.11"},` +
			`{"iface":"eno2","address":"198.51.100.11","address6":"2001:db8::11"},{"iface":"lo","address":"127.0.0.1"},{"iface":"eno3"},{"iface":"eno4","address":"::ffff:198.51.100.12"}]}`,
		"/api2/json/cluster/sdn/vnets":                  `{"data":[{"vnet":"kx7k0001"},{"vnet":"other"}]}`,
		"/api2/json/cluster/sdn/vnets/kx7k0001/subnets": `{"data":[{"gateway":"203.0.113.1"}]}`,
		"/api2/json/cluster/sdn/vnets/other/subnets":    `{"data":[{"gateway":""}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(a))
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	got, err := c.HostAddresses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.11/32", "192.0.2.12/32", "198.51.100.11/32", "198.51.100.12/32", "2001:db8::11/128", "203.0.113.1/32", "fe80::/10"}
	if !slices.Equal(got, want) {
		t.Errorf("HostAddresses = %v, want %v", got, want)
	}
}

func TestHostCIDR(t *testing.T) {
	for in, want := range map[string]string{"192.0.2.1/32": "192.0.2.1", "2001:0db8::0001/128": "2001:db8::1",
		"fe80::/10": "fe80::/10", "192.0.2.1": "192.0.2.1"} {
		if got := hostCIDR(in); got != want {
			t.Errorf("hostCIDR(%q) = %q, want %q", in, got, want)
		}
	}
}

// legacyTenantFirewall writes a tenant's datacenter security group and
// ipsets the way kurnik did before decision 0030, point 4, for the tests of
// their removal.
func (c *Client) legacyTenantFirewall(ctx context.Context, p TenantPlan) error {
	all := TenantsIPSet(p.Prefix)
	inst := "kurnik " + p.Prefix[:len(p.Prefix)-1]
	if err := c.ensureIPSet(ctx, all, inst+" tenant subnets", p.SubnetCIDR, p.tenantComment()); err != nil {
		return err
	}
	if err := c.ensureIPSet(ctx, p.IPSet(), inst+" "+p.tenantComment(), p.SubnetCIDR, p.tenantComment()); err != nil {
		return err
	}
	if !slices.ContainsFunc(p.ProxmoxAddresses, func(a string) bool { return a != linkLocal6 }) {
		return fmt.Errorf("no address of the Proxmox hosts is known; the tenant's VMs would reach the Proxmox API")
	}
	if err := c.ensureIPSetExact(ctx, ProxmoxIPSet(p.Prefix), inst+" Proxmox hosts", p.ProxmoxAddresses,
		proxmoxComment); err != nil {
		return err
	}
	group := p.FirewallGroup()
	comment := inst + " " + p.tenantComment()
	var groups []struct{ Group, Comment string }
	if err := c.Get(ctx, "/cluster/firewall/groups", nil, &groups); err != nil {
		return err
	}
	exists := false
	for _, g := range groups {
		if g.Group != group {
			continue
		}
		if g.Comment != comment {
			return fmt.Errorf("security group %s exists with the comment %q, not %q: two tenants' names hash "+
				"alike, or someone else made it; rename one of the tenants", group, g.Comment, comment)
		}
		exists = true
	}
	if !exists {
		if err := c.Post(ctx, "/cluster/firewall/groups",
			url.Values{ruleGroup: {group}, paramComment: {comment}}, nil); err != nil {
			return err
		}
	}
	want := []fwRule{
		{Type: "in", Action: policyAccept, Source: "+" + p.IPSet(), Enable: 1},
		{Type: "in", Action: policyDrop, Source: "+" + all, Enable: 1},
	}
	hosts := "+" + ProxmoxIPSet(p.Prefix)
	for _, h := range p.HostAccess {
		want = append(want, fwRule{Type: "out", Action: policyAccept, Dest: hosts, Proto: h.Proto, Dport: h.Dport, Enable: 1})
	}
	want = append(want, fwRule{Type: "out", Action: policyDrop, Dest: hosts, Enable: 1})
	return c.ensureRules(ctx, pathFwGroups+group, want)
}

// ensureIPSet makes sure the ipset exists and holds cidr under comment, and
// no other entry with that comment.
func (c *Client) ensureIPSet(ctx context.Context, name, setComment, cidr, comment string) error {
	if err := c.ensure(ctx, pathFwIPSet+name, "/cluster/firewall/ipset",
		url.Values{paramName: {name}, paramComment: {setComment}}); err != nil {
		return err
	}
	var entries []ipsetEntry
	if err := c.Get(ctx, pathFwIPSet+name, nil, &entries); err != nil {
		return err
	}
	have := false
	for _, e := range entries {
		switch {
		case e.CIDR == cidr:
			have = true
		case e.Comment == comment:
			if err := c.Delete(ctx, pathFwIPSet+name+"/"+url.PathEscape(e.CIDR), nil, nil); err != nil {
				return err
			}
		}
	}
	if have {
		return nil
	}
	return c.Post(ctx, pathFwIPSet+name, url.Values{paramCIDR: {cidr}, paramComment: {comment}}, nil)
}

// ensureIPSetExact makes the entries of the ipset marked with comment
// exactly cidrs; entries with another comment are left alone.
func (c *Client) ensureIPSetExact(ctx context.Context, name, setComment string, cidrs []string, comment string) error {
	if err := c.ensure(ctx, pathFwIPSet+name, "/cluster/firewall/ipset",
		url.Values{paramName: {name}, paramComment: {setComment}}); err != nil {
		return err
	}
	var entries []ipsetEntry
	if err := c.Get(ctx, pathFwIPSet+name, nil, &entries); err != nil {
		return err
	}
	// Proxmox lists a single address without its /32 or /128.
	want := map[string]string{}
	for _, cidr := range cidrs {
		want[hostCIDR(cidr)] = cidr
	}
	have := map[string]string{}
	for _, e := range entries {
		if e.Comment == comment {
			have[hostCIDR(e.CIDR)] = e.CIDR
		}
	}
	// New entries first, so that no address is let through while the set
	// is being corrected.
	for k, cidr := range want {
		if _, ok := have[k]; !ok {
			if err := c.Post(ctx, pathFwIPSet+name, url.Values{paramCIDR: {cidr}, paramComment: {comment}}, nil); err != nil {
				return err
			}
		}
	}
	for k, cidr := range have {
		if _, ok := want[k]; !ok {
			if err := c.Delete(ctx, pathFwIPSet+name+"/"+url.PathEscape(cidr), nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// serveRules answers the rules of a security group or a VM.
func (f *fwFake) serveRules(w http.ResponseWriter, r *http.Request, p string, reply func(any), notFound func()) {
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
		for _, k := range []string{"source", "dest"} {
			if set, ok := strings.CutPrefix(r.Form.Get(k), "+guest/"); ok {
				if _, exists := f.ipsets[strings.TrimPrefix(name, "vm/")+"/"+set]; !exists {
					http.Error(w, `{"message":"no such ipset '`+set+`'"}`, http.StatusBadRequest)
					return
				}
			}
		}
		e, _ := strconv.Atoi(r.Form.Get("enable"))
		nr := fwRule{Type: r.Form.Get("type"), Action: r.Form.Get("action"), Source: r.Form.Get("source"),
			Dest: r.Form.Get("dest"), Proto: r.Form.Get("proto"), Dport: r.Form.Get("dport"), Enable: e}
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
