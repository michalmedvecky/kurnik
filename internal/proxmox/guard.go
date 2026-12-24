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
	"fmt"
	"net/http"
	"net/url"
	urlpath "path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Guard decides whether a change request may reach Proxmox. kurnik shares a
// Proxmox cluster with whatever else runs there, so the operator refuses, in
// its own code, any change to an object that is not marked as this
// installation's (conventions, section 4): names that carry the installation
// prefix, VMIDs inside the installation's range, vnets in its zone.
//
// The guard is the only fence around the platform token, which holds
// Administrator on / in 0.2 (contract "Proxmox privileges per component",
// section 3.4): Proxmox itself refuses that token nothing. The guard is a
// safety net against kurnik's own bugs, not a privilege boundary: whoever
// holds the token's secret goes around it.
type Guard struct {
	// Prefix that every pool, user, role and storage entry of the installation
	// starts with: "kurnik-<installation ID>-".
	Prefix string
	// VnetPrefix starts every vnet of the installation (vnet IDs have at most
	// eight characters, too few for Prefix).
	VnetPrefix string
	// Zone is the SDN zone tenant vnets are created in.
	Zone string
	// VMIDMin and VMIDMax bound the VMIDs the installation may touch.
	VMIDMin, VMIDMax int
	// SharedStorage are storage IDs the operator may grant (ACLs only).
	SharedStorage []string
	// BootstrapOwners maps each of the installation's bootstrap storages
	// kurnik-<ID>-bs-<n> that a tenant holds to that tenant's name
	// (decision 0030, point 7): only that tenant's subjects may be granted
	// it.
	BootstrapOwners map[string]string
	// Install is set only by kurnik init, which runs with an administrator
	// credential: it may grant the platform user its ACLs (PlatformScope)
	// and take others from it. The operator's guard never sets it.
	Install bool
	// TemplatePool is the pool of node image templates (ACLs only).
	TemplatePool string
	// Bridges the operator may grant use of (ACLs only), e.g. "localnetwork/vmbr0".
	Bridges []string
	// TemplateVMID, when set, switches the guard to what `kurnik image`
	// needs and nothing else (whyImage): create TemplatePool, upload a file
	// named with Prefix to a SharedStorage and delete it again, create this
	// VMID in TemplatePool, tag it, close its firewall and make it a template.
	TemplateVMID int
	// ApplianceVMID, when set, switches the guard to what `kurnik setup`
	// needs and nothing else: the tags and notes of the appliance's own VM.
	ApplianceVMID int
}

// RefusedError is returned for a request the guard does not allow.
type RefusedError struct{ Method, Path, Why string }

func (e *RefusedError) Error() string {
	return fmt.Sprintf("refused by the kurnik guard: %s %s: %s", e.Method, e.Path, e.Why)
}

const (
	pathNodes          = "/nodes"
	paramUsers         = "users"
	paramRoles         = "roles"
	paramTokens        = "tokens"
	paramPath          = "path"
	paramDelete        = "delete"
	paramGroupID       = "groupid"
	paramUserID        = "userid"
	paramComment       = "comment"
	paramPoolID        = "poolid"
	paramStorage       = "storage"
	contentImport      = "import"
	contentISO         = "iso"
	paramPrivsep       = "privsep"
	paramPropagate     = "propagate"
	paramContent       = "content"
	nodeOnline         = "online"
	roleDatastoreAdmin = "PVEDatastoreAdmin"
	paramType          = "type"
	paramTags          = "tags"
	paramDescription   = "description"
	paramGroups        = "groups"
)

var (
	reQemu    = regexp.MustCompile(`^/nodes/[a-z0-9-]+/qemu(?:/(\d+)(?:/.*)?)?$`)
	rePool    = regexp.MustCompile(`^/pools(?:/([^/]+))?$`)
	reAccess  = regexp.MustCompile(`^/access/(users|groups|roles)(?:/([^/]+))?(?:/token/([^/]+))?$`)
	reStorage = regexp.MustCompile(`^/storage(?:/([^/]+))?$`)
	reVnet    = regexp.MustCompile(`^/cluster/sdn/vnets(?:/([^/]+))?(?:/(subnets|firewall)(?:/.*)?)?$`)
	reUpload  = regexp.MustCompile(`^/nodes/[a-z0-9-]+/storage/([a-z0-9._-]+)/upload$`)
	reContent = regexp.MustCompile(`^/nodes/[a-z0-9-]+/storage/([a-z0-9._-]+)/content(?:/(.+))?$`)
	reVolVMID = regexp.MustCompile(`(?:^|[:/])(?:vm|base)-(\d+)-|user-data-(\d+)\.iso$`)
	reFwGroup = regexp.MustCompile(`^/cluster/firewall/(groups|ipset)(?:/([^/]+)(?:/.+)?)?$`)
	reSubject = regexp.MustCompile(`^([a-z0-9-]+(?:_[a-z0-9-]+)?)(@[a-z0-9]+)?(![a-z0-9-]+)?$`)
)

// Check returns nil when the change may go ahead.
func (g *Guard) Check(method, path string, params url.Values) error {
	if method == http.MethodGet {
		return nil
	}
	if why := g.why(method, strings.TrimRight(path, "/"), params); why != "" {
		return &RefusedError{Method: method, Path: path, Why: why}
	}
	return nil
}

func (g *Guard) ownName(n string) bool { return g.Prefix != "" && strings.HasPrefix(n, g.Prefix) }

// installGroup tells whether grp is one of the installation's groups: a
// component group, or the group of a storage the environment lists.
func (g *Guard) installGroup(grp string) bool {
	for _, c := range Components {
		if g.Prefix != "" && grp == ComponentGroup(g.Prefix, c) {
			return true
		}
	}
	return g.storageOfGroup(grp) != ""
}

// storageOfGroup returns the listed storage whose group grp is, or "".
func (g *Guard) storageOfGroup(grp string) string {
	if g.Prefix == "" {
		return ""
	}
	for _, s := range g.SharedStorage {
		if grp == StorageGroup(g.Prefix, s) {
			return s
		}
	}
	return ""
}

// ownPool tells whether pool is the installation's: its parent pool
// kurnik-<ID>, a pool nested under it, or a flat pool named with Prefix
// (tenants made before decision 0030).
func (g *Guard) ownPool(pool string) bool {
	if g.ownName(pool) {
		return true
	}
	parent := ParentPool(g.Prefix)
	return g.Prefix != "" && (pool == parent || strings.HasPrefix(pool, parent+"/"))
}

// reservedTemplates is the sub-pool decision 0030 plans for node images.
const reservedTemplates = "templates"

// tenantOfPool returns the subject name (kurnik-<ID>-<tenant>) of a
// tenant's pool, flat or nested one level under the parent pool; ok is
// false for any other pool, such as the parent pool itself, the template or
// volume owners pool, or a pool nested deeper.
func (g *Guard) tenantOfPool(pool string) (tenant string, ok bool) {
	if rest, nested := strings.CutPrefix(pool, ParentPool(g.Prefix)+"/"); nested {
		if rest == "" || strings.Contains(rest, "/") || rest == volumeOwners || rest == reservedTemplates || strings.Contains(rest, "_") || !reSubject.MatchString(g.Prefix+rest) {
			return "", false
		}
		return g.Prefix + rest, true
	}
	if g.ownName(pool) && !strings.Contains(pool, "_") && reSubject.MatchString(pool) {
		return pool, true
	}
	return "", false
}

// whyPoolMembers refuses adding or moving into a pool any VM outside the
// installation's VMIDs, and any storage: with allow-move, Proxmox takes a
// VM out of whatever pool it was in, and the pool's grants then reach it.
func (g *Guard) whyPoolMembers(params url.Values) string {
	for _, k := range []string{paramPoolID, "vms", paramStorage} {
		if len(params[k]) > 1 {
			return fmt.Sprintf("pool change with %d values of %q", len(params[k]), k)
		}
	}
	if params.Get(paramStorage) != "" {
		return "kurnik puts no storage into a pool"
	}
	for _, id := range splitList(params.Get("vms")) {
		if !g.ownVMID(id) {
			return fmt.Sprintf("VM %s is outside VMIDs %d-%d", id, g.VMIDMin, g.VMIDMax)
		}
	}
	return ""
}

func (g *Guard) isTenantPool(pool string) bool {
	_, ok := g.tenantOfPool(pool)
	return ok
}

func (g *Guard) ownVMID(s string) bool {
	id, err := strconv.Atoi(s)
	return err == nil && id >= g.VMIDMin && id <= g.VMIDMax && g.VMIDMax > 0
}

func (g *Guard) ownVnet(v string) bool {
	return g.VnetPrefix != "" && strings.HasPrefix(v, g.VnetPrefix) && len(v) <= 8
}

func (g *Guard) whyQemu(id string, params url.Values) string {
	if id == "" {
		id = params.Get("vmid")
	}
	if !g.ownVMID(id) {
		return fmt.Sprintf("VMID %q is outside %d-%d", id, g.VMIDMin, g.VMIDMax)
	}
	if n := params.Get("newid"); n != "" && !g.ownVMID(n) {
		return fmt.Sprintf("new VMID %q is outside %d-%d", n, g.VMIDMin, g.VMIDMax)
	}
	if pool := params.Get("pool"); pool != "" && !g.ownPool(pool) {
		return fmt.Sprintf("pool %q is not this installation's", pool)
	}
	// An unused disk is how a placeholder frees a volume: only one owned by
	// the VM itself, so kurnik never frees another VM's disk this way.
	for k, vs := range params {
		if !strings.HasPrefix(k, "unused") {
			continue
		}
		for _, v := range vs {
			if owner, ok := VolumeOwner(v); !ok || strconv.Itoa(owner) != id {
				return fmt.Sprintf("%s %q is not a volume of VM %s", k, v, id)
			}
		}
	}
	return g.whyFwRule(params)
}

// whyFwRule refuses a firewall request that renames an object to or from a
// name that is not the installation's, or a rule that refers to a security
// group, ipset or alias of someone else.
func (g *Guard) whyFwRule(params url.Values) string {
	if r := params.Get("rename"); r != "" && !g.ownName(r) {
		return fmt.Sprintf("renaming %q is not this installation's to do", r)
	}
	switch a := params.Get("action"); {
	case a == "" || a == policyAccept || a == policyDrop || a == "REJECT":
	case !g.ownName(a):
		return fmt.Sprintf("security group %q is not this installation's", a)
	}
	for _, k := range []string{"source", "dest"} {
		v := params.Get(k)
		if v == "" || strings.ContainsAny(v[:1], "0123456789") || strings.Contains(v, ":") && !strings.HasPrefix(v, "+") {
			continue // addresses
		}
		name := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(v, "+"), "dc/"), "guest/")
		if !g.ownName(name) {
			return fmt.Sprintf("ipset or alias %q is not this installation's", v)
		}
	}
	return ""
}

func (g *Guard) whyVnet(v string, params url.Values) string {
	if v == "" {
		v = params.Get("vnet")
	}
	if !g.ownVnet(v) {
		return fmt.Sprintf("vnet %q is not this installation's", v)
	}
	if z := params.Get("zone"); z != "" && z != g.Zone {
		return fmt.Sprintf("zone %q is not %q", z, g.Zone)
	}
	return ""
}

func (g *Guard) why(method, p string, params url.Values) string {
	if u, err := url.PathUnescape(p); err != nil || urlpath.Clean(u) != u || strings.Contains(u, "/./") {
		return "the path is not in its plain form"
	}
	if g.TemplateVMID > 0 {
		return g.whyImage(method, p, params)
	}
	if g.ApplianceVMID > 0 {
		return g.whyAppliance(method, p, params)
	}
	if m := reQemu.FindStringSubmatch(p); m != nil {
		return g.whyQemu(m[1], params)
	}
	if m := rePool.FindStringSubmatch(p); m != nil {
		id := m[1]
		if id == "" {
			id = params.Get(paramPoolID)
		}
		if !g.ownPool(id) {
			return fmt.Sprintf("pool %q is not this installation's", id)
		}
		return g.whyPoolMembers(params)
	}
	if m := reAccess.FindStringSubmatch(p); m != nil {
		name := m[2]
		if name == "" {
			name = params.Get(map[string]string{paramUsers: "userid", paramGroups: paramGroupID, "roles": "roleid"}[m[1]])
		}
		if !g.ownName(name) {
			return fmt.Sprintf("%s %q is not this installation's", strings.TrimSuffix(m[1], "s"), name)
		}
		if m[1] == paramUsers && !strings.HasSuffix(name, "@pve") {
			return fmt.Sprintf("user %q is not in the pve realm", name)
		}
		// Group membership carries grants: only the installation's groups.
		for _, grp := range splitList(params.Get(paramGroups)) {
			if !g.installGroup(grp) {
				return fmt.Sprintf("group %q is neither a component group of this installation "+
					"nor the group of a storage the environment lists", grp)
			}
		}
		return ""
	}
	if p == "/access/acl" {
		return g.whyACL(params)
	}
	if m := reStorage.FindStringSubmatch(p); m != nil {
		id := m[1]
		if id == "" {
			id = params.Get(paramStorage)
		}
		if !g.ownName(id) {
			return fmt.Sprintf("storage %q is not this installation's", id)
		}
		return ""
	}
	if m := reVnet.FindStringSubmatch(p); m != nil {
		return g.whyVnet(m[1], params)
	}
	if m := reFwGroup.FindStringSubmatch(p); m != nil {
		name := m[2]
		if name == "" {
			name = params.Get(map[string]string{paramGroups: ruleGroup, "ipset": paramName}[m[1]])
		}
		if !g.ownName(name) {
			return fmt.Sprintf("firewall %s %q is not this installation's", m[1], name)
		}
		return g.whyFwRule(params)
	}
	if p == "/cluster/sdn" && method == http.MethodPut {
		// Applying the SDN configuration: the caller checks first that no
		// change of anyone else is pending (ApplySDN).
		return ""
	}
	if why, ok := g.whyStorageFile(method, p, params); ok {
		return why
	}
	return "this kind of change is not on the guard's allow list"
}

// whyStorageFile decides uploads and volume changes; ok is false for any
// other path.
func (g *Guard) whyStorageFile(method, p string, params url.Values) (why string, ok bool) {
	if m := reUpload.FindStringSubmatch(p); m != nil {
		if !slices.Contains(g.SharedStorage, m[1]) {
			return fmt.Sprintf("storage %q is not one to upload to", m[1]), true
		}
		if f := params.Get("filename"); !g.ownName(f) {
			return fmt.Sprintf("file %q is not this installation's", f), true
		}
		if c := params.Get(paramContent); c != contentImport && c != contentISO {
			return fmt.Sprintf("content %q is not an image", c), true
		}
		return "", true
	}
	if m := reContent.FindStringSubmatch(p); m != nil {
		if !g.ownName(m[1]) && !slices.Contains(g.SharedStorage, m[1]) {
			return fmt.Sprintf("storage %q is neither this installation's nor one of the environment's", m[1]), true
		}
		vol, _ := url.PathUnescape(m[2])
		if vol == "" {
			vol = params.Get("filename")
		}
		base := vol[strings.LastIndex(vol, "/")+1:]
		if g.ownName(strings.TrimPrefix(base, m[1]+":")) {
			return "", true
		}
		// A bootstrap storage is the installation's as a whole: whatever a
		// tenant's token put there goes before it is given to another.
		if method == http.MethodDelete && sharedBootstrapNumber(g.Prefix, m[1]) > 0 && strings.HasPrefix(vol, m[1]+":") &&
			!strings.Contains(vol, "..") {
			return "", true
		}
		if v := reVolVMID.FindStringSubmatch(vol); v != nil && (g.ownVMID(v[1]) || g.ownVMID(v[2])) {
			return "", true
		}
		return fmt.Sprintf("volume %q is not this installation's", vol), true
	}
	return "", false
}

// whyAppliance allows `kurnik setup` to set the tags and notes of the
// appliance's own VM and refuses everything else.
func (g *Guard) whyAppliance(method, p string, params url.Values) string {
	vm := regexp.MustCompile(`^/nodes/[a-z0-9-]+/qemu/` + strconv.Itoa(g.ApplianceVMID) + `/config$`)
	if method != http.MethodPut || !vm.MatchString(p) || len(params) == 0 {
		return fmt.Sprintf("only the tags and notes of VMID %d may change", g.ApplianceVMID)
	}
	for k := range params {
		if k != paramTags && k != paramDescription {
			return fmt.Sprintf("only the tags and notes of VMID %d may change, not %s", g.ApplianceVMID, k)
		}
	}
	return ""
}

// whyImage allows the few changes `kurnik image import` makes and refuses
// everything else, whatever the names.
func (g *Guard) whyImage(method, p string, params url.Values) string {
	vmid := strconv.Itoa(g.TemplateVMID)
	vm := regexp.MustCompile(`^/nodes/[a-z0-9-]+/qemu/` + vmid + `(/config|/template|/firewall/options)$`)
	switch {
	case method == http.MethodPost && p == "/pools":
		if params.Get(paramPoolID) != g.TemplatePool {
			return fmt.Sprintf("only pool %q may be created", g.TemplatePool)
		}
		return ""
	case method == http.MethodPost && reQemu.MatchString(p) && strings.HasSuffix(p, "/qemu"):
		switch {
		case params.Get("vmid") != vmid:
			return fmt.Sprintf("only VMID %s may be created", vmid)
		case params.Get("pool") != g.TemplatePool:
			return fmt.Sprintf("VMID %s goes into pool %q", vmid, g.TemplatePool)
		case params.Has("archive") || params.Has("force"):
			return "a restore over a VM is not allowed"
		}
		return ""
	case vm.MatchString(p):
		m := vm.FindStringSubmatch(p)
		if m[1] == "/template" && method == http.MethodPost {
			return ""
		}
		if m[1] == "/config" && method == http.MethodPut && len(params) == 1 && params.Has(paramTags) {
			return ""
		}
		if m[1] == "/firewall/options" && method == http.MethodPut && len(params) == 2 &&
			params.Get("enable") == "1" && params.Get("policy_in") == "DROP" {
			return ""
		}
		return fmt.Sprintf("only tags, a closed firewall and the template flag may change on VMID %s", vmid)
	case method == http.MethodPost && reUpload.MatchString(p),
		method == http.MethodDelete && reContent.MatchString(p):
		why, _ := g.whyStorageFile(method, p, params)
		if m := reContent.FindStringSubmatch(p); why == "" && m != nil {
			vol, _ := url.PathUnescape(m[2])
			if !strings.HasPrefix(vol, m[1]+":import/"+g.Prefix) {
				why = fmt.Sprintf("only the uploaded image may be deleted, not %q", vol)
			}
		}
		return why
	}
	return "kurnik image makes no change of this kind"
}

func (g *Guard) whyACL(params url.Values) string {
	if why := repeatedACLParam(params); why != "" {
		return why
	}
	if len(params[paramDelete]) == 1 && params.Get(paramDelete) == "1" && g.tenantPaths(params.Get(paramPath)) {
		// Taking any subject's grant away from a tenant's own pool,
		// bootstrap storage or VM: what kurnik did not grant there
		// (RemoveForeignGrants).
		return whyNoSubject(params)
	}
	if g.platformSubject(params) {
		return g.whyPlatformACL(params)
	}
	var owners []string // subject names without realm or token, e.g. kurnik-<ID>-team-a
	for _, k := range []string{paramUsers, paramTokens, paramGroups} {
		for _, s := range splitList(params.Get(k)) {
			if k == paramGroups {
				// A storage's group (its storage ID may hold "_" or ".")
				// is granted on that storage only.
				if storage := g.storageOfGroup(s); storage != "" {
					if params.Get(paramPath) != "/storage/"+storage {
						return fmt.Sprintf("group %q is granted only on /storage/%s", s, storage)
					}
					owners = append(owners, s)
					continue
				}
			}
			m := reSubject.FindStringSubmatch(s)
			if m == nil || !g.ownName(m[1]) {
				return fmt.Sprintf("ACL subject %q is not this installation's", s)
			}
			// A component user's token has its user's rights and no grant of
			// its own (decision 0030, point 6).
			if k != paramUsers && strings.Contains(m[1], "_") {
				return fmt.Sprintf("ACL subject %q: grants go to a component user, not to its token or a group", s)
			}
			owners = append(owners, m[1])
		}
	}
	if len(owners) == 0 {
		return "ACL change without a subject"
	}
	if len(params[paramDelete]) == 1 && params.Get(paramDelete) == "1" {
		// Taking a grant away from this installation's own subjects only
		// narrows them, on any path: a storage the environment no longer
		// lists, a template pool that changed.
		return ""
	}
	roles := splitList(params.Get(paramRoles))
	if len(roles) == 0 {
		return "ACL change without a role"
	}
	for _, path := range splitList(params.Get(paramPath)) {
		allowed, tenant, why := g.grantable(path)
		if why != "" {
			return why
		}
		for _, o := range owners {
			if tenant != "" && !ofTenant(o, tenant) {
				return fmt.Sprintf("%s belongs to %q, not to subject %q", path, tenant, o)
			}
		}
		for _, r := range roles {
			if !slices.Contains(allowed, r) {
				return fmt.Sprintf("role %q may not be granted on %s; allowed there: %s", r, path, strings.Join(allowed, ", "))
			}
		}
	}
	return ""
}

// grantable returns the roles the operator may grant on path, which are the
// roles of the tenant plan (contract "Proxmox privileges per component",
// section 3): a bug that asked for a wider role, such as Administrator on a
// shared storage, is refused. When the path is one tenant's own (its pool or
// its bootstrap storage), tenant is that tenant's subject name, and only that
// subject may be granted there. A name that is both shared (the template
// pool, a listed storage) and prefixed is treated as shared. why is set when
// the path itself is not one the operator may grant on.
func (g *Guard) grantable(path string) (roles []string, tenant, why string) {
	pre := g.Prefix
	switch {
	case g.Prefix == "":
		return nil, "", "the guard has no installation prefix"
	case path == "/" || path == pathNodes:
		return []string{AuditRole(pre)}, "", ""
	case strings.HasPrefix(path, "/pool/"):
		pool := strings.TrimPrefix(path, "/pool/")
		switch {
		case pool != "" && pool == g.TemplatePool:
			return []string{"PVETemplateUser"}, "", ""
		}
		if tenant, ok := g.tenantOfPool(pool); ok {
			return []string{CAPMOXVMRole(pre), pre + "csi-vm", pre + "ccm-vm"}, tenant, ""
		}
		return nil, "", fmt.Sprintf("ACL on pool %q, which is not this installation's", pool)
	case strings.HasPrefix(path, "/storage/"):
		s := strings.TrimPrefix(path, "/storage/")
		switch {
		case slices.Contains(g.SharedStorage, s):
			return []string{pre + "space"}, "", ""
		case sharedBootstrapNumber(pre, s) > 0:
			owner, ok := g.BootstrapOwners[s]
			if !ok {
				return nil, "", fmt.Sprintf("ACL on bootstrap storage %q, which no tenant holds", s)
			}
			return []string{roleDatastoreAdmin}, pre + owner, ""
		case g.ownName(s) && strings.HasSuffix(s, "-bs") && !strings.Contains(s, "_"):
			// A tenant's own bootstrap storage.
			return []string{roleDatastoreAdmin}, strings.TrimSuffix(s, "-bs"), ""
		}
		return nil, "", fmt.Sprintf("ACL on storage %q, which the environment does not list", s)
	case strings.HasPrefix(path, "/vms/"):
		if !g.ownVMID(strings.TrimPrefix(path, "/vms/")) {
			return nil, "", fmt.Sprintf("ACL on %s, which is outside VMIDs %d-%d", path, g.VMIDMin, g.VMIDMax)
		}
		return []string{pre + "csi-vm"}, "", ""
	case strings.HasPrefix(path, "/sdn/zones/"):
		rest := strings.TrimPrefix(path, "/sdn/zones/")
		zone, vnet, _ := strings.Cut(rest, "/")
		if !slices.Contains(g.Bridges, rest) && (zone != g.Zone || !g.ownVnet(vnet)) {
			return nil, "", fmt.Sprintf("ACL on %s, which is not a vnet of this installation", path)
		}
		return []string{"PVESDNUser"}, "", ""
	}
	return nil, "", fmt.Sprintf("ACL on path %q is not allowed", path)
}

// tenantPaths tells whether every path of the list is one only a tenant of
// this installation has: its pool, its bootstrap storage or a VM of the
// installation's range. Not the template pool or a shared storage.
func (g *Guard) tenantPaths(list string) bool {
	paths := splitList(list)
	for _, path := range paths {
		pool, isPool := strings.CutPrefix(path, "/pool/")
		storage, isStorage := strings.CutPrefix(path, "/storage/")
		vm, isVM := strings.CutPrefix(path, "/vms/")
		switch {
		case g.Prefix == "":
			return false
		case isPool && pool != g.TemplatePool && g.isTenantPool(pool):
		case isStorage && g.ownName(storage) && strings.HasSuffix(storage, "-bs") && !strings.Contains(storage, "/") &&
			!slices.Contains(g.SharedStorage, storage):
		case isStorage && sharedBootstrapNumber(g.Prefix, storage) > 0 && !slices.Contains(g.SharedStorage, storage):
		case isVM && g.ownVMID(vm):
		default:
			return false
		}
	}
	return len(paths) > 0
}

// ofTenant tells whether subject name o (no realm, no token) is tenant's:
// its user, or one of its component users <tenant>_<token name> (decision
// 0030, point 6).
func ofTenant(o, tenant string) bool {
	if o == tenant {
		return true
	}
	name, ok := strings.CutPrefix(o, tenant+"_")
	return ok && componentOf(name) != ""
}

func splitList(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// whyPlatformACL allows kurnik init to grant the platform user exactly its
// ACLs (platformGrants), and to take any grant away from it.
func (g *Guard) whyPlatformACL(params url.Values) string {
	if params.Get(paramDelete) == "1" {
		return ""
	}
	path, role := params.Get(paramPath), params.Get(paramRoles)
	// Proxmox propagates unless told not to.
	propagate := params.Get(paramPropagate) != "0"
	scope := PlatformScope{Zone: g.Zone, TemplatePool: g.TemplatePool, Storages: g.SharedStorage}
	if bs := strings.TrimPrefix(path, "/storage/"); sharedBootstrapNumber(g.Prefix, bs) > 0 {
		scope.Bootstrap = []string{bs}
	}
	if slices.Contains(platformGrants(g.Prefix, scope), userGrant{path, role, propagate}) {
		return ""
	}
	return fmt.Sprintf("%s on %s (propagate %v) is not one of the platform user's grants (decision 0030)",
		role, path, propagate)
}

// repeatedACLParam refuses an ACL change that gives a parameter twice:
// Proxmox may read another of the values than the guard does.
func repeatedACLParam(params url.Values) string {
	for _, k := range []string{paramUsers, paramTokens, paramGroups, paramRoles, paramPath} {
		if len(params[k]) > 1 {
			return fmt.Sprintf("ACL change with %d values of %q", len(params[k]), k)
		}
	}
	return ""
}

// whyNoSubject refuses an ACL change that names no subject.
func whyNoSubject(params url.Values) string {
	for _, k := range []string{paramUsers, paramTokens, paramGroups} {
		if len(splitList(params.Get(k))) > 0 {
			return ""
		}
	}
	return "ACL change without a subject"
}

// platformSubject tells whether the change, in kurnik init, is to the
// platform user alone.
func (g *Guard) platformSubject(params url.Values) bool {
	return g.Install && g.Prefix != "" && params.Get(paramUsers) == PlatformUser(g.Prefix) &&
		params.Get(paramTokens) == "" && params.Get(paramGroups) == ""
}
