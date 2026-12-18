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
	"net/url"
	"strings"
)

// What `kurnik init` makes on Proxmox for an installation (decision 0030,
// points 1, 5 and 6): the installation's roles, one group per tenant
// component, and the parent pool. It runs with the administrator
// credential given to `kurnik init`; the operator later only reads these.

// ComponentGroup is the group of every tenant's user of one component,
// kurnik-<ID>-capmox, -csi or -ccm, which carries the grants that are the
// same for every tenant (decision 0030, point 6).
func ComponentGroup(prefix, component string) string { return prefix + component }

// ensureGroup makes a component's group unless it exists.
func (c *Client) ensureGroup(ctx context.Context, prefix, comp string) error {
	g := ComponentGroup(prefix, comp)
	if err := c.ensure(ctx, "/access/groups/"+g, "/access/groups", url.Values{
		paramGroupID: {g}, paramComment: {"kurnik: every tenant's " + comp + " user"},
	}); err != nil {
		return fmt.Errorf("group %s: %w", g, err)
	}
	return nil
}

// groupGrant is a grant to component groups: what every tenant's users of
// those components hold (decision 0030, point 6).
type groupGrant struct {
	path, role string
	propagate  bool
	components []string
}

func (g groupGrant) String() string {
	return g.role + " on " + g.path + " for the groups of " + strings.Join(g.components, ", ")
}

// groupGrants are the grants of the component groups: Sys.Audit on / and
// /nodes for CAPMOX, which reads cluster and node status, and the space
// role on each storage of the environment for CAPMOX and CSI. They need
// Permissions.Modify, which the platform does not hold, so kurnik init
// sets them, and the person when the environment's storages change.
func groupGrants(prefix string, storages []string) []groupGrant {
	out := make([]groupGrant, 0, 2+len(storages))
	out = append(out,
		groupGrant{"/", AuditRole(prefix), false, []string{ComponentCAPMOX}},
		groupGrant{pathNodes, AuditRole(prefix), true, []string{ComponentCAPMOX}})
	for _, s := range storages {
		out = append(out, groupGrant{"/storage/" + s, prefix + "space", true, []string{ComponentCAPMOX, ComponentCSI}})
	}
	return out
}

// missingGroupGrants returns the group grants for storages that Proxmox
// does not have.
func (c *Client) missingGroupGrants(ctx context.Context, prefix string, storages []string) ([]groupGrant, error) {
	var entries []struct {
		aclEntry
		Propagate int `json:"propagate"`
	}
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, e := range entries {
		if e.Type == "group" {
			have[e.UGID+"\x00"+e.Path+"\x00"+e.RoleID+"\x00"+b2s(e.Propagate == 1)] = true
		}
	}
	var missing []groupGrant
	for _, g := range groupGrants(prefix, storages) {
		for _, comp := range g.components {
			if !have[ComponentGroup(prefix, comp)+"\x00"+g.path+"\x00"+g.role+"\x00"+b2s(g.propagate)] {
				missing = append(missing, g)
				break
			}
		}
	}
	return missing, nil
}

// EnsureInstallation makes the installation's roles, component groups,
// their grants for storages (the environment's) and the parent pool, and
// corrects a role whose privileges differ. Running it again changes
// nothing.
func (c *Client) EnsureInstallation(ctx context.Context, prefix string, storages []string) error {
	if prefix == "" {
		return fmt.Errorf("no installation prefix")
	}
	if err := c.ensureRoles(ctx, prefix); err != nil {
		return fmt.Errorf("installation roles: %w", err)
	}
	for _, comp := range Components {
		if err := c.ensureGroup(ctx, prefix, comp); err != nil {
			return err
		}
	}
	missing, err := c.missingGroupGrants(ctx, prefix, storages)
	if err != nil {
		return err
	}
	for _, g := range missing {
		groups := make([]string, 0, len(g.components))
		for _, comp := range g.components {
			groups = append(groups, ComponentGroup(prefix, comp))
		}
		if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {g.path}, paramRoles: {g.role},
			"propagate": {b2s(g.propagate)}, paramGroups: {strings.Join(groups, ",")}}, nil); err != nil {
			return fmt.Errorf("granting %s: %w", g, err)
		}
	}
	parent := ParentPool(prefix)
	if err := c.ensurePool(ctx, parent, "kurnik installation "+parent); err != nil {
		return fmt.Errorf("parent pool %s: %w", parent, err)
	}
	return nil
}
