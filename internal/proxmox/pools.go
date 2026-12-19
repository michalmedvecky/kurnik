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
	"strconv"
	"strings"
)

// Pools nest (Proxmox VE 8.1 and later): every pool of an installation sits
// under its parent pool kurnik-<ID>, so the platform's role on that one pool
// reaches only kurnik's VMs (decision 0030, point 1). A nested pool's ID has
// a "/", so it goes in the poolid parameter of /pools, never in the path.

// ParentPool is the installation's parent pool, kurnik-<ID>.
func ParentPool(prefix string) string { return strings.TrimSuffix(prefix, "-") }

// Pool of the tenant: kurnik-<ID>/<tenant>, or for a tenant made before
// decision 0030 its flat pool kurnik-<ID>-<tenant> (FlatPool), which it
// keeps: moving its VMs would replace every node of its clusters, since the
// pool is part of their machine templates (product owner, 2026-12-18).
func (p TenantPlan) Pool() string {
	if p.FlatPool {
		return p.LegacyPool()
	}
	return ParentPool(p.Prefix) + "/" + p.Tenant
}

// DetectLegacy keeps what a tenant made before decision 0030 has, when its
// status no longer says so (a restore without status, say): its flat pool
// (FlatPool) if Proxmox has it, and its one user with privilege-separated
// tokens (ComponentUsers off) if Proxmox has that user. statusPool and
// statusUser are the tenant status's pool and user.
func (c *Client) DetectLegacy(ctx context.Context, p *TenantPlan, statusPool, statusUser string) error {
	if statusPool == "" && !p.FlatPool {
		switch _, err := c.pool(ctx, p.LegacyPool()); {
		case err == nil:
			p.FlatPool = true
		case IsForbidden(err):
			// The narrow platform token audits only pools under the parent
			// pool; an installation with flat pools keeps the
			// administrator token (decision 0030), so this pool is absent
			// (lab run of PR 100 on a fresh installation).
		case !IsNotFound(err):
			return fmt.Errorf("looking for pool %s: %w", p.LegacyPool(), err)
		}
	}
	if statusUser == "" && p.ComponentUsers {
		var u struct {
			Comment string `json:"comment"`
		}
		switch err := c.Get(ctx, "/access/users/"+p.User(), nil, &u); {
		case err == nil && u.Comment == p.legacyComment():
			p.ComponentUsers = false
		case err == nil:
			return fmt.Errorf("user %s exists but kurnik did not make it for tenant %s (its comment is not %q); "+
				"kurnik does not touch it: find out whose it is from its comment", p.User(), p.Tenant, p.legacyComment())
		case IsForbidden(err):
			// The narrow platform token reads only users in kurnik's groups,
			// and an old tenant's user is in none; such an installation keeps
			// the administrator token (decision 0030), so this user is absent.
		case !IsNotFound(err):
			return fmt.Errorf("looking for user %s: %w", p.User(), err)
		}
	}
	return nil
}

// LegacyPool is a tenant's pool before decision 0030, kurnik-<ID>-<tenant>.
func (p TenantPlan) LegacyPool() string { return p.Prefix + p.Tenant }

// poolMember is one member of a pool.
type poolMember struct {
	Type string `json:"type"`
	VMID int    `json:"vmid"`
}

// pool reads a pool's members; a missing pool is IsNotFound. Proxmox lists
// only the pools the caller may audit, so an empty answer is a missing pool
// too.
func (c *Client) pool(ctx context.Context, id string) ([]poolMember, error) {
	var out []struct {
		PoolID  string       `json:"poolid"`
		Members []poolMember `json:"members"`
	}
	if err := c.Get(ctx, "/pools", url.Values{paramPoolID: {id}}, &out); err != nil {
		return nil, err
	}
	for _, p := range out {
		if p.PoolID == id {
			return p.Members, nil
		}
	}
	return nil, &APIError{Method: http.MethodGet, Path: "/pools", Status: http.StatusNotFound,
		Message: fmt.Sprintf("pool %q does not exist", id)}
}

// PoolVMs lists the VMIDs in a pool; a missing pool is IsNotFound.
func (c *Client) PoolVMs(ctx context.Context, pool string) ([]int, error) {
	members, err := c.pool(ctx, pool)
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, m := range members {
		if m.Type == "qemu" || m.Type == "lxc" {
			ids = append(ids, m.VMID)
		}
	}
	return ids, nil
}

// ensurePool creates pool id, and its parent first, unless they exist.
func (c *Client) ensurePool(ctx context.Context, id, comment string) error {
	if parent, _, nested := strings.Cut(id, "/"); nested {
		if err := c.ensurePool(ctx, parent, "kurnik installation "+parent); err != nil {
			return err
		}
	}
	_, err := c.pool(ctx, id)
	switch {
	case err == nil:
		return nil
	case !IsNotFound(err):
		return err
	}
	if err := c.Post(ctx, "/pools", url.Values{paramPoolID: {id}, paramComment: {comment}}, nil); err != nil {
		return fmt.Errorf("creating pool %s: %w", id, err)
	}
	return nil
}

// moveToPool moves VMs into pool from whatever pool they are in.
func (c *Client) moveToPool(ctx context.Context, pool string, vms []int) error {
	if len(vms) == 0 {
		return nil
	}
	ids := make([]string, 0, len(vms))
	for _, v := range vms {
		ids = append(ids, strconv.Itoa(v))
	}
	params := url.Values{paramPoolID: {pool}, "vms": {strings.Join(ids, ",")}, "allow-move": {"1"}}
	if err := c.Put(ctx, "/pools", params, nil); err != nil {
		return fmt.Errorf("moving VMs %v to pool %s: %w", vms, pool, err)
	}
	return nil
}

// deletePool deletes a pool; a missing one is no error.
func (c *Client) deletePool(ctx context.Context, id string) error {
	if err := c.Delete(ctx, "/pools", url.Values{paramPoolID: {id}}, nil); err != nil && !IsNotFound(err) {
		return err
	}
	return nil
}
