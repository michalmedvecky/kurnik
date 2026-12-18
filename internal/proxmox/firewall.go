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
	"crypto/sha256"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Tenant isolation with the Proxmox VE firewall (decisions 0023 and 0030,
// point 4). Every tenant VM has its VM firewall on, and holds all of its
// tenant's rules itself, so the platform needs VM.Config.Network on the VM
// and no right on the datacenter firewall:
//
//	ipset <prefix>own      the tenant's own subnets
//	ipset <prefix>tenants  every tenant subnet of the installation
//	ipset <prefix>proxmox  every address of the Proxmox hosts
//	rules                  IN ACCEPT +guest/<prefix>own, IN DROP +guest/<prefix>tenants,
//	                       OUT ACCEPT to +guest/<prefix>proxmox per hostAccess entry,
//	                       OUT DROP to +guest/<prefix>proxmox, everything else
//
// A new tenant therefore changes <prefix>tenants on every VM of the
// installation. Proxmox skips a rule whose ipset is missing, so the ipsets
// are written before the rules that name them.
//
// The IP filter (ipset ipfilter-net0) is on only when the caller names the
// source addresses a VM may use: pod traffic between nodes carries pod
// addresses in native routing mode, so the tenant subnet alone is not
// enough (see the tenant isolation docs).
//
// Proxmox enforces VM firewalls only while the datacenter firewall is on.
//
// Before decision 0030 the rules lived in a datacenter security group per
// tenant, with datacenter ipsets (FirewallGroup, IPSet, TenantsIPSet,
// ProxmoxIPSet). kurnik no longer writes them; DeleteTenantFirewall still
// removes a tenant's old ones.

// The VM ipsets kurnik keeps on every tenant VM, after the installation
// prefix.
const (
	VMIPSetOwn     = "own"
	VMIPSetTenants = "tenants"
	VMIPSetHosts   = "proxmox"
)

// maxGroupName is Proxmox's limit for security group names.
const maxGroupName = 18

const (
	pathFwIPSet  = "/cluster/firewall/ipset/"
	policyAccept = "ACCEPT"
	policyDrop   = "DROP"
	paramEnable  = "enable"
	paramName    = "name"
	ruleGroup    = "group"
	paramCIDR    = "cidr"
	paramForce   = "force"
	resourceNode = "node"
)
const pathFwGroups = "/cluster/firewall/groups/"

// TenantsIPSet holds the subnets of all tenants of an installation. The
// underscore keeps it apart from every tenant's own ipset: tenant names
// are DNS labels.
func TenantsIPSet(prefix string) string { return prefix + "_tenants" }

// ProxmoxIPSet holds every address of the Proxmox hosts: their node
// addresses, the addresses of their interfaces and the gateways of every
// SDN subnet, which the hosts hold.
func ProxmoxIPSet(prefix string) string { return prefix + "_proxmox" }

// linkLocal6 is every IPv6 link-local address: hosts hold one on every
// interface, which Proxmox does not list.
const linkLocal6 = "fe80::/10"

// proxmoxComment marks the entries kurnik keeps in ProxmoxIPSet.
const proxmoxComment = "Proxmox host"

// IPSet holds the tenant's own subnet.
func (p TenantPlan) IPSet() string { return p.Prefix + p.Tenant }

// FirewallGroup is the tenant's security group: the prefix and a hash of
// the tenant, to fit Proxmox's 18 characters.
func (p TenantPlan) FirewallGroup() string {
	sum := sha256.Sum256([]byte(p.Prefix + p.Tenant))
	s := new(big.Int).SetBytes(sum[:]).Text(36)
	n := max(maxGroupName-len(p.Prefix), 1)
	return p.Prefix + s[:n]
}

func (p TenantPlan) tenantComment() string { return "tenant " + p.Tenant }

type fwRule struct {
	Pos    int    `json:"pos"`
	Type   string `json:"type"`
	Action string `json:"action"`
	Source string `json:"source"`
	Dest   string `json:"dest"`
	Proto  string `json:"proto"`
	Dport  string `json:"dport"`
	Enable int    `json:"enable"`
}

type ipsetEntry struct {
	CIDR    string `json:"cidr"`
	Comment string `json:"comment"`
}

// HostRule is traffic that tenant VMs may send to the Proxmox hosts, an
// exception to closing them (decision 0029).
type HostRule struct {
	Proto string // tcp, udp or icmp
	Dport string // a Proxmox port list, or "" for every port
}

// hostCIDR is cidr in one form: without a /32 or /128, as Proxmox lists
// single addresses, and with IPv6 in its canonical text.
func hostCIDR(cidr string) string {
	if pr, err := netip.ParsePrefix(cidr); err == nil {
		if pr.IsSingleIP() {
			return pr.Addr().String()
		}
		return pr.Masked().String()
	}
	if a, err := netip.ParseAddr(cidr); err == nil {
		return a.String()
	}
	return cidr
}

// ensureRules makes the rules at path exactly want, in order. New rules go
// to the top, so they are written last first.
func (c *Client) ensureRules(ctx context.Context, path string, want []fwRule) error {
	var have []fwRule
	if err := c.Get(ctx, path, nil, &have); err != nil {
		return err
	}
	if sameRules(have, want) {
		return nil
	}
	// The right rules go on top first, so the chain is never left without
	// them; then the old ones, now below them, go.
	for _, r := range slices.Backward(want) {
		params := url.Values{paramType: {r.Type}, "action": {r.Action}, paramEnable: {strconv.Itoa(r.Enable)}, "pos": {"0"}}
		for k, v := range map[string]string{"source": r.Source, "dest": r.Dest, "proto": r.Proto, "dport": r.Dport} {
			if v != "" {
				params.Set(k, v)
			}
		}
		if err := c.Post(ctx, path, params, nil); err != nil {
			return err
		}
	}
	for _, r := range slices.Backward(have) {
		if err := c.Delete(ctx, path+"/"+strconv.Itoa(r.Pos+len(want)), nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func sameRules(have, want []fwRule) bool {
	if len(have) != len(want) {
		return false
	}
	for i := range want {
		h, w := have[i], want[i]
		if h.Pos != i || h.Type != w.Type || h.Action != w.Action || h.Source != w.Source || h.Dest != w.Dest ||
			h.Proto != w.Proto || h.Dport != w.Dport || h.Enable != w.Enable {
			return false
		}
	}
	return true
}

// LegacyFirewallLeft names datacenter firewall objects of a tenant made
// before decision 0030, point 4, that the platform token may not remove
// (they need Sys.Modify on /). The tenant's VMs no longer use them.
type LegacyFirewallLeft struct{ Objects []string }

func (e *LegacyFirewallLeft) Error() string {
	return "datacenter firewall objects of the tenant are left, unused, because the platform token may not " +
		"remove them; remove them by hand (Datacenter, Firewall): " + strings.Join(e.Objects, ", ")
}

// DeleteTenantFirewall removes the datacenter security group and ipset a
// tenant made before decision 0030, point 4 has, and its entry in the
// installation's ipset, which goes when it is empty. It deletes only what
// exists, so a tenant that never had them needs no right on the datacenter
// firewall; where the token may not delete, it returns *LegacyFirewallLeft.
// Call it once the tenant has no VMs.
func (c *Client) DeleteTenantFirewall(ctx context.Context, p TenantPlan) error {
	var groups []struct{ Group string }
	if err := c.Get(ctx, "/cluster/firewall/groups", nil, &groups); err != nil {
		return err
	}
	var sets []struct{ Name string }
	if err := c.Get(ctx, "/cluster/firewall/ipset", nil, &sets); err != nil {
		return err
	}
	hasSet := func(n string) bool {
		return slices.ContainsFunc(sets, func(s struct{ Name string }) bool { return s.Name == n })
	}
	var left []string
	del := func(what, path string, params url.Values) error {
		err := c.Delete(ctx, path, params, nil)
		switch {
		case err == nil || IsNotFound(err):
			return nil
		case IsForbidden(err):
			left = append(left, what)
			return nil
		}
		return err
	}
	group := pathFwGroups + p.FirewallGroup()
	if slices.ContainsFunc(groups, func(g struct{ Group string }) bool { return g.Group == p.FirewallGroup() }) {
		var rules []fwRule
		if err := c.Get(ctx, group, nil, &rules); err != nil && !IsNotFound(err) {
			return err
		}
		for _, r := range slices.Backward(rules) {
			if err := del("security group "+p.FirewallGroup(), group+"/"+strconv.Itoa(r.Pos), nil); err != nil {
				return err
			}
			if len(left) > 0 {
				break
			}
		}
		if len(left) == 0 {
			if err := del("security group "+p.FirewallGroup(), group, nil); err != nil {
				return err
			}
		}
	}
	if hasSet(p.IPSet()) {
		if err := del("ipset "+p.IPSet(), pathFwIPSet+p.IPSet(), url.Values{paramForce: {"1"}}); err != nil {
			return err
		}
	}
	all := TenantsIPSet(p.Prefix)
	if !hasSet(all) {
		return leftErr(left)
	}
	var entries []ipsetEntry
	if err := c.Get(ctx, pathFwIPSet+all, nil, &entries); err != nil && !IsNotFound(err) {
		return err
	}
	others := 0
	for _, e := range entries {
		if e.Comment != p.tenantComment() {
			others++
			continue
		}
		if err := del("entry "+e.CIDR+" of ipset "+all, pathFwIPSet+all+"/"+url.PathEscape(e.CIDR), nil); err != nil {
			return err
		}
	}
	if others > 0 || len(left) > 0 {
		return leftErr(left)
	}
	// The last tenant's group, the only one that used it, is gone. It goes
	// before the tenants' set, so a retry after a failure here finds the
	// tenants' set and comes back to it.
	if hasSet(ProxmoxIPSet(p.Prefix)) {
		if err := del("ipset "+ProxmoxIPSet(p.Prefix), pathFwIPSet+ProxmoxIPSet(p.Prefix),
			url.Values{paramForce: {"1"}}); err != nil {
			return err
		}
	}
	if len(left) == 0 {
		if err := del("ipset "+all, pathFwIPSet+all, nil); err != nil {
			return err
		}
	}
	return leftErr(left)
}

func leftErr(left []string) error {
	if len(left) == 0 {
		return nil
	}
	return &LegacyFirewallLeft{Objects: slices.Compact(left)}
}

// VMFirewall is what EnsureVMFirewall writes on one VM.
type VMFirewall struct {
	Prefix string // the installation's, kurnik-<ID>-
	Node   string
	VMID   int
	// Own are the tenant's subnets, Tenants every tenant subnet of the
	// installation (the tenant's own included), Hosts every address of the
	// Proxmox hosts, and HostAccess the traffic the VM may still send to
	// them (decision 0029).
	Own, Tenants, Hosts []string
	HostAccess          []HostRule
	// Sources the VM may send from; empty leaves the IP filter off.
	Sources []string
	// NICs are the VM's network devices, written by the platform with the
	// firewall flag on. The CAPMOX token lacks VM.Config.Network, which is
	// also the privilege of a VM's firewall, so it cannot write them
	// (contract "Proxmox privileges per component", section 3.1). Empty
	// leaves the devices as they are and only sets the flag on net0.
	NICs []NIC
}

// NIC is one network device of a tenant VM, as the ProxmoxMachine asks for
// it. The platform writes it in the form CAPMOX compares, so CAPMOX finds
// it in place and writes no device itself.
type NIC struct {
	Name   string // net0, net1, ...
	Model  string // virtio when empty
	Bridge string
	MTU    *int
	VLAN   *int
	Queues *int
}

var reNIC = regexp.MustCompile(`^net[0-9]+$`)

// value returns the device as Proxmox stores it, with the firewall flag on,
// keeping the MAC address of cur when cur has the same model.
func (n NIC) value(cur string) string {
	model := n.model()
	first := model
	if m, mac, ok := strings.Cut(strings.Split(cur, ",")[0], "="); ok && m == model {
		first = model + "=" + mac
	}
	parts := []string{first, "bridge=" + n.Bridge}
	if n.MTU != nil {
		parts = append(parts, "mtu="+strconv.Itoa(*n.MTU))
	}
	if n.VLAN != nil {
		parts = append(parts, "tag="+strconv.Itoa(*n.VLAN))
	}
	if n.Queues != nil {
		parts = append(parts, "queues="+strconv.Itoa(*n.Queues))
	}
	return strings.Join(append(parts, "firewall=1"), ",")
}

func (n NIC) model() string {
	if n.Model == "" {
		return "virtio"
	}
	return n.Model
}

// matches reports whether cur is the device n asks for, with the firewall
// flag on, by the fields CAPMOX compares.
func (n NIC) matches(cur string) bool {
	if cur == "" {
		return false
	}
	opts := map[string]string{}
	fields := strings.Split(cur, ",")
	model, _, _ := strings.Cut(fields[0], "=")
	for _, f := range fields[1:] {
		k, v, _ := strings.Cut(f, "=")
		opts[k] = v
	}
	same := func(key string, want *int) bool {
		if want == nil {
			return opts[key] == ""
		}
		return opts[key] == strconv.Itoa(*want)
	}
	return model == n.model() && opts["bridge"] == n.Bridge && opts["firewall"] == "1" &&
		same("mtu", n.MTU) && same("tag", n.VLAN) && same("queues", n.Queues)
}

// EnsureVMFirewall writes a tenant VM's own firewall: the ipsets
// <prefix>own, <prefix>tenants and <prefix>proxmox, the rules that name them, the IP
// filter (ipset ipfilter-net0 holding v.Sources), its network devices
// (v.NICs) with the firewall flag on, then the VM firewall on, with inbound
// traffic accepted unless a rule drops it. While the rules or devices are
// being corrected, inbound traffic is dropped. It reports what it changed;
// nicFlag is true when, without v.NICs, net0 lacked the firewall flag, which
// the class asks CAPMOX to set (patch 0002).
func (c *Client) EnsureVMFirewall(ctx context.Context, v VMFirewall) (changed []string, nicFlag bool, err error) {
	if err := v.check(); err != nil {
		return nil, false, err
	}
	vm := "/nodes/" + url.PathEscape(v.Node) + "/qemu/" + strconv.Itoa(v.VMID)
	base := vm + "/firewall"
	var opts struct {
		Enable   int    `json:"enable"`
		PolicyIn string `json:"policy_in"`
		IPFilter int    `json:"ipfilter"`
	}
	if err := c.Get(ctx, base+"/options", nil, &opts); err != nil {
		return nil, false, err
	}
	closed := false
	closeFirst := func() error {
		if closed || opts.PolicyIn == policyDrop && opts.Enable == 1 {
			return nil
		}
		closed = true
		return c.Put(ctx, base+"/options", url.Values{paramEnable: {"1"}, "policy_in": {policyDrop}}, nil)
	}
	// The ipsets first: a rule naming a missing ipset is skipped.
	changed, err = c.ensureVMIPSets(ctx, base, v)
	if err != nil {
		return changed, false, err
	}
	var have []fwRule
	if err := c.Get(ctx, base+"/rules", nil, &have); err != nil {
		return changed, false, err
	}
	if want := vmRules(v.Prefix, v.HostAccess); !sameRules(have, want) {
		if err := closeFirst(); err != nil {
			return changed, false, err
		}
		if err := c.ensureRules(ctx, base+"/rules", want); err != nil {
			return changed, false, fmt.Errorf("rules: %w", err)
		}
		changed = append(changed, "rules")
	}
	wantIPFilter := 0
	if len(v.Sources) == 0 {
		// Proxmox filters on ipfilter-net0 whenever it exists, whatever the
		// option says.
		err := c.Delete(ctx, base+"/ipset/ipfilter-net0", url.Values{paramForce: {"1"}}, nil)
		switch {
		case err == nil:
			changed = append(changed, "ipfilter-net0")
		case !IsNotFound(err):
			return changed, false, fmt.Errorf("ipset ipfilter-net0: %w", err)
		}
	} else {
		wantIPFilter = 1
		ipf, err := c.ensureVMIPSet(ctx, base, "ipfilter-net0", v.Sources)
		if err != nil {
			return changed, false, fmt.Errorf("ipset ipfilter-net0: %w", err)
		}
		if ipf {
			changed = append(changed, "ipfilter-net0")
		}
	}
	var cfg map[string]any
	if err := c.Get(ctx, vm+"/config", nil, &cfg); err != nil {
		return changed, false, err
	}
	net0, _ := cfg["net0"].(string)
	nics, err := c.ensureNICs(ctx, vm, cfg, v.NICs, closeFirst)
	changed = append(changed, nics...)
	if err != nil {
		return changed, false, err
	}
	if len(v.NICs) == 0 && net0 != "" && !slices.Contains(strings.Split(net0, ","), "firewall=1") {
		nicFlag = true
		net0 := strings.TrimSuffix(strings.ReplaceAll(net0, ",firewall=0", "")+",firewall=1", ",")
		if err := c.Put(ctx, vm+"/config", url.Values{"net0": {net0}}, nil); err != nil {
			return changed, true, fmt.Errorf("firewall flag on net0: %w", err)
		}
		changed = append(changed, "net0")
	}
	if opts.Enable == 1 && opts.PolicyIn == policyAccept && opts.IPFilter == wantIPFilter && !closed {
		return changed, nicFlag, nil
	}
	if err := c.Put(ctx, base+"/options", url.Values{paramEnable: {"1"}, "policy_in": {policyAccept},
		"ipfilter": {strconv.Itoa(wantIPFilter)}}, nil); err != nil {
		return changed, nicFlag, fmt.Errorf("options: %w", err)
	}
	return append(changed, "options"), nicFlag, nil
}

// ensureNICs writes each device of nics that cfg does not hold as asked,
// closing the VM first, and checks that the change applied.
func (c *Client) ensureNICs(ctx context.Context, vm string, cfg map[string]any, nics []NIC,
	closeFirst func() error) (changed []string, err error) {
	for _, n := range nics {
		if !reNIC.MatchString(n.Name) || n.Bridge == "" {
			return changed, fmt.Errorf("network device %q on bridge %q is not valid", n.Name, n.Bridge)
		}
		cur, _ := cfg[n.Name].(string)
		if n.matches(cur) {
			continue
		}
		if err := closeFirst(); err != nil {
			return changed, err
		}
		if err := c.Put(ctx, vm+"/config", url.Values{n.Name: {n.value(cur)}}, nil); err != nil {
			return changed, fmt.Errorf("network device %s: %w", n.Name, err)
		}
		changed = append(changed, n.Name)
	}
	if len(changed) > 0 {
		// On a running VM a device that cannot be hot-plugged stays
		// pending: the VM stays closed until it applies.
		var now map[string]any
		if err := c.Get(ctx, vm+"/config", nil, &now); err != nil {
			return changed, err
		}
		for _, n := range nics {
			if cur, _ := now[n.Name].(string); !n.matches(cur) {
				return changed, fmt.Errorf("network device %s is pending until the VM restarts; "+
					"the VM stays closed to inbound traffic until then", n.Name)
			}
		}
	}
	return changed, nil
}

// check refuses a VMFirewall that would leave the VM open.
func (v VMFirewall) check() error {
	if v.Prefix == "" {
		return fmt.Errorf("VM %d: no installation prefix", v.VMID)
	}
	if len(v.Own) == 0 || len(v.Tenants) == 0 {
		return fmt.Errorf("VM %d: the tenant's subnets are not known", v.VMID)
	}
	if !slices.ContainsFunc(v.Hosts, func(a string) bool { return a != linkLocal6 }) {
		return fmt.Errorf("VM %d: no address of the Proxmox hosts is known; the VM would reach the Proxmox API", v.VMID)
	}
	return nil
}

// ensureVMIPSets writes the VM ipsets the rules name.
func (c *Client) ensureVMIPSets(ctx context.Context, base string, v VMFirewall) (changed []string, err error) {
	for _, set := range []struct {
		name  string
		cidrs []string
	}{{v.Prefix + VMIPSetOwn, v.Own}, {v.Prefix + VMIPSetTenants, v.Tenants}, {v.Prefix + VMIPSetHosts, v.Hosts}} {
		ch, err := c.ensureVMIPSet(ctx, base, set.name, set.cidrs)
		if err != nil {
			return changed, fmt.Errorf("ipset %s: %w", set.name, err)
		}
		if ch {
			changed = append(changed, set.name)
		}
	}
	return changed, nil
}

// vmRules are the rules of a tenant VM, in order.
func vmRules(prefix string, access []HostRule) []fwRule {
	hosts := "+guest/" + prefix + VMIPSetHosts
	want := []fwRule{
		{Type: "in", Action: policyAccept, Source: "+guest/" + prefix + VMIPSetOwn, Enable: 1},
		{Type: "in", Action: policyDrop, Source: "+guest/" + prefix + VMIPSetTenants, Enable: 1},
	}
	for _, h := range access {
		want = append(want, fwRule{Type: "out", Action: policyAccept, Dest: hosts, Proto: h.Proto, Dport: h.Dport, Enable: 1})
	}
	return append(want, fwRule{Type: "out", Action: policyDrop, Dest: hosts, Enable: 1})
}

// ensureVMIPSet makes the VM's ipset name hold exactly cidrs, creating it
// when missing. New entries go in before old ones go, so no address is let
// through while the set is corrected.
func (c *Client) ensureVMIPSet(ctx context.Context, base, name string, cidrs []string) (bool, error) {
	path := base + "/ipset/" + name
	var entries []ipsetEntry
	changed := false
	if err := c.Get(ctx, path, nil, &entries); err != nil {
		if !IsNotFound(err) {
			return false, err
		}
		if err := c.Post(ctx, base+"/ipset", url.Values{paramName: {name}, paramComment: {"kurnik"}}, nil); err != nil {
			return false, err
		}
		changed = true
	}
	// Proxmox lists a single address without its /32 or /128.
	want := map[string]string{}
	for _, cidr := range cidrs {
		want[hostCIDR(cidr)] = cidr
	}
	have := map[string]string{}
	for _, e := range entries {
		have[hostCIDR(e.CIDR)] = e.CIDR
	}
	for _, cidr := range cidrs {
		if _, ok := have[hostCIDR(cidr)]; !ok {
			if err := c.Post(ctx, path, url.Values{paramCIDR: {cidr}}, nil); err != nil {
				return changed, err
			}
			have[hostCIDR(cidr)] = cidr
			changed = true
		}
	}
	for k, cidr := range have {
		if _, ok := want[k]; !ok {
			if err := c.Delete(ctx, path+"/"+url.PathEscape(cidr), nil, nil); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	return changed, nil
}

// HostAddresses returns every address the Proxmox hosts hold, as /32 or
// /128: each node's cluster address and interface addresses, and the
// gateway of every SDN subnet, which the nodes route for. A tenant VM can
// reach a host on any of them. An offline node's interfaces cannot be read;
// its cluster address is still listed.
func (c *Client) HostAddresses(ctx context.Context) ([]string, error) {
	var out []string
	add := func(a string) {
		a, _, _ = strings.Cut(a, "/")
		ip := net.ParseIP(a)
		if ip == nil || ip.IsLoopback() {
			return
		}
		cidr := ip.String() + "/128"
		if v4 := ip.To4(); v4 != nil {
			cidr = v4.String() + "/32"
		}
		if !slices.Contains(out, cidr) {
			out = append(out, cidr)
		}
	}
	var status []struct {
		Type, Name, IP string
		Online         int
	}
	if err := c.Get(ctx, "/cluster/status", nil, &status); err != nil {
		return nil, err
	}
	var nodes []string
	for _, s := range status {
		if s.Type == resourceNode {
			add(s.IP)
			if s.Online == 1 {
				nodes = append(nodes, s.Name)
			}
		}
	}
	for _, n := range nodes {
		var ifaces []struct{ Address, Address6 string }
		if err := c.Get(ctx, "/nodes/"+url.PathEscape(n)+"/network", nil, &ifaces); err != nil {
			return nil, fmt.Errorf("interfaces of node %s: %w", n, err)
		}
		for _, i := range ifaces {
			add(i.Address)
			add(i.Address6)
		}
	}
	var vnets []struct{ Vnet string }
	if err := c.Get(ctx, "/cluster/sdn/vnets", nil, &vnets); err != nil {
		return nil, err
	}
	for _, v := range vnets {
		var subnets []struct{ Gateway string }
		if err := c.Get(ctx, "/cluster/sdn/vnets/"+url.PathEscape(v.Vnet)+"/subnets", nil, &subnets); err != nil {
			return nil, fmt.Errorf("subnets of vnet %s: %w", v.Vnet, err)
		}
		for _, s := range subnets {
			add(s.Gateway)
		}
	}
	out = append(out, linkLocal6)
	slices.Sort(out)
	return out, nil
}
