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
	"slices"
	"strconv"
	"strings"
)

// Tenant isolation with the Proxmox VE firewall (decision 0023). Every
// tenant VM has its VM firewall on, with one rule: the tenant's security
// group. The group accepts traffic from the tenant's own subnet and drops
// traffic from every other tenant subnet of the installation; anything else
// (the management cluster, users of load balancers) passes.
//
//	ipset <prefix>_tenants  every tenant's subnet, comment "tenant <name>"
//	ipset <prefix><tenant>  the tenant's own subnet
//	ipset <prefix>_proxmox  every address of the Proxmox hosts
//	group <prefix><hash>    IN ACCEPT +<prefix><tenant>, IN DROP +<prefix>_tenants,
//	                        OUT DROP tcp to +<prefix>_proxmox on the management ports
//
// The IP filter (ipset ipfilter-net0) is on only when the caller names the
// source addresses a VM may use: pod traffic between nodes carries pod
// addresses in native routing mode, so the tenant subnet alone is not
// enough (see the tenant isolation docs).
//
// Proxmox enforces VM firewalls only while the datacenter firewall is on.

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

// ManagementPorts are the Proxmox hosts' ports a tenant VM may not reach:
// SSH, the API and web UI, and the SPICE proxy (decision 0029). The ports
// of the API endpoints are added to them.
var ManagementPorts = []int{22, 3128, 8006}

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

// EnsureTenantFirewall creates or corrects the tenant's ipsets and security
// group.
func (c *Client) EnsureTenantFirewall(ctx context.Context, p TenantPlan) error {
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
		{Type: "out", Action: policyDrop, Dest: "+" + ProxmoxIPSet(p.Prefix), Proto: "tcp", Dport: p.managementPorts(), Enable: 1},
	}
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

// managementPorts are ManagementPorts and the plan's endpoint ports, as a
// Proxmox port list.
func (p TenantPlan) managementPorts() string {
	ports := slices.Clone(ManagementPorts)
	for _, n := range p.EndpointPorts {
		if !slices.Contains(ports, n) {
			ports = append(ports, n)
		}
	}
	slices.Sort(ports)
	out := make([]string, len(ports))
	for i, n := range ports {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ",")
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

// DeleteTenantFirewall removes the tenant's security group and ipset and
// its entry in the installation's ipset, which goes when it is empty. Call
// it once the tenant has no VMs.
func (c *Client) DeleteTenantFirewall(ctx context.Context, p TenantPlan) error {
	group := pathFwGroups + p.FirewallGroup()
	var rules []fwRule
	if err := c.Get(ctx, group, nil, &rules); err != nil && !IsNotFound(err) {
		return err
	}
	for _, r := range slices.Backward(rules) {
		if err := c.Delete(ctx, group+"/"+strconv.Itoa(r.Pos), nil, nil); err != nil {
			return err
		}
	}
	if err := c.deleteIfExists(ctx, group); err != nil {
		return err
	}
	err := c.Delete(ctx, pathFwIPSet+p.IPSet(), url.Values{paramForce: {"1"}}, nil)
	if err != nil && !IsNotFound(err) {
		return err
	}
	all := pathFwIPSet + TenantsIPSet(p.Prefix)
	var entries []ipsetEntry
	if err := c.Get(ctx, all, nil, &entries); err != nil {
		if IsNotFound(err) {
			return nil
		}
		return err
	}
	left := 0
	for _, e := range entries {
		if e.Comment != p.tenantComment() {
			left++
			continue
		}
		if err := c.deleteIfExists(ctx, all+"/"+url.PathEscape(e.CIDR)); err != nil {
			return err
		}
	}
	if left > 0 {
		return nil
	}
	// The last tenant's group, the only one that used it, is gone. It goes
	// before the tenants' set, so a retry after a failure here finds the
	// tenants' set and comes back to it.
	err = c.Delete(ctx, pathFwIPSet+ProxmoxIPSet(p.Prefix), url.Values{paramForce: {"1"}}, nil)
	if err != nil && !IsNotFound(err) {
		return err
	}
	return c.deleteIfExists(ctx, all)
}

// VMFirewall is what EnsureVMFirewall writes on one VM.
type VMFirewall struct {
	Node  string
	VMID  int
	Group string // the tenant's security group
	// Sources the VM may send from; empty leaves the IP filter off.
	Sources []string
}

// EnsureVMFirewall puts a tenant VM behind its tenant's security group, with
// the IP filter on: the group as the VM's only rule, ipset ipfilter-net0
// holding the tenant subnet, the firewall flag on net0, then the VM
// firewall on, with inbound traffic accepted unless the group drops it.
// While anything is being corrected, inbound traffic is dropped. It reports
// what it changed; nicFlag is true when net0 lacked the firewall flag,
// which the class asks CAPMOX to set (patch 0002).
func (c *Client) EnsureVMFirewall(ctx context.Context, v VMFirewall) (changed []string, nicFlag bool, err error) {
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
	var have []fwRule
	if err := c.Get(ctx, base+"/rules", nil, &have); err != nil {
		return nil, false, err
	}
	want := []fwRule{{Type: ruleGroup, Action: v.Group, Enable: 1}}
	if !sameRules(have, want) {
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
		ipf, err := c.ensureVMIPFilter(ctx, base, v.Sources)
		if err != nil {
			return changed, false, fmt.Errorf("ipset ipfilter-net0: %w", err)
		}
		if ipf {
			changed = append(changed, "ipfilter-net0")
		}
	}
	var cfg struct {
		Net0 string `json:"net0"`
	}
	if err := c.Get(ctx, vm+"/config", nil, &cfg); err != nil {
		return changed, false, err
	}
	if cfg.Net0 != "" && !slices.Contains(strings.Split(cfg.Net0, ","), "firewall=1") {
		nicFlag = true
		net0 := strings.TrimSuffix(strings.ReplaceAll(cfg.Net0, ",firewall=0", "")+",firewall=1", ",")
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

// ensureVMIPFilter makes the VM's ipset ipfilter-net0 hold exactly sources.
func (c *Client) ensureVMIPFilter(ctx context.Context, base string, sources []string) (bool, error) {
	path := base + "/ipset/ipfilter-net0"
	var entries []ipsetEntry
	if err := c.Get(ctx, path, nil, &entries); err != nil {
		if !IsNotFound(err) {
			return false, err
		}
		if err := c.Post(ctx, base+"/ipset", url.Values{paramName: {"ipfilter-net0"}}, nil); err != nil {
			return false, err
		}
	}
	changed := false
	for _, src := range sources {
		if !slices.ContainsFunc(entries, func(e ipsetEntry) bool { return e.CIDR == src }) {
			if err := c.Post(ctx, path, url.Values{paramCIDR: {src}}, nil); err != nil {
				return false, err
			}
			changed = true
		}
	}
	for _, e := range entries {
		if !slices.Contains(sources, e.CIDR) {
			if err := c.Delete(ctx, path+"/"+url.PathEscape(e.CIDR), nil, nil); err != nil {
				return false, err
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
