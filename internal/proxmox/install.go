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
	return c.ensureNamedGroup(ctx, ComponentGroup(prefix, comp), "kurnik: every tenant's "+comp+" user")
}

// ensureNamedGroup makes group g unless it exists. It looks in the list of
// groups, which shows those the caller holds User.Modify on: reading one
// group needs Sys.Audit on /access/groups, which the narrow platform token
// lacks (decision 0030). Creating one needs Group.Allocate, which only
// kurnik init's credential has.
func (c *Client) ensureNamedGroup(ctx context.Context, g, comment string) error {
	var groups []struct {
		GroupID string `json:"groupid"`
	}
	if err := c.Get(ctx, "/access/groups", nil, &groups); err != nil {
		return fmt.Errorf("listing groups: %w", err)
	}
	for _, have := range groups {
		if have.GroupID == g {
			return nil
		}
	}
	err := c.Post(ctx, "/access/groups", url.Values{paramGroupID: {g}, paramComment: {comment}}, nil)
	switch {
	case err == nil || isAlreadyExists(err):
		return nil
	case IsForbidden(err):
		return fmt.Errorf("group %s is missing and the platform token may not create groups: run kurnik init again: %w", g, err)
	}
	return fmt.Errorf("group %s: %w", g, err)
}

// StorageGroup is the group whose users may allocate space on one storage
// of the environment: kurnik-<ID>-storage-<storage>. A tenant's CAPMOX and
// CSI users are in the groups of the storages the tenant was given, so
// Proxmox still keeps a tenant to its own storages, while the grant, which
// needs Permissions.Modify, is made once by kurnik init (decision 0030,
// point 6). The platform changes only who is in the group.
func StorageGroup(prefix, storage string) string { return prefix + "storage-" + storage }

// groupGrant is a grant to one of the installation's groups.
type groupGrant struct {
	path, role string
	propagate  bool
	group      string
}

func (g groupGrant) String() string { return g.role + " on " + g.path + " for group " + g.group }

// groupGrants are the grants of the installation's groups: Sys.Audit on /
// and /nodes for the CAPMOX group, which reads cluster and node status,
// and the space role on each storage for that storage's group. They need
// Permissions.Modify, which the platform does not hold, so kurnik init
// sets them, and the person when a storage is added to the environment.
func groupGrants(prefix string, storages []string) []groupGrant {
	capmox := ComponentGroup(prefix, ComponentCAPMOX)
	out := make([]groupGrant, 0, 2+len(storages))
	out = append(out,
		groupGrant{"/", AuditRole(prefix), false, capmox},
		groupGrant{pathNodes, AuditRole(prefix), true, capmox})
	for _, s := range storages {
		out = append(out, groupGrant{"/storage/" + s, prefix + "space", true, StorageGroup(prefix, s)})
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
	have := map[groupGrant]bool{}
	for _, e := range entries {
		if e.Type == "group" {
			have[groupGrant{e.Path, e.RoleID, e.Propagate == 1, e.UGID}] = true
		}
	}
	var missing []groupGrant
	for _, g := range groupGrants(prefix, storages) {
		if !have[g] {
			missing = append(missing, g)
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
	for _, st := range storages {
		if err := c.ensureNamedGroup(ctx, StorageGroup(prefix, st),
			"kurnik: users that may allocate space on storage "+st); err != nil {
			return err
		}
	}
	for _, g := range missing {
		if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {g.path}, paramRoles: {g.role},
			paramPropagate: {b2s(g.propagate)}, paramGroups: {g.group}}, nil); err != nil {
			return fmt.Errorf("granting %s: %w", g, err)
		}
	}
	parent := ParentPool(prefix)
	if err := c.ensurePool(ctx, parent, "kurnik installation "+parent); err != nil {
		return fmt.Errorf("parent pool %s: %w", parent, err)
	}
	return nil
}
