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
	"net/url"
	"slices"
	"strconv"
)

// Tenant isolation with the Proxmox VE firewall (decision 0023). Every
// tenant VM has its VM firewall on, with one rule: the tenant's security
// group. The group accepts traffic from the tenant's own subnet and drops
// traffic from every other tenant subnet of the installation; anything else
// (the management cluster, users of load balancers) passes.
//
//	ipset <prefix>tenants   every tenant's subnet, comment "tenant <name>"
//	ipset <prefix><tenant>  the tenant's own subnet
//	group <prefix><hash>    IN ACCEPT +<prefix><tenant>, IN DROP +<prefix>tenants
//
// Proxmox enforces VM firewalls only while the datacenter firewall is on.

// maxGroupName is Proxmox's limit for security group names.
const maxGroupName = 18

const (
	pathFwIPSet  = "/cluster/firewall/ipset/"
	policyAccept = "ACCEPT"
	ruleGroup    = "group"
)
const pathFwGroups = "/cluster/firewall/groups/"

// TenantsIPSet holds the subnets of all tenants of an installation.
func TenantsIPSet(prefix string) string { return prefix + "tenants" }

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
	group := p.FirewallGroup()
	if err := c.ensure(ctx, pathFwGroups+group, "/cluster/firewall/groups",
		url.Values{ruleGroup: {group}, paramComment: {inst + " " + p.tenantComment()}}); err != nil {
		return err
	}
	want := []fwRule{
		{Type: "in", Action: policyAccept, Source: "+" + p.IPSet(), Enable: 1},
		{Type: "in", Action: "DROP", Source: "+" + all, Enable: 1},
	}
	return c.ensureRules(ctx, pathFwGroups+group, want)
}

// ensureIPSet makes sure the ipset exists and holds cidr under comment, and
// no other entry with that comment.
func (c *Client) ensureIPSet(ctx context.Context, name, setComment, cidr, comment string) error {
	if err := c.ensure(ctx, pathFwIPSet+name, "/cluster/firewall/ipset",
		url.Values{"name": {name}, paramComment: {setComment}}); err != nil {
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
	return c.Post(ctx, pathFwIPSet+name, url.Values{"cidr": {cidr}, paramComment: {comment}}, nil)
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
	for _, r := range slices.Backward(have) {
		if err := c.Delete(ctx, path+"/"+strconv.Itoa(r.Pos), nil, nil); err != nil {
			return err
		}
	}
	for _, r := range slices.Backward(want) {
		params := url.Values{paramType: {r.Type}, "action": {r.Action}, "enable": {strconv.Itoa(r.Enable)}, "pos": {"0"}}
		if r.Source != "" {
			params.Set("source", r.Source)
		}
		if err := c.Post(ctx, path, params, nil); err != nil {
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
		if h.Pos != i || h.Type != w.Type || h.Action != w.Action || h.Source != w.Source || h.Enable != w.Enable {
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
	err := c.Delete(ctx, pathFwIPSet+p.IPSet(), url.Values{"force": {"1"}}, nil)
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
	if left == 0 {
		return c.deleteIfExists(ctx, all)
	}
	return nil
}

// EnsureVMFirewall puts a tenant VM behind its tenant's security group: the
// group as the VM's only rule first, then the VM firewall on, with inbound
// traffic accepted unless the group drops it. It reports whether it changed
// anything.
func (c *Client) EnsureVMFirewall(ctx context.Context, node string, vmid int, group string) (bool, error) {
	base := "/nodes/" + url.PathEscape(node) + "/qemu/" + strconv.Itoa(vmid) + "/firewall"
	want := []fwRule{{Type: ruleGroup, Action: group, Enable: 1}}
	var have []fwRule
	if err := c.Get(ctx, base+"/rules", nil, &have); err != nil {
		return false, err
	}
	changed := !sameRules(have, want)
	if changed {
		if err := c.ensureRules(ctx, base+"/rules", want); err != nil {
			return false, fmt.Errorf("VM %d firewall rules: %w", vmid, err)
		}
	}
	var opts struct {
		Enable   int    `json:"enable"`
		PolicyIn string `json:"policy_in"`
	}
	if err := c.Get(ctx, base+"/options", nil, &opts); err != nil {
		return changed, err
	}
	if opts.Enable == 1 && opts.PolicyIn == policyAccept {
		return changed, nil
	}
	if err := c.Put(ctx, base+"/options", url.Values{"enable": {"1"}, "policy_in": {policyAccept}}, nil); err != nil {
		return changed, fmt.Errorf("VM %d firewall options: %w", vmid, err)
	}
	return true, nil
}
