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
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Components that get a token of their own.
const (
	ComponentCAPMOX = "capmox"
	ComponentCSI    = "csi"
	ComponentCCM    = "ccm"
)

// Components lists the tenant tokens in a stable order.
var Components = []string{ComponentCAPMOX, ComponentCSI, ComponentCCM}

// TenantPlan is everything a tenant has on Proxmox, derived from the
// installation, the environment and the Tenant object.
type TenantPlan struct {
	Prefix       string // kurnik-<installation ID>-
	Tenant       string
	TemplatePool string
	Storage      []string // storage IDs granted for disks
	Nodes        []string // Proxmox nodes the bootstrap storage is configured on
	BootstrapDir string   // root directory for per-tenant bootstrap storage
	Zone         string   // SDN zone; empty with ExistingBridge
	VnetPrefix   string
	// ExistingBridge "zone/name" (e.g. localnetwork/vmbr0) instead of a vnet of our own.
	ExistingBridge string
	SubnetCIDR     string
	Gateway        string
	SNAT           bool
	// ProxmoxAddresses are every address of the Proxmox hosts, which the
	// tenant's VMs may not reach (decision 0029).
	ProxmoxAddresses []string
	// HostAccess is what the tenant's VMs may still send to those addresses.
	HostAccess []HostRule
	// ControllerVMIDs own the CSI volumes of the tenant's clusters
	// ("vm-<id>-pvc-..."); no VM has them. Proxmox checks access to such a
	// volume on /vms/<id>, so the CSI token gets its role there.
	ControllerVMIDs []int
	// ControllerVMs, when not nil, tells which of ControllerVMIDs hold a
	// VM (a placeholder). The CSI grant on /vms/<id> goes only to those:
	// without Permissions.Modify, Proxmox lets the platform set an ACL on
	// a VM path only where it holds VM.Allocate, which it has through the
	// placeholders' pool and not on a VMID that holds nothing (decision
	// 0030). EnsureTenant fills it.
	ControllerVMs map[int]bool
	// FlatPool keeps a tenant made before decision 0030 in its flat pool
	// (Pool).
	FlatPool bool
	// ComponentUsers gives each token a user of its own (ComponentUser)
	// instead of privilege-separated tokens of one user (User); tenants
	// made after decision 0030 have it.
	ComponentUsers bool
	// SharedBootstrap is the installation's bootstrap storage
	// kurnik-<ID>-bs-<n> the tenant was given (decision 0030, point 7);
	// empty for a tenant made before it, which has a storage of its own.
	SharedBootstrap string
}

// User of the tenant, in the pve realm.
func (p TenantPlan) User() string { return p.Prefix + p.Tenant + "@pve" }

// BootstrapStorage is the tenant's own ISO storage. CAPMOX uploads the
// bootstrap ISO to the first ISO storage its token can see, so a storage per
// tenant keeps tenants' join secrets apart (finding of spike S3a).
func (p TenantPlan) BootstrapStorage() string {
	if p.SharedBootstrap != "" {
		return p.SharedBootstrap
	}
	return p.LegacyBootstrapStorage()
}

// LegacyBootstrapStorage is the storage of its own that a tenant made
// before decision 0030, point 7 has.
func (p TenantPlan) LegacyBootstrapStorage() string { return p.Prefix + p.Tenant + "-bs" }

// Vnet returns the generated vnet ID (at most 8 characters) or "".
func (p TenantPlan) Vnet() string {
	if p.ExistingBridge != "" {
		return ""
	}
	sum := sha256.Sum256([]byte(p.Prefix + p.Tenant))
	s := new(big.Int).SetBytes(sum[:]).Text(36)
	n := 8 - len(p.VnetPrefix)
	return p.VnetPrefix + s[:n]
}

// BridgePath is the SDN path the capmox token may use, and the bridge VMs attach to.
func (p TenantPlan) BridgePath() (aclPath, bridge string) {
	if p.ExistingBridge != "" {
		_, name, _ := strings.Cut(p.ExistingBridge, "/")
		return "/sdn/zones/" + p.ExistingBridge, name
	}
	return "/sdn/zones/" + p.Zone + "/" + p.Vnet(), p.Vnet()
}

// AuditRole may be granted on / and /nodes.
func AuditRole(prefix string) string { return prefix + "audit" }

// Roles the installation defines; the rest are built-in roles.
func installationRoles(prefix string) map[string]string {
	return map[string]string{
		AuditRole(prefix):    "Sys.Audit",
		prefix + "space":     "Datastore.AllocateSpace,Datastore.Audit",
		prefix + "csi-vm":    "VM.Audit,VM.Config.Disk",
		prefix + "ccm-vm":    "VM.Audit,VM.GuestAgent.Audit",
		CAPMOXVMRole(prefix): capmoxVMPrivs,
	}
}

// CAPMOXVMRole is the CAPMOX token's role on the tenant's pool.
func CAPMOXVMRole(prefix string) string { return prefix + "capmox-vm" }

// capmoxVMPrivs are the privileges of the built-in role PVEVMAdmin
// (pve-access-control, AccessControl.pm) without VM.Config.Network,
// VM.Snapshot, VM.Snapshot.Rollback and VM.Backup (decision 0032).
// Proxmox guards a VM's firewall options, rules and ipsets with
// VM.Config.Network, so with it the token could switch off its VMs'
// firewall; the platform writes the VMs' network devices instead
// (EnsureVMFirewall). A rollback or a restore over a VM would bring back
// a network device without the platform, and CAPMOX uses neither.
const capmoxVMPrivs = "VM.Allocate,VM.Audit,VM.Clone,VM.Config.CDROM,VM.Config.CPU," +
	"VM.Config.Cloudinit,VM.Config.Disk,VM.Config.HWType,VM.Config.Memory,VM.Config.Options,VM.Console," +
	"VM.GuestAgent.Audit,VM.GuestAgent.FileRead,VM.GuestAgent.FileSystemMgmt,VM.GuestAgent.FileWrite," +
	"VM.GuestAgent.Unrestricted,VM.Migrate,VM.PowerMgmt,VM.Replicate"

type acl struct {
	path, role string
	propagate  bool
}

// acls returns, per component, what its user and token are granted
// (contract "Proxmox privileges per component", section 3).
func (p TenantPlan) acls() map[string][]acl {
	sdnPath, _ := p.BridgePath()
	pre := p.Prefix
	capmox := make([]acl, 0, 6+len(p.Storage))
	if !p.ComponentUsers {
		// Component users hold these through their group (groupGrants).
		capmox = append(capmox, acl{"/", AuditRole(pre), false}, acl{pathNodes, AuditRole(pre), true})
	}
	capmox = append(capmox, []acl{
		{"/pool/" + p.Pool(), CAPMOXVMRole(pre), true},
		{"/pool/" + p.TemplatePool, "PVETemplateUser", true},
		{sdnPath, "PVESDNUser", true},
		{"/storage/" + p.BootstrapStorage(), roleDatastoreAdmin, true},
	}...)
	// Sys.Audit on / or on a node shows that node's task log, which holds
	// every tenant's and the platform's tasks (decision 0023, item 3). The
	// CSI and cloud controllers work without it; only CAPMOX needs it.
	csi := make([]acl, 0, 1+len(p.ControllerVMIDs)+len(p.Storage))
	csi = append(csi, acl{"/pool/" + p.Pool(), pre + "csi-vm", true})
	for _, id := range p.ControllerVMIDs {
		if p.ControllerVMs == nil || p.ControllerVMs[id] {
			csi = append(csi, acl{fmt.Sprintf("/vms/%d", id), pre + "csi-vm", false})
		}
	}
	if !p.ComponentUsers { // component users: through their storage groups
		for _, s := range p.Storage {
			capmox = append(capmox, acl{"/storage/" + s, pre + "space", true})
			csi = append(csi, acl{"/storage/" + s, pre + "space", true})
		}
	}
	// The cloud controller reads HA groups on / for node labels; without
	// Sys.Audit it logs that and sets no HA group label. kurnik uses none.
	ccm := []acl{
		{"/pool/" + p.Pool(), pre + "ccm-vm", true},
	}
	return map[string][]acl{ComponentCAPMOX: capmox, ComponentCSI: csi, ComponentCCM: ccm}
}

// aclToken is the type of an /access/acl entry for an API token.
const (
	aclToken = "token"
	aclUser  = "user"
)

// aclEntry is one entry of /access/acl.
type aclEntry struct {
	Path   string `json:"path"`
	RoleID string `json:"roleid"`
	Type   string `json:"type"`
	UGID   string `json:"ugid"`
}

// subjectComponent tells whose subject ugid (of ACL entry type typ) is:
// the component it acts for, "*" for a tenant's one user, which holds what
// all its tokens hold, or "" for no subject of this tenant. With component
// users, only the users carry grants; their tokens have none of their own.
func (p TenantPlan) subjectComponent(typ, ugid string) string {
	if p.ComponentUsers {
		return p.componentUserOf(typ, ugid)
	}
	return p.legacySubjectOf(typ, ugid)
}

// componentUserOf is subjectComponent for component users.
func (p TenantPlan) componentUserOf(typ, ugid string) string {
	rest, ok := strings.CutPrefix(ugid, p.componentUserPrefix())
	name, isUser := strings.CutSuffix(rest, "@pve")
	if !ok || !isUser || typ != aclUser {
		return ""
	}
	return componentOf(name)
}

// legacySubjectOf is subjectComponent for a tenant's one user and its
// tokens.
func (p TenantPlan) legacySubjectOf(typ, ugid string) string {
	switch typ {
	case aclUser:
		if ugid == p.User() {
			return "*"
		}
	case aclToken:
		if name, ok := strings.CutPrefix(ugid, p.User()+"!"); ok {
			return componentOf(name)
		}
	}
	return ""
}

// planned tells whether the plan grants role on path to a subject acting
// for comp (subjectComponent).
func (p TenantPlan) planned(comp, path, role string) bool {
	for c, list := range p.acls() {
		if comp != "*" && comp != c {
			continue
		}
		for _, a := range list {
			if a.path == path && a.role == role {
				return true
			}
		}
	}
	return false
}

// tenantSubject tells whether ugid is one of the tenant's live subjects:
// its user, or a token or component user among tokens (each component's
// live token names; a component it does not list has one token named
// after it).
func (p TenantPlan) tenantSubject(typ, ugid string, tokens map[string][]string) bool {
	comp := p.subjectComponent(typ, ugid)
	switch comp {
	case "*":
		return true
	case "":
		return false
	}
	names := tokens[comp]
	if len(names) == 0 && !p.ComponentUsers {
		names = []string{comp}
	}
	for _, n := range names {
		if ugid == p.ComponentUser(n) || ugid == p.User()+"!"+n {
			return true
		}
	}
	return false
}

// staleGrants returns the entries of the tenant's live subjects
// (tenantSubject) that the plan does not grant: a storage taken from the
// tenant, a changed template pool or bridge, or a grant an earlier version
// made. Component users are judged only when live: one named like them
// but not made by kurnik for this tenant (componentUsers checks the
// comment) is left alone.
func (p TenantPlan) staleGrants(entries []aclEntry, tokens map[string][]string) []aclEntry {
	var out []aclEntry
	for _, e := range entries {
		live := p.tenantSubject(e.Type, e.UGID, tokens)
		// Every token of the tenant's one user is kurnik's; one not live
		// keeps nothing.
		oldToken := !p.ComponentUsers && e.Type == aclToken && strings.HasPrefix(e.UGID, p.User()+"!")
		if live && p.controllerGrant(e) {
			// Made while the VMID held a VM, or by an earlier operator:
			// kurnik's, and Proxmox drops it with the VM.
			continue
		}
		if (oldToken && !live) || (live && !p.planned(p.subjectComponent(e.Type, e.UGID), e.Path, e.RoleID)) {
			out = append(out, e)
		}
	}
	return out
}

// controllerGrant tells whether e is the CSI grant on one of the tenant's
// controller VMIDs, whether or not that VMID holds a VM now.
func (p TenantPlan) controllerGrant(e aclEntry) bool {
	if e.RoleID != p.Prefix+"csi-vm" || !strings.HasPrefix(e.Path, "/vms/") {
		return false
	}
	id, err := strconv.Atoi(strings.TrimPrefix(e.Path, "/vms/"))
	return err == nil && slices.Contains(p.ControllerVMIDs, id)
}

// TenantState is what EnsureTenant found or created.
type TenantState struct {
	NewTokens map[string]Token // tokens created in this call
	// Tokens are the names of each component's tokens that exist after
	// the call: the current one and, during a rotation, the previous one.
	Tokens map[string][]string
	Vnet   string
	Bridge string
}

// EnsureTenant creates or corrects everything a tenant has on Proxmox. It is
// idempotent. want tells, per component, which tokens the caller holds and
// whether to rotate; see TokenWant and ensureTokens. Once tokens are being
// created, an error comes with the state so far: its NewTokens hold the
// secrets of the tokens already created, which Proxmox shows only once.
func (c *Client) EnsureTenant(ctx context.Context, p TenantPlan, want map[string]TokenWant) (*TenantState, error) {
	st := &TenantState{}
	if err := c.ensureRoles(ctx, p.Prefix); err != nil {
		return nil, err
	}
	comment := p.legacyComment()
	if err := c.ensurePool(ctx, p.Pool(), comment); err != nil {
		return nil, err
	}
	if p.SharedBootstrap != "" {
		// Made by kurnik init; the platform may not create storages.
		if err := c.Get(ctx, "/storage/"+p.SharedBootstrap, nil, nil); err != nil {
			return nil, fmt.Errorf("bootstrap storage %s: %w", p.SharedBootstrap, err)
		}
	} else if err := c.ensureBootstrapStorage(ctx, p, comment); err != nil {
		return nil, err
	}
	if p.ExistingBridge == "" {
		if err := c.ensureVnet(ctx, p, comment); err != nil {
			return nil, err
		}
	}
	st.Vnet = p.Vnet()
	_, st.Bridge = p.BridgePath()
	held, err := c.heldVMIDs(ctx, p.ControllerVMIDs)
	if err != nil {
		return nil, err
	}
	p.ControllerVMs = held
	if p.ComponentUsers {
		st.Tokens, st.NewTokens, err = c.ensureComponentTokens(ctx, p, want)
	} else {
		if err := c.ensure(ctx, "/access/users/"+p.User(), "/access/users", url.Values{paramUserID: {p.User()}, paramComment: {comment}}); err != nil {
			return nil, err
		}
		st.Tokens, st.NewTokens, err = c.ensureTokens(ctx, p, comment, want)
	}
	if err != nil {
		return st, err
	}
	for comp, list := range p.acls() {
		subjects := p.grantSubjects(st.Tokens[comp])
		if len(subjects) == 0 {
			continue
		}
		for _, a := range list {
			params := url.Values{paramPath: {a.path}, paramRoles: {a.role}, paramPropagate: {b2s(a.propagate)}}
			maps.Copy(params, subjects)
			if err := c.Put(ctx, "/access/acl", params, nil); err != nil {
				return st, fmt.Errorf("granting %s on %s to %s: %w", a.role, a.path, comp, err)
			}
		}
	}
	// After the grants, which it never touches: a removal that fails does
	// not hold back a grant.
	if err := c.removeStaleGrants(ctx, p, st.Tokens); err != nil {
		return st, err
	}
	return st, nil
}

// heldVMIDs tells which of ids hold a VM.
func (c *Client) heldVMIDs(ctx context.Context, ids []int) (map[int]bool, error) {
	held := map[int]bool{}
	if len(ids) == 0 {
		return held, nil
	}
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing VMs: %w", err)
	}
	for _, id := range ids {
		held[id] = vmOf(res, id) != nil
	}
	return held, nil
}

// grantSubjects are the ACL subject parameters for a component's live
// token names: its component users, or the tenant's user and its tokens.
func (p TenantPlan) grantSubjects(names []string) url.Values {
	if p.ComponentUsers {
		users := make([]string, 0, len(names))
		for _, n := range names {
			users = append(users, p.ComponentUser(n))
		}
		if len(users) == 0 {
			return nil
		}
		return url.Values{paramUsers: {strings.Join(users, ",")}}
	}
	ids := make([]string, 0, len(names))
	for _, n := range names {
		ids = append(ids, p.User()+"!"+n)
	}
	return url.Values{paramUsers: {p.User()}, paramTokens: {strings.Join(ids, ",")}}
}

// removeStaleGrants removes the grants of the tenant's user and tokens that
// the plan does not hold (staleGrants).
func (c *Client) removeStaleGrants(ctx context.Context, p TenantPlan, tokens map[string][]string) error {
	var entries []aclEntry
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return err
	}
	for _, e := range p.staleGrants(entries, tokens) {
		subject := paramUsers
		if e.Type == aclToken {
			subject = paramTokens
		}
		params := url.Values{paramPath: {e.Path}, paramRoles: {e.RoleID}, paramDelete: {"1"}, subject: {e.UGID}}
		if err := c.Put(ctx, "/access/acl", params, nil); err != nil {
			return fmt.Errorf("removing %s on %s from %s: %w", e.RoleID, e.Path, e.UGID, err)
		}
	}
	return nil
}

func b2s(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// ensure creates an object when a GET of getPath says it does not exist.
func (c *Client) ensure(ctx context.Context, getPath, createPath string, params url.Values) error {
	var obj map[string]any
	err := c.Get(ctx, getPath, nil, &obj)
	if err == nil {
		return nil
	}
	if !IsNotFound(err) {
		var raw []any
		if c.Get(ctx, getPath, nil, &raw) == nil {
			return nil
		}
		return err
	}
	return c.Post(ctx, createPath, params, nil)
}

func (c *Client) ensureRoles(ctx context.Context, prefix string) error {
	return c.ensureRoleSet(ctx, installationRoles(prefix))
}

// ensureRoleSet makes each role of want exist with exactly its privileges.
// The narrow platform token may not change roles (decision 0030, point 5):
// then a missing or different role is an error that says to run kurnik
// init again.
func (c *Client) ensureRoleSet(ctx context.Context, want map[string]string) error {
	var roles []struct {
		RoleID string `json:"roleid"`
		Privs  string `json:"privs"`
	}
	if err := c.Get(ctx, "/access/roles", nil, &roles); err != nil {
		return err
	}
	have := map[string]string{}
	for _, r := range roles {
		have[r.RoleID] = r.Privs
	}
	names := slices.Sorted(maps.Keys(want))
	for _, n := range names {
		privs, ok := have[n]
		var err error
		switch {
		case !ok:
			// Made meanwhile by kurnik init or the operator: corrected next time.
			if err = c.Post(ctx, "/access/roles", url.Values{"roleid": {n}, "privs": {want[n]}}, nil); isAlreadyExists(err) {
				err = nil
			}
		case samePrivs(privs, want[n]):
		default:
			err = c.Put(ctx, "/access/roles/"+n, url.Values{"privs": {want[n]}}, nil)
		}
		if IsForbidden(err) {
			return fmt.Errorf("role %s is missing or differs from what kurnik needs (%s), and the platform token "+
				"may not change roles: run kurnik init again: %w", n, want[n], err)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func samePrivs(a, b string) bool {
	x, y := splitList(a), splitList(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func (c *Client) ensureBootstrapStorage(ctx context.Context, p TenantPlan, comment string) error {
	params := url.Values{
		paramStorage: {p.BootstrapStorage()}, paramType: {"dir"},
		// The tenant's pool name before decision 0030: a directory, kept
		// so an existing storage entry does not change.
		"path":       {strings.TrimRight(p.BootstrapDir, "/") + "/" + p.LegacyPool()},
		paramContent: {contentISO}, "mkdir": {"1"}, "create-base-path": {"1"},
	}
	if len(p.Nodes) > 0 {
		params.Set("nodes", strings.Join(p.Nodes, ","))
	}
	_ = comment
	return c.ensure(ctx, "/storage/"+p.BootstrapStorage(), "/storage", params)
}

func (c *Client) ensureVnet(ctx context.Context, p TenantPlan, comment string) error {
	v := p.Vnet()
	changed := false
	var cur map[string]any
	if err := c.Get(ctx, "/cluster/sdn/vnets/"+v, url.Values{"pending": {"1"}}, &cur); err != nil {
		if !IsNotFound(err) {
			return err
		}
		if err := c.Post(ctx, "/cluster/sdn/vnets", url.Values{"vnet": {v}, "zone": {p.Zone}, "alias": {aliasOf(comment)}}, nil); err != nil {
			return err
		}
		changed = true
	} else if z, _ := cur["zone"].(string); z != p.Zone {
		return fmt.Errorf("vnet %s exists in zone %q, not %q: not this installation's", v, z, p.Zone)
	} else if a, _ := cur["alias"].(string); a != aliasOf(comment) {
		// The ID is a short hash of the tenant's name: two tenants can
		// collide. The alias names the owner, so a mismatch is someone else's.
		return fmt.Errorf("vnet %s belongs to %q, not to this tenant; rename the tenant", v, a)
	}
	var subnets []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/vnets/"+v+"/subnets", nil, &subnets); err != nil && !IsNotFound(err) {
		return err
	}
	if len(subnets) == 0 {
		params := url.Values{paramType: {"subnet"}, "subnet": {p.SubnetCIDR}, "gateway": {p.Gateway}}
		if p.SNAT {
			params.Set("snat", "1")
		}
		if err := c.Post(ctx, "/cluster/sdn/vnets/"+v+"/subnets", params, nil); err != nil {
			return err
		}
		changed = true
	}
	if changed || cur["state"] != nil {
		return c.ApplySDN(ctx)
	}
	return nil
}

func aliasOf(comment string) string {
	a := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, comment)
	if len(a) > 64 {
		a = a[:64]
	}
	return a
}

// ErrForeignPending is returned when someone else's SDN change is pending.
var ErrForeignPending = errors.New("SDN changes of someone else are pending; kurnik does not apply them")

// ApplySDN applies the SDN configuration, but only when every pending change
// is in kurnik's zone or vnets: applying would otherwise roll out someone
// else's unfinished work.
func (c *Client) ApplySDN(ctx context.Context) error {
	foreign, err := c.ForeignPendingSDN(ctx)
	if err != nil {
		return err
	}
	if len(foreign) > 0 {
		return fmt.Errorf("%w: %s", ErrForeignPending, strings.Join(foreign, ", "))
	}
	var upid string
	if err := c.Put(ctx, "/cluster/sdn", nil, &upid); err != nil {
		return err
	}
	if upid != "" {
		return c.WaitTask(ctx, upid)
	}
	return nil
}

// ForeignPendingSDN lists pending SDN changes outside the guard's zone and vnets.
func (c *Client) ForeignPendingSDN(ctx context.Context) ([]string, error) {
	var out []string
	pending := url.Values{"pending": {"1"}}
	var zones []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/zones", pending, &zones); err != nil {
		return nil, err
	}
	for _, z := range zones {
		if z["state"] != nil && z["zone"] != c.Guard.Zone {
			out = append(out, fmt.Sprintf("zone %v (%v)", z["zone"], z["state"]))
		}
	}
	var vnets []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/vnets", pending, &vnets); err != nil {
		return nil, err
	}
	for _, v := range vnets {
		name, _ := v["vnet"].(string)
		if c.Guard.ownVnet(name) {
			continue
		}
		if v["state"] != nil {
			out = append(out, fmt.Sprintf("vnet %s (%v)", name, v["state"]))
		}
		var subnets []map[string]any
		if err := c.Get(ctx, "/cluster/sdn/vnets/"+name+"/subnets", pending, &subnets); err != nil {
			return nil, err
		}
		for _, s := range subnets {
			if s["state"] != nil {
				out = append(out, fmt.Sprintf("subnet %v of %s (%v)", s["subnet"], name, s["state"]))
			}
		}
	}
	var ctrls []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/controllers", pending, &ctrls); err == nil {
		for _, x := range ctrls {
			if x["state"] != nil {
				out = append(out, fmt.Sprintf("controller %v (%v)", x["controller"], x["state"]))
			}
		}
	}
	return out, nil
}

// deleteTenantUsers deletes the tenant's one user, or its component users
// and no other user. Deleting a user removes its tokens and ACLs.
func (c *Client) deleteTenantUsers(ctx context.Context, p TenantPlan) error {
	if !p.ComponentUsers {
		return c.deleteIfExists(ctx, "/access/users/"+p.User())
	}
	names, err := c.componentUsers(ctx, p)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := c.deleteIfExists(ctx, "/access/users/"+p.ComponentUser(n)); err != nil {
			return err
		}
	}
	return nil
}

// ErrPoolNotEmpty is returned when a tenant still has VMs on Proxmox.
var ErrPoolNotEmpty = errors.New("the tenant's pool still holds VMs")

// DeleteTenant removes everything EnsureTenant made. It refuses while the
// pool holds a VM. Volumes are not deleted here: they belong to the volume
// life cycle (API contract, section 8).
func (c *Client) DeleteTenant(ctx context.Context, p TenantPlan) error {
	vms, err := c.PoolVMs(ctx, p.Pool())
	if err != nil && !IsNotFound(err) {
		return err
	}
	if len(vms) > 0 {
		return fmt.Errorf("%w: %v", ErrPoolNotEmpty, vms)
	}
	// Bootstrap ISOs left behind (CAPMOX removes its own; check anyway).
	if err := c.deleteStorageContent(ctx, p); err != nil {
		return err
	}
	if p.SharedBootstrap != "" {
		// Emptied above; it goes back to the installation's free ones.
	} else if err := c.deleteIfExists(ctx, "/storage/"+p.BootstrapStorage()); err != nil {
		return err
	}
	if err := c.deleteTenantUsers(ctx, p); err != nil {
		return err
	}
	if p.SharedBootstrap != "" {
		// A grant the tenant's token made there for someone else would
		// show the next tenant's join secrets.
		if err := c.resetBootstrapACLs(ctx, p.Prefix, p.SharedBootstrap); err != nil {
			return err
		}
	}
	if err := c.deletePool(ctx, p.Pool()); err != nil {
		return err
	}
	if p.ExistingBridge == "" {
		v := p.Vnet()
		var subnets []struct {
			Subnet string `json:"subnet"`
		}
		if err := c.Get(ctx, "/cluster/sdn/vnets/"+v+"/subnets", nil, &subnets); err == nil {
			for _, s := range subnets {
				if err := c.deleteIfExists(ctx, "/cluster/sdn/vnets/"+v+"/subnets/"+s.Subnet); err != nil {
					return err
				}
			}
		}
		existed := true
		if err := c.Delete(ctx, "/cluster/sdn/vnets/"+v, nil, nil); err != nil {
			if !IsNotFound(err) {
				return err
			}
			existed = false
		}
		if existed {
			return c.ApplySDN(ctx)
		}
	}
	return nil
}

func (c *Client) deleteIfExists(ctx context.Context, path string) error {
	if err := c.Delete(ctx, path, nil, nil); err != nil && !IsNotFound(err) {
		return err
	}
	return nil
}

func (c *Client) deleteStorageContent(ctx context.Context, p TenantPlan) error {
	var nodes []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err := c.Get(ctx, pathNodes, nil, &nodes); err != nil {
		return err
	}
	for _, n := range nodes {
		if len(p.Nodes) > 0 && !slices.Contains(p.Nodes, n.Node) || n.Status != nodeOnline {
			continue
		}
		var content []struct {
			VolID string `json:"volid"`
		}
		err := c.Get(ctx, "/nodes/"+n.Node+"/storage/"+p.BootstrapStorage()+"/content", nil, &content)
		if err != nil {
			if IsNotFound(err) {
				continue
			}
			return err
		}
		for _, v := range content {
			if err := c.deleteIfExists(ctx, "/nodes/"+n.Node+"/storage/"+p.BootstrapStorage()+"/content/"+url.PathEscape(v.VolID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Version returns the Proxmox release and the cluster name.
func (c *Client) Version(ctx context.Context) (release, cluster string, nodes []string, err error) {
	var v struct {
		Release string `json:"release"`
		Version string `json:"version"`
	}
	if err = c.Get(ctx, "/version", nil, &v); err != nil {
		return
	}
	var status []struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		Online int    `json:"online"`
	}
	if err = c.Get(ctx, "/cluster/status", nil, &status); err != nil {
		return
	}
	for _, s := range status {
		switch s.Type {
		case "cluster":
			cluster = s.Name
		case resourceNode:
			nodes = append(nodes, s.Name)
		}
	}
	slices.Sort(nodes)
	return v.Version, cluster, nodes, nil
}

// Grant is one ACL entry: a role on a path for a user, token or group.
type Grant struct {
	Path, Role, Subject string
}

func (g Grant) String() string { return g.Role + " on " + g.Path + " for " + g.Subject }

// foreignGrants returns the entries on the tenant's own paths, its pool,
// its bootstrap storage and its VMs (vms), that the plan does not make. The
// CAPMOX token may set ACLs there: Proxmox lets VM.Allocate and
// Datastore.Allocate stand in for Permissions.Modify on such a path, for any
// subject, so a leaked token could let another tenant into its VMs
// (contract "Proxmox privileges per component", section 7, point 10).
func (p TenantPlan) foreignGrants(entries []aclEntry, vms []int) []aclEntry {
	own := map[string]bool{"/pool/" + p.Pool(): true, "/storage/" + p.BootstrapStorage(): true}
	for _, id := range vms {
		own[fmt.Sprintf("/vms/%d", id)] = true
	}
	var out []aclEntry
	for _, e := range entries {
		// Any of the tenant's tokens (a rotation's too) with a grant the
		// plan makes for its component is kurnik's.
		// Both schemes' subjects count, whichever the plan has: the names
		// cannot be another tenant's, and a plan built from a status that
		// lost the tenant's user must not take its grants away.
		// The platform user's own grant on a bootstrap storage, which
		// kurnik init made (decision 0030), is kurnik's too.
		if e.Type == aclUser && e.UGID == PlatformUser(p.Prefix) && e.Path == "/storage/"+p.SharedBootstrap &&
			e.RoleID == roleDatastoreAdmin {
			continue
		}
		comp := p.componentUserOf(e.Type, e.UGID)
		if comp == "" {
			comp = p.legacySubjectOf(e.Type, e.UGID)
		}
		if own[e.Path] && (comp == "" || !p.planned(comp, e.Path, e.RoleID)) {
			out = append(out, e)
		}
	}
	return out
}

// RemoveForeignGrants removes every grant on the tenant's pool, bootstrap
// storage and VMs that kurnik did not make (foreignGrants), and returns
// what it removed. It tries every grant: one it cannot remove, such as one
// on a VM the token put into the pool with a VMID outside the
// installation's range, does not shield the others. The error names each
// grant left.
func (c *Client) RemoveForeignGrants(ctx context.Context, p TenantPlan) ([]Grant, error) {
	vms, err := c.PoolVMs(ctx, p.Pool())
	if err != nil {
		if IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var entries []aclEntry
	if err := c.Get(ctx, "/access/acl", nil, &entries); err != nil {
		return nil, err
	}
	var removed []Grant
	var errs []error
	for _, e := range p.foreignGrants(entries, vms) {
		subject := map[string]string{aclToken: paramTokens, "group": paramGroups}[e.Type]
		if subject == "" {
			subject = paramUsers
		}
		params := url.Values{paramPath: {e.Path}, paramRoles: {e.RoleID}, paramDelete: {"1"}, subject: {e.UGID}}
		if err := c.Put(ctx, "/access/acl", params, nil); err != nil {
			if IsForbidden(err) {
				// The narrow platform token removes only roles whose every
				// privilege it holds (decision 0030).
				err = fmt.Errorf("%w; the platform token may not remove this role, so a Proxmox administrator "+
					"must remove the grant", err)
			}
			errs = append(errs, fmt.Errorf("%s on %s for %s: %w", e.RoleID, e.Path, e.UGID, err))
			continue
		}
		removed = append(removed, Grant{Path: e.Path, Role: e.RoleID, Subject: e.UGID})
	}
	return removed, errors.Join(errs...)
}
