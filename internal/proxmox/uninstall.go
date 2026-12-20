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
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// InstallationObjects is what an installation keeps on Proxmox apart from
// its tenants: the platform user and its tokens, the component and storage
// groups, the roles, the bootstrap storages, the parent pool and the pools
// under it, and firewall groups and IP sets. Every name starts with the
// installation prefix kurnik-<ID>-, or is the parent pool kurnik-<ID>.
type InstallationObjects struct {
	Users, Groups, Roles, Storages, Pools, FirewallGroups, IPSets []string
}

// Empty tells whether there is nothing to delete.
func (o InstallationObjects) Empty() bool {
	return len(o.Users)+len(o.Groups)+len(o.Roles)+len(o.Storages)+len(o.Pools)+
		len(o.FirewallGroups)+len(o.IPSets) == 0
}

// List names every object, one per line, for kurnik uninstall to show.
func (o InstallationObjects) List() []string {
	var out []string
	add := func(kind string, names []string) {
		for _, n := range names {
			out = append(out, kind+" "+n)
		}
	}
	add("user", o.Users)
	add("group", o.Groups)
	add("role", o.Roles)
	add("storage", o.Storages)
	add("pool", o.Pools)
	add("firewall group", o.FirewallGroups)
	add("firewall IP set", o.IPSets)
	return out
}

// ListInstallation finds the installation's own objects on Proxmox.
// It needs a token that can read users, groups, roles, storages, pools and
// the datacenter firewall: kurnik uninstall --all runs it with the
// administrator's token, as kurnik init does.
func (c *Client) ListInstallation(ctx context.Context, prefix string) (InstallationObjects, error) {
	var o InstallationObjects
	if !strings.HasPrefix(prefix, "kurnik-") || !strings.HasSuffix(prefix, "-") || len(prefix) < len("kurnik-x-") {
		return o, fmt.Errorf("%q is not an installation prefix kurnik-<ID>-", prefix)
	}
	own := func(n string) bool { return strings.HasPrefix(n, prefix) }
	list := func(path, field string, keep func(string) bool) ([]string, error) {
		var all []map[string]any
		if err := c.Get(ctx, path, nil, &all); err != nil {
			return nil, fmt.Errorf("listing %s: %w", path, err)
		}
		var out []string
		for _, x := range all {
			if n, _ := x[field].(string); keep(n) {
				out = append(out, n)
			}
		}
		slices.Sort(out)
		return out, nil
	}
	var err error
	if o.Users, err = list("/access/users", "userid", own); err != nil {
		return o, err
	}
	if o.Groups, err = list("/access/groups", "groupid", own); err != nil {
		return o, err
	}
	if o.Roles, err = list("/access/roles", "roleid", own); err != nil {
		return o, err
	}
	if o.Storages, err = list("/storage", "storage", own); err != nil {
		return o, err
	}
	parent := ParentPool(prefix)
	if o.Pools, err = list("/pools", paramPoolID, func(n string) bool {
		return n == parent || strings.HasPrefix(n, parent+"/") || own(n)
	}); err != nil {
		return o, err
	}
	if o.FirewallGroups, err = list("/cluster/firewall/groups", "group", own); err != nil {
		return o, err
	}
	if o.IPSets, err = list("/cluster/firewall/ipset", paramName, own); err != nil {
		return o, err
	}
	return o, nil
}

// DeleteInstallation deletes what ListInstallation found. It first checks
// that no pool has a member and that no storage holds a volume, and deletes
// nothing if one does: those belong to tenants or clusters that still
// exist, or to someone who put them there, and are not kurnik's to lose.
// Users go first (with their tokens), then groups, storages, firewall
// objects, pools (deepest first) and the roles last, so that no grant is
// left pointing at a role that is gone.
func (c *Client) DeleteInstallation(ctx context.Context, o InstallationObjects) error {
	if err := c.CheckInstallation(ctx, o); err != nil {
		return err
	}
	return c.deleteInstallation(ctx, o)
}

// CheckInstallation refuses, with what to do, when DeleteInstallation would
// lose something: a pool member, a volume on a storage, or a storage whose
// content cannot be read. It deletes nothing.
func (c *Client) CheckInstallation(ctx context.Context, o InstallationObjects) error {
	if c.Guard != nil {
		for _, u := range o.Users {
			if err := c.Guard.Check(http.MethodDelete, "/access/users/"+url.PathEscape(u), nil); err != nil {
				return fmt.Errorf("deleted nothing on Proxmox: user %s is not one kurnik makes (%w); "+
					"delete it yourself if it is no one's, then run kurnik uninstall --all again", u, err)
			}
		}
	}
	busy, err := c.installationInUse(ctx, o)
	if err != nil {
		return fmt.Errorf("deleted nothing on Proxmox: %w", err)
	}
	if len(busy) > 0 {
		return fmt.Errorf("deleted nothing on Proxmox: %s. No tenant of this installation holds these any more. "+
			"A template pool inside %s keeps its templates: move them to a pool of their own. "+
			"Otherwise find out whose they are before you delete them, then run kurnik uninstall --all again",
			strings.Join(busy, "; "), installationParent(o))
	}
	return nil
}

// installationInUse names the members of the installation's pools and the
// volumes on its storages.
func (c *Client) installationInUse(ctx context.Context, o InstallationObjects) ([]string, error) {
	var busy []string
	for _, p := range o.Pools {
		members, err := c.pool(ctx, p)
		if IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading pool %s: %w", p, err)
		}
		if len(members) > 0 {
			busy = append(busy, fmt.Sprintf("pool %s has %d members", p, len(members)))
		}
	}
	if len(o.Storages) > 0 {
		res, err := c.Resources(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range o.Storages {
			// /cluster/resources leaves out a disabled storage, or one
			// configured for no current node: its content cannot be read.
			if len(res.StorageNodes[s]) == 0 {
				return nil, fmt.Errorf("storage %s is on no node Proxmox reports, so what it holds cannot be "+
					"checked; enable it or fix its nodes in Datacenter, Storage, or delete it yourself once "+
					"you know it is empty", s)
			}
			for _, n := range res.StorageNodes[s] {
				if !online(res, n) {
					return nil, fmt.Errorf("node %s is not online, so what storage %s holds there cannot be checked; "+
						"bring it back, or remove it from the storage's nodes in Datacenter, Storage if it is gone "+
						"for good", n, s)
				}
				// The content list shows the content types the storage is
				// configured for, which are the ones kurnik puts there.
				var content []struct {
					VolID string `json:"volid"`
				}
				if err := c.Get(ctx, "/nodes/"+n+"/storage/"+s+"/content", nil, &content); err != nil {
					if IsNotFound(err) {
						continue
					}
					return nil, fmt.Errorf("reading storage %s on node %s: %w", s, n, err)
				}
				for _, v := range content {
					busy = append(busy, fmt.Sprintf("storage %s holds %s on node %s", s, v.VolID, n))
				}
			}
		}
	}
	return busy, nil
}

func (c *Client) deleteInstallation(ctx context.Context, o InstallationObjects) error {
	del := func(kind, path string) error {
		if err := c.deleteIfExists(ctx, path); err != nil {
			return fmt.Errorf("deleting %s: %w", kind, err)
		}
		return nil
	}
	for _, u := range o.Users {
		if err := del("user "+u, "/access/users/"+url.PathEscape(u)); err != nil {
			return err
		}
	}
	for _, g := range o.Groups {
		if err := del("group "+g, "/access/groups/"+url.PathEscape(g)); err != nil {
			return err
		}
	}
	for _, s := range o.Storages {
		if err := del("storage "+s, "/storage/"+url.PathEscape(s)); err != nil {
			return err
		}
	}
	for _, g := range o.FirewallGroups {
		if err := c.deleteFwGroup(ctx, g); err != nil {
			return err
		}
	}
	for _, s := range o.IPSets {
		err := c.Delete(ctx, pathFwIPSet+url.PathEscape(s), url.Values{paramForce: {"1"}}, nil)
		if err != nil && !IsNotFound(err) {
			return fmt.Errorf("deleting firewall IP set %s: %w", s, err)
		}
	}
	pools := slices.Clone(o.Pools)
	slices.SortStableFunc(pools, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
	for _, p := range pools {
		if err := c.Delete(ctx, "/pools", url.Values{paramPoolID: {p}}, nil); err != nil && !IsNotFound(err) {
			return fmt.Errorf("deleting pool %s: %w", p, err)
		}
	}
	for _, r := range o.Roles {
		if err := del("role "+r, "/access/roles/"+url.PathEscape(r)); err != nil {
			return err
		}
	}
	return nil
}

// deleteFwGroup deletes a datacenter security group: its rules first, from
// the last, since Proxmox deletes only a group with none.
func (c *Client) deleteFwGroup(ctx context.Context, g string) error {
	group := pathFwGroups + url.PathEscape(g)
	var rules []fwRule
	if err := c.Get(ctx, group, nil, &rules); err != nil && !IsNotFound(err) {
		return fmt.Errorf("reading firewall group %s: %w", g, err)
	}
	for _, r := range slices.Backward(rules) {
		if err := c.deleteIfExists(ctx, group+"/"+strconv.Itoa(r.Pos)); err != nil {
			return fmt.Errorf("deleting a rule of firewall group %s: %w", g, err)
		}
	}
	if err := c.deleteIfExists(ctx, group); err != nil {
		return fmt.Errorf("deleting firewall group %s: %w", g, err)
	}
	return nil
}

// installationParent names the parent pool among o's pools, the shortest.
func installationParent(o InstallationObjects) string {
	parent := "kurnik-<ID>"
	for _, p := range o.Pools {
		if !strings.Contains(p, "/") && (parent == "kurnik-<ID>" || len(p) < len(parent)) {
			parent = p
		}
	}
	return parent
}
