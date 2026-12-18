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
	"strings"
)

// The platform user (decision 0030, "The platform user's ACLs"). kurnik
// init, with the administrator credential it is given once, makes the user
// kurnik-<ID>-platform@pve, grants it exactly the ACLs below and makes its
// token, which the operator then uses instead of the administrator's. The
// user is in no group: the platform holds User.Modify on kurnik's groups,
// and must not be able to change itself.

// PlatformUser is the user whose token the operator uses.
func PlatformUser(prefix string) string { return prefix + "platform@pve" }

// platformTokenName is the name of the platform user's one token.
const platformTokenName = "operator"

// PlatformTokenID is the platform token's ID, user@realm!name.
func PlatformTokenID(prefix string) string { return PlatformUser(prefix) + "!" + platformTokenName }

// PlatformRole is the platform's role on the parent pool.
func PlatformRole(prefix string) string { return prefix + "platform" }

// pveVMAdminPrivs are the privileges of the built-in role PVEVMAdmin.
const pveVMAdminPrivs = capmoxVMPrivs + ",VM.Config.Network,VM.Snapshot,VM.Snapshot.Rollback,VM.Backup"

// platformRoles are the roles only the platform user holds.
func platformRoles(prefix string) map[string]string {
	return map[string]string{
		PlatformRole(prefix): "Pool.Allocate,Pool.Audit," + pveVMAdminPrivs,
		prefix + "users":     "Realm.AllocateUser",
		prefix + "group":     "User.Modify",
		prefix + "sdn":       "SDN.Allocate,SDN.Audit",
		prefix + "sdn-audit": "SDN.Audit",
		templateRole(prefix): "Pool.Allocate,Pool.Audit,VM.Audit,VM.Clone",
	}
}

// templateRole is the platform's role on a template pool outside the parent
// pool, which may hold VMs that are not kurnik's: enough to read and clone
// the templates and to grant tenants PVETemplateUser there, nothing more.
func templateRole(prefix string) string { return prefix + "templates" }

// PlatformScope is what the platform user is given rights on, besides the
// installation's own objects.
type PlatformScope struct {
	Zone         string   // the environment's SDN zone
	TemplatePool string   // the environment's template pool
	Storages     []string // the environment's storages
	Bootstrap    []string // the installation's bootstrap storages
}

// userGrant is a grant to the platform user.
type userGrant struct {
	path, role string
	propagate  bool
}

func (g userGrant) String() string {
	return fmt.Sprintf("%s on %s (propagate %v)", g.role, g.path, g.propagate)
}

// platformGrants are the platform user's ACLs.
func platformGrants(prefix string, s PlatformScope) []userGrant {
	g := []userGrant{
		{"/", AuditRole(prefix), false},
		{pathNodes, AuditRole(prefix), true},
		{"/access", AuditRole(prefix), false},
		{"/access/realm/pve", prefix + "users", false},
		{"/pool/" + ParentPool(prefix), PlatformRole(prefix), true},
		// Applying SDN needs SDN.Allocate on /sdn, not below it; reading
		// every zone's subnets (their gateways are host addresses) needs
		// SDN.Audit below it.
		{"/sdn", prefix + "sdn", false},
		{"/sdn", prefix + "sdn-audit", true},
	}
	if s.Zone != "" {
		g = append(g, userGrant{"/sdn/zones/" + s.Zone, "PVESDNAdmin", true})
	}
	if t := s.TemplatePool; t != "" && t != ParentPool(prefix) && !strings.HasPrefix(t, ParentPool(prefix)+"/") {
		g = append(g, userGrant{"/pool/" + t, templateRole(prefix), true})
	}
	for _, c := range Components {
		g = append(g, userGrant{"/access/groups/" + ComponentGroup(prefix, c), prefix + "group", false})
	}
	for _, st := range s.Storages {
		g = append(g, userGrant{"/access/groups/" + StorageGroup(prefix, st), prefix + "group", false},
			userGrant{"/storage/" + st, prefix + "space", false})
	}
	for _, bs := range s.Bootstrap {
		// A propagated grant there needs a propagated superset (fact 1).
		g = append(g, userGrant{"/storage/" + bs, roleDatastoreAdmin, true})
	}
	return g
}

// EnsurePlatformUser makes the platform user and its roles, and makes its
// ACLs exactly platformGrants: a grant it holds beyond them is taken away.
// It does not make the token (PlatformToken).
func (c *Client) EnsurePlatformUser(ctx context.Context, prefix string, s PlatformScope) error {
	if err := c.ensureRoleSet(ctx, platformRoles(prefix)); err != nil {
		return fmt.Errorf("platform roles: %w", err)
	}
	user := PlatformUser(prefix)
	if err := c.ensure(ctx, "/access/users/"+user, "/access/users", url.Values{
		paramUserID: {user}, paramComment: {"kurnik " + strings.TrimSuffix(prefix, "-") + " platform (operator)"},
	}); err != nil {
		return fmt.Errorf("user %s: %w", user, err)
	}
	var entries []struct {
		aclEntry
		Propagate int `json:"propagate"`
	}
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return err
	}
	want := platformGrants(prefix, s)
	have := map[userGrant]bool{}
	for _, e := range entries {
		if e.Type != aclUser || e.UGID != user {
			continue
		}
		g := userGrant{e.Path, e.RoleID, e.Propagate == 1}
		have[g] = true
		if !slices.Contains(want, g) && !adminBridgeGrant(g, s.Zone) {
			if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {g.path}, paramRoles: {g.role},
				paramUsers: {user}, paramDelete: {"1"}}, nil); err != nil {
				return fmt.Errorf("taking away %s: %w", g, err)
			}
		}
	}
	for _, g := range want {
		if have[g] {
			continue
		}
		if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {g.path}, paramRoles: {g.role},
			paramPropagate: {b2s(g.propagate)}, paramUsers: {user}}, nil); err != nil {
			return fmt.Errorf("granting %s: %w", g, err)
		}
	}
	return nil
}

// adminBridgeGrant tells whether g is a grant the Proxmox administrator
// gave the platform user on a vnet or bridge outside kurnik's zone, for
// tenants with existingVnet (decision 0030, point 8). kurnik init does not
// know those tenants, so it leaves such grants alone.
func adminBridgeGrant(g userGrant, zone string) bool {
	rest, ok := strings.CutPrefix(g.path, "/sdn/zones/")
	if !ok || g.role != "PVESDNAdmin" {
		return false
	}
	// Only a vnet or bridge, never a whole zone: an earlier zone of the
	// environment loses its grant.
	z, vnet, _ := strings.Cut(rest, "/")
	return z != zone && vnet != "" && !strings.Contains(vnet, "/")
}

// PlatformToken makes a new token for the platform user, without
// privilege separation, replacing the one it has, and returns its ID and
// secret. Proxmox shows a token's secret only when it is made.
func (c *Client) PlatformToken(ctx context.Context, prefix string) (id, secret string, err error) {
	path := "/access/users/" + PlatformUser(prefix) + "/token/" + platformTokenName
	if err := c.deleteIfExists(ctx, path); err != nil {
		return "", "", err
	}
	var out struct {
		FullTokenID string `json:"full-tokenid"`
		Value       string `json:"value"`
	}
	if err := c.Post(ctx, path, url.Values{paramPrivsep: {"0"}, paramComment: {"kurnik operator"}}, &out); err != nil {
		return "", "", err
	}
	if out.Value == "" {
		return "", "", fmt.Errorf("no secret came back for token %s", PlatformTokenID(prefix))
	}
	return PlatformTokenID(prefix), out.Value, nil
}

// LegacyObjects names what an installation still has on Proxmox from before
// decision 0030, which the narrow platform token cannot reach: tenants'
// flat pools kurnik-<ID>-<tenant> and the flat placeholder pool, users
// that kurnik made as a tenant's one user, and tenants' own bootstrap
// storages kurnik-<ID>-<tenant>-bs (before point 7). kurnik init asks it with the
// administrator's token, so that a tenant whose Kubernetes status was lost
// still keeps the installation on that token.
func (c *Client) LegacyObjects(ctx context.Context, prefix string) ([]string, error) {
	var pools []struct {
		PoolID string `json:"poolid"`
	}
	if err := c.Get(ctx, "/pools", nil, &pools); err != nil {
		return nil, fmt.Errorf("listing pools: %w", err)
	}
	var out []string
	for _, p := range pools {
		if strings.HasPrefix(p.PoolID, prefix) {
			out = append(out, "pool "+p.PoolID)
		}
	}
	var users []struct {
		UserID  string `json:"userid"`
		Comment string `json:"comment"`
	}
	if err := c.Get(ctx, "/access/users", nil, &users); err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	ids, err := c.StorageIDs(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if strings.HasPrefix(id, prefix) && strings.HasSuffix(id, "-bs") {
			out = append(out, "storage "+id)
		}
	}
	tenantOf := "kurnik " + ParentPool(prefix) + " tenant "
	for _, u := range users {
		// A component user has "_" in its name; a tenant name has none.
		if strings.HasPrefix(u.UserID, prefix) && !strings.Contains(u.UserID, "_") && strings.HasPrefix(u.Comment, tenantOf) {
			out = append(out, "user "+u.UserID)
		}
	}
	return out, nil
}

// RemoveEarlyComponentGrants takes away the grants that component users
// made before group ACLs held directly: the audit role on / and /nodes and
// the space role on storages, which they now hold through their groups. The
// narrow platform token cannot remove them (Permissions.Modify on / and
// /nodes, Datastore.Allocate on a storage), so kurnik init does, with the
// administrator's token, before the operator switches (decision 0030,
// point 6). It returns how many it removed.
func (c *Client) RemoveEarlyComponentGrants(ctx context.Context, prefix string) (int, error) {
	var entries []aclEntry
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		user, ok := strings.CutSuffix(e.UGID, "@pve")
		if e.Type != aclUser || !ok || !strings.HasPrefix(user, prefix) || !strings.Contains(user, "_") {
			continue
		}
		audit := (e.Path == "/" || e.Path == pathNodes) && e.RoleID == AuditRole(prefix)
		space := strings.HasPrefix(e.Path, "/storage/") && e.RoleID == prefix+"space"
		if !audit && !space {
			continue
		}
		if err := c.Put(ctx, "/access/acl", url.Values{paramPath: {e.Path}, paramRoles: {e.RoleID},
			paramUsers: {e.UGID}, paramDelete: {"1"}}, nil); err != nil {
			return n, fmt.Errorf("taking %s on %s away from %s: %w", e.RoleID, e.Path, e.UGID, err)
		}
		n++
	}
	return n, nil
}
