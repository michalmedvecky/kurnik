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
	"slices"
	"strconv"
	"strings"
)

// Bootstrap storages made at install (decision 0030, point 7). Creating a
// storage needs Datastore.Allocate on /storage, which can change or remove
// every storage entry of the cluster, so the platform gets none: kurnik
// init makes kurnik-<ID>-bs-1 ... -bs-<n>, and the operator gives each new
// tenant a free one, empties it when the tenant goes, and reports when none
// is free.

// DefaultBootstrapStorages is how many bootstrap storages kurnik init makes.
const DefaultBootstrapStorages = 16

// SharedBootstrapStorage is the installation's bootstrap storage number n.
func SharedBootstrapStorage(prefix string, n int) string { return prefix + "bs-" + strconv.Itoa(n) }

// IsSharedBootstrap tells whether s is one of the installation's bootstrap
// storages made at install.
func IsSharedBootstrap(prefix, s string) bool { return sharedBootstrapNumber(prefix, s) > 0 }

// sharedBootstrapNumber returns n of kurnik-<ID>-bs-<n>, or 0.
func sharedBootstrapNumber(prefix, s string) int {
	rest, ok := strings.CutPrefix(s, prefix+"bs-")
	if !ok || prefix == "" || rest == "" || rest[0] == '0' {
		return 0
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 || strconv.Itoa(n) != rest {
		return 0
	}
	return n
}

// EnsureBootstrapStorages makes the installation's bootstrap storages 1 to
// n: directory storages for ISO images under dir, on nodes (all when
// empty). Existing ones are kept; it never removes any.
func (c *Client) EnsureBootstrapStorages(ctx context.Context, prefix, dir string, nodes []string, n int) error {
	for i := 1; i <= n; i++ {
		name := SharedBootstrapStorage(prefix, i)
		params := url.Values{
			paramStorage: {name}, paramType: {"dir"}, "path": {strings.TrimRight(dir, "/") + "/" + name},
			paramContent: {contentISO}, "mkdir": {"1"}, "create-base-path": {"1"},
		}
		if len(nodes) > 0 {
			params.Set("nodes", strings.Join(nodes, ","))
		}
		if err := c.ensure(ctx, "/storage/"+name, "/storage", params); err != nil {
			return fmt.Errorf("bootstrap storage %s: %w", name, err)
		}
	}
	return nil
}

// StorageIDs lists the storages the token sees (Datastore.Audit is
// enough; reading one storage's entry needs Datastore.Allocate on it).
func (c *Client) StorageIDs(ctx context.Context) ([]string, error) {
	var all []struct {
		Storage string `json:"storage"`
	}
	if err := c.Get(ctx, "/storage", nil, &all); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, s := range all {
		out = append(out, s.Storage)
	}
	return out, nil
}

// SharedBootstrapStorages returns the installation's bootstrap storages
// among ids, in order of their number.
func SharedBootstrapStorages(prefix string, ids []string) []string {
	var out []string
	for _, s := range ids {
		if sharedBootstrapNumber(prefix, s) > 0 {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return sharedBootstrapNumber(prefix, a) - sharedBootstrapNumber(prefix, b)
	})
	return out
}

// EmptyBootstrapStorage deletes everything on the tenant's bootstrap
// storage on every node, before it is given to a tenant: a bootstrap ISO
// holds a node's join secret. It fails when any node is not online or its
// part of the storage cannot be read, since what is there cannot be
// checked; a node that does not hold the storage counts as empty.
func (c *Client) EmptyBootstrapStorage(ctx context.Context, p TenantPlan) error {
	if p.SharedBootstrap != "" {
		// Before anything is written there for the new tenant.
		if err := c.resetBootstrapACLs(ctx, p.Prefix, p.SharedBootstrap); err != nil {
			return err
		}
	}
	res, err := c.Resources(ctx)
	if err != nil {
		return err
	}
	bs := p.BootstrapStorage()
	// Only the nodes the storage is configured on: on any other, Proxmox
	// answers that the storage is not available there.
	nodes := res.StorageNodes[bs]
	if len(nodes) == 0 {
		return fmt.Errorf("bootstrap storage %s is on no node the platform can see; run kurnik init again", bs)
	}
	for _, n := range nodes {
		if !online(res, n) {
			return fmt.Errorf("node %s is not online, so what bootstrap storage %s holds there cannot be checked",
				n, bs)
		}
		path := "/nodes/" + n + "/storage/" + bs + "/content"
		var content []struct {
			VolID string `json:"volid"`
		}
		if err := c.Get(ctx, path, nil, &content); err != nil {
			if IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading bootstrap storage %s on node %s: %w", bs, n, err)
		}
		for _, v := range content {
			if err := c.deleteIfExists(ctx, path+"/"+url.PathEscape(v.VolID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// resetBootstrapACLs takes away every grant on a shared bootstrap storage
// but the platform user's own: a grant an earlier tenant's token made there
// (it holds PVEDatastoreAdmin on its storage, which lets it grant that role
// to anyone, decision 0030) would let that subject read the bootstrap ISOs,
// and so the join secrets, of the next tenant that gets the storage.
func (c *Client) resetBootstrapACLs(ctx context.Context, prefix, bs string) error {
	var entries []aclEntry
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return err
	}
	path := "/storage/" + bs
	for _, e := range entries {
		// The platform user, kurnik-<ID>-platform@pve, holds it to manage
		// the storage (decision 0030).
		if e.Path != path || e.Type == aclUser && e.UGID == prefix+"platform@pve" && e.RoleID == roleDatastoreAdmin {
			continue
		}
		subject, ok := map[string]string{aclUser: paramUsers, aclToken: paramTokens, ruleGroup: paramGroups}[e.Type]
		if !ok {
			continue
		}
		if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {path}, paramRoles: {e.RoleID},
			subject: {e.UGID}, paramDelete: {"1"}}, nil); err != nil {
			why := ""
			if IsForbidden(err) {
				why = "; the platform token may not remove this role, so a Proxmox administrator must remove the grant"
			}
			return fmt.Errorf("taking %s on %s away from %s: %w%s", e.RoleID, path, e.UGID, err, why)
		}
	}
	return nil
}
