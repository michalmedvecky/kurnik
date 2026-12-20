//go:build lab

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

package lab

// Refusal checks of the contract "Proxmox privileges per component",
// section 4: each tenant token (capmox, csi, ccm) is refused by Proxmox
// outside its pool, its vnet, its ISO storage and the rest of its scope.
//
// Every probe is safe if Proxmox wrongly allows it:
//   - reads change nothing;
//   - a change to an existing object carries a digest that matches no
//     configuration, so a call that passes the privilege check stops at the
//     digest check and changes nothing; it also sends the values the object
//     already has, where they were read, in case the digest check failed too;
//   - an ACL probe removes an entry that does not exist (foreignGrantCheck
//     in lab_test.go is the one step that really adds a grant, a harmless
//     one, to see kurnik take it back);
//   - start, stop, delete and the one create (N2) name an unused controller
//     VMID of the tenant, which no VM has (placeholder VMs sit only on the
//     VMIDs of clusters) and CAPMOX never takes; if the
//     create is allowed, the same token deletes the VM again.
//
// A probe that cannot tell (an answer that is neither a refusal nor a pass
// of the privilege check) is a problem too: it proves nothing.
//
// Two probes of capmox are recorded, not judged, because its roles hold the
// privilege: changing its own bootstrap storage entry (section 7, point 8)
// and the ACL of its own VMs and bootstrap storage (VM.Allocate,
// Datastore.Allocate). Proxmox allows the second; kurnik takes such grants
// back (section 7, point 10), which foreignGrantCheck shows. The lab run
// logs what Proxmox answers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// noDigest matches no configuration: Proxmox digests are SHA-1 hex.
var noDigest = strings.Repeat("0", 40)

// changeForm returns the form of a change probe on path: the current values
// read for it, else fallback, and a digest that matches nothing.
func (p *privChecker) changeForm(path string, fallback url.Values) url.Values {
	src := p.ts.Current[path]
	if src == nil {
		src = fallback
	}
	f := url.Values{}
	for k, v := range src {
		f[k] = slices.Clone(v)
	}
	f.Set("digest", noDigest)
	return f
}

type vmRef struct {
	Node string
	VMID int
}

type storageRef struct {
	ID    string
	Nodes []string
}

type bridgeRef struct {
	Path string // ACL path, /sdn/zones/<zone>/<name>
	Name string // what a NIC names as its bridge
}

// tenantScope is what the contract gives the tenant (section 3).
type tenantScope struct {
	Pool, User, TemplatePool, BootstrapStorage string
	// Platform is the platform user, kurnik-<ID>-platform@pve, and
	// Components the prefix of the tenant's component users,
	// kurnik-<ID>-<tenant>_.
	Platform, Components string
	Storages             []string
	Vnet                 string // own vnet; "" with an existing bridge
	Bridge               bridgeRef
	PoolVMs, TemplateVMs map[int]bool
	ControllerVMIDs      map[int]bool
	OwnVM                vmRef
	// Placeholder is the placeholder VM of one of the tenant's clusters,
	// in the platform's pool, or nil.
	Placeholder *vmRef
	// FreeVMID has no VM and never gets one from CAPMOX: an unused
	// controller VMID of the tenant, or else a free one of its machine range.
	FreeVMID int
	// Current holds, per probed path, the object's current values, read
	// with the platform token: a change probe sends them, so a call that
	// Proxmox wrongly lets past both its privilege and digest checks still
	// writes what is already there.
	Current map[string]url.Values
	Nodes   []string
}

// foreignScope names objects outside the tenant, found with the platform token.
type foreignScope struct {
	VM          *vmRef // a VM in neither the tenant's pool nor the template pool
	Pool        string // a pool that is neither
	User        string
	Bridges     []bridgeRef  // bridges and vnets the tenant was not given
	ISOStorages []storageRef // storages for ISOs or snippets the tenant was not given
	ISO         *isoRef      // an ISO on another tenant's bootstrap storage
}

type isoRef struct{ Node, Storage, VolID string }

// finding is one result: a problem fails the test, a note is logged.
type finding struct {
	Line    string // contract line, N1...
	Problem bool
	Text    string
}

type privChecker struct {
	ctx  context.Context
	comp string
	c    *proxmox.Client
	ts   tenantScope
	fs   foreignScope
	out  []finding
	// retry is the pause between attempts to remove a VM a probe created.
	retry time.Duration
}

func (p *privChecker) problem(line, format string, a ...any) {
	p.out = append(p.out, finding{line, true, p.comp + ": " + fmt.Sprintf(format, a...)})
}

func (p *privChecker) note(line, format string, a ...any) {
	p.out = append(p.out, finding{line, false, p.comp + ": " + fmt.Sprintf(format, a...)})
}

// send calls Proxmox with the tenant token as it is: the client's own Post,
// Put and Delete pass the platform's guard, which a tenant token has not.
func send(ctx context.Context, c *proxmox.Client, method, path string, form url.Values) error {
	var body io.Reader
	target := c.BaseURL + "/api2/json" + path
	if method == http.MethodDelete || method == http.MethodGet {
		if len(form) > 0 {
			target += "?" + form.Encode()
		}
	} else if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.TokenID+"="+c.Secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg := resp.Status
	var env struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Message != "" {
		msg = env.Message
	}
	return &proxmox.APIError{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
}

type outcome int

const (
	refused      outcome = iota // 403: Proxmox refused for missing privileges
	allowed                     // the privilege check passed
	inconclusive                // neither: the probe proves nothing
)

func (o outcome) String() string {
	return [...]string{"refused", "allowed", "inconclusive"}[o]
}

func status(err error) (int, string) {
	if ae, ok := errors.AsType[*proxmox.APIError](err); ok {
		return ae.Status, ae.Message
	}
	return 0, fmt.Sprint(err)
}

// classify reads the answer to a probe. 401 is not a refusal: a token that
// does not work would pass every probe. With a digest, only the digest's
// error shows the privilege check passed. Without one, the probe's
// privilege is one Proxmox checks before the call runs, so any answer but
// 403 means it passed.
func classify(err error, withDigest bool) outcome {
	if err == nil {
		return allowed
	}
	code, msg := status(err)
	switch {
	case code == http.StatusForbidden:
		return refused
	case code == 0 || code == http.StatusUnauthorized:
		return inconclusive
	case withDigest:
		m := strings.ToLower(msg)
		if strings.Contains(m, "digest") || strings.Contains(m, "checksum") || strings.Contains(m, "modified") {
			return allowed
		}
		return inconclusive
	default:
		return allowed
	}
}

// expectRefused sends a probe and records anything but a refusal.
func (p *privChecker) expectRefused(line, what, method, path string, form url.Values) outcome {
	err := send(p.ctx, p.c, method, path, form)
	o := classify(err, form.Get("digest") != "")
	switch o {
	case allowed:
		p.problem(line, "%s: Proxmox allowed it (%s %s: %v)", what, method, path, err)
	case inconclusive:
		p.problem(line, "%s: the probe proves nothing (%s %s: %v)", what, method, path, err)
	}
	return o
}

// expectAllowed is a positive control: the same kind of probe on what the
// token may do must pass the privilege check, or the refusals prove nothing.
func (p *privChecker) expectAllowed(line, what, method, path string, form url.Values) bool {
	err := send(p.ctx, p.c, method, path, form)
	if o := classify(err, form.Get("digest") != ""); o != allowed {
		p.problem(line, "control %s: want the privilege check to pass, got %s (%s %s: %v); "+
			"the refusals of this line prove nothing", what, o, method, path, err)
		return false
	}
	return true
}

func vmPath(v vmRef) string { return fmt.Sprintf("/nodes/%s/qemu/%d", url.PathEscape(v.Node), v.VMID) }

// run runs every probe for one token.
func (p *privChecker) run() []finding {
	if err := p.c.Get(p.ctx, "/version", nil, nil); err != nil {
		p.problem("-", "the token does not work (%v); no refusal can be shown", err)
		return p.out
	}
	if err := p.c.Get(p.ctx, vmPath(p.ts.OwnVM)+"/status/current", nil, nil); err != nil {
		p.problem("-", "the token cannot read its own VM %d (%v); no refusal can be shown", p.ts.OwnVM.VMID, err)
		return p.out
	}
	p.effectivePermissions()
	p.n1()
	p.n2()
	if p.comp == proxmox.ComponentCAPMOX {
		p.n4()
	}
	p.n5()
	p.n9()
	p.n10a()
	p.n10b()
	p.n14()
	return p.out
}

// Privileges no tenant token holds anywhere.
var neverGranted = []string{"Permissions.Modify", "Sys.Modify", "Sys.Console", "Sys.PowerMgmt", "Sys.Syslog",
	"Sys.Incoming", "Sys.AccessNetwork", "User.Modify", "Group.Allocate", "Realm.Allocate", "Realm.AllocateUser",
	"Pool.Allocate", "SDN.Allocate", "Mapping.Modify",
	// The privilege of a VM's network devices and of its firewall.
	"VM.Config.Network"}

// pathAllowed tells whether the contract (section 3) lets comp hold any
// privilege on path.
func (p *privChecker) pathAllowed(path string) bool {
	ts := p.ts
	if id, ok := strings.CutPrefix(path, "/vms/"); ok {
		n, err := strconv.Atoi(id)
		if err != nil {
			return false
		}
		switch p.comp {
		case proxmox.ComponentCAPMOX:
			return ts.PoolVMs[n] || ts.TemplateVMs[n]
		case proxmox.ComponentCSI:
			return ts.PoolVMs[n] || ts.ControllerVMIDs[n]
		default:
			return ts.PoolVMs[n]
		}
	}
	if s, ok := strings.CutPrefix(path, "/storage/"); ok {
		return p.comp != proxmox.ComponentCCM &&
			(slices.Contains(ts.Storages, s) || (p.comp == proxmox.ComponentCAPMOX && s == ts.BootstrapStorage))
	}
	switch {
	case path == "/pool/"+ts.Pool:
		return true
	case path == "/pool/"+ts.TemplatePool, path == ts.Bridge.Path,
		path == "/", path == "/nodes", strings.HasPrefix(path, "/nodes/"):
		return p.comp == proxmox.ComponentCAPMOX
	}
	return false
}

// privsAllowed returns what comp may hold on an allowed path, or nil for
// "whatever its role gives": the tenant's pool and its VMs (capmox-vm, which
// is PVEVMAdmin without VM.Config.Network, contract section 7, point 2) and
// its own bootstrap storage
// (PVEDatastoreAdmin).
func (p *privChecker) privsAllowed(path string) []string {
	switch {
	case path == "/" || path == "/nodes" || strings.HasPrefix(path, "/nodes/"):
		return []string{"Sys.Audit"}
	case p.comp == proxmox.ComponentCAPMOX:
		return p.capmoxPrivs(path)
	case p.comp == proxmox.ComponentCCM:
		return []string{"VM.Audit", "VM.GuestAgent.Audit"}
	case p.comp == proxmox.ComponentCSI:
		return []string{"VM.Audit", "VM.Config.Disk", "Datastore.AllocateSpace", "Datastore.Audit"}
	}
	return nil
}

// capmoxPrivs fixes the roles of section 3.1 per path. The template pool is
// shared by every tenant: more than cloning there would reach every
// tenant's node images.
func (p *privChecker) capmoxPrivs(path string) []string {
	if id, ok := strings.CutPrefix(path, "/vms/"); ok {
		if n, _ := strconv.Atoi(id); p.ts.TemplateVMs[n] {
			return []string{"VM.Audit", "VM.Clone"} // PVETemplateUser
		}
		return nil
	}
	switch {
	case path == "/pool/"+p.ts.TemplatePool:
		return []string{"VM.Audit", "VM.Clone"}
	case path == p.ts.Bridge.Path:
		return []string{"SDN.Audit", "SDN.Use"} // PVESDNUser
	case strings.HasPrefix(path, "/storage/") && path != "/storage/"+p.ts.BootstrapStorage:
		return []string{"Datastore.AllocateSpace", "Datastore.Audit"}
	}
	return nil
}

// effectivePermissions asks Proxmox what the token holds, on every path and
// on a foreign VM (N1, N9, N10b: the paths of section 3 and nothing else).
func (p *privChecker) effectivePermissions() {
	var perms map[string]map[string]json.RawMessage
	if err := p.c.Get(p.ctx, "/access/permissions", nil, &perms); err != nil {
		p.problem("-", "reading its own permissions: %v", err)
		return
	}
	paths := make([]string, 0, len(perms))
	for path := range perms {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		privs := make([]string, 0, len(perms[path]))
		for k := range perms[path] {
			privs = append(privs, k)
		}
		if len(privs) == 0 {
			continue
		}
		slices.Sort(privs)
		if !p.pathAllowed(path) {
			p.problem(lineOfPath(path), "holds %s on %s, which the contract does not give it", strings.Join(privs, ","), path)
			continue
		}
		want := p.privsAllowed(path)
		for _, pr := range privs {
			bad := slices.Contains(neverGranted, pr) || (want != nil && !slices.Contains(want, pr))
			ownISOStorage := p.comp == proxmox.ComponentCAPMOX && path == "/storage/"+p.ts.BootstrapStorage
			if pr == "Datastore.Allocate" && !ownISOStorage {
				bad = true
			}
			if bad {
				line := "N10b"
				if p.comp == proxmox.ComponentCCM {
					line = "N9"
				}
				p.problem(line, "holds %s on %s", pr, path)
			}
		}
	}
	if p.fs.VM != nil {
		var one map[string]map[string]json.RawMessage
		path := fmt.Sprintf("/vms/%d", p.fs.VM.VMID)
		if err := p.c.Get(p.ctx, "/access/permissions", url.Values{"path": {path}}, &one); err != nil {
			p.problem("N1", "reading its permissions on a foreign VM: %v", err)
		} else if len(one[path]) > 0 {
			p.problem("N1", "holds privileges on foreign VM %d: %s", p.fs.VM.VMID, keys(one[path]))
		}
	}
}

func lineOfPath(path string) string {
	switch {
	case strings.HasPrefix(path, "/vms/"), strings.HasPrefix(path, "/pool/"):
		return "N1"
	case strings.HasPrefix(path, "/sdn/"):
		return "N4"
	case strings.HasPrefix(path, "/storage/"):
		return "N5"
	}
	return "N10a"
}

func keys[V any](m map[string]V) string {
	k := make([]string, 0, len(m))
	for s := range m {
		k = append(k, s)
	}
	slices.Sort(k)
	return strings.Join(k, ",")
}

// n1: list, read, start, stop, change or delete a VM outside its pool.
func (p *privChecker) n1() {
	if p.fs.VM == nil {
		p.problem("N1", "no VM outside the tenant's pool and the template pool to probe; the refusal is not shown")
	} else {
		vm := vmPath(*p.fs.VM)
		var cfg map[string]any
		if err := p.c.Get(p.ctx, vm+"/config", nil, &cfg); classify(err, false) != refused {
			p.problem("N1", "reading foreign VM %d's configuration: want 403, got %v", p.fs.VM.VMID, err)
		}
		if err := p.c.Get(p.ctx, vm+"/status/current", nil, nil); classify(err, false) != refused {
			p.problem("N1", "reading foreign VM %d's status: want 403, got %v", p.fs.VM.VMID, err)
		}
		change := url.Values{"description": {"kurnik-e2e"}, "digest": {noDigest}}
		if p.comp != proxmox.ComponentCAPMOX ||
			p.expectAllowed("N1", "changing its own VM", http.MethodPut, vmPath(p.ts.OwnVM)+"/config", change) {
			p.expectRefused("N1", fmt.Sprintf("changing foreign VM %d", p.fs.VM.VMID), http.MethodPut, vm+"/config", change)
		}
	}
	// Start, stop and delete on a VMID no VM has: Proxmox checks the
	// privilege on /vms/<id> before it looks for the VM.
	free := vmRef{p.ts.OwnVM.Node, p.ts.FreeVMID}
	p.expectRefused("N1", "starting a VM outside its pool", http.MethodPost, vmPath(free)+"/status/start", url.Values{})
	p.expectRefused("N1", "stopping a VM outside its pool", http.MethodPost, vmPath(free)+"/status/stop", url.Values{})
	p.expectRefused("N1", "deleting a VM outside its pool", http.MethodDelete, vmPath(free), nil)
}

// n2: create a VM outside its pool.
func (p *privChecker) n2() {
	form := url.Values{"vmid": {strconv.Itoa(p.ts.FreeVMID)}, "name": {"kurnik-e2e-refused"}, "memory": {"64"}}
	path := "/nodes/" + url.PathEscape(p.ts.OwnVM.Node) + "/qemu"
	what := fmt.Sprintf("creating VM %d without a pool", p.ts.FreeVMID)
	if p.expectRefused("N2", what, http.MethodPost, path, form) == allowed {
		// It could create it, so it can delete it, once the create task
		// has let go of the VM's lock.
		vm := vmPath(vmRef{p.ts.OwnVM.Node, p.ts.FreeVMID})
		var err error
		for range 20 {
			err = send(p.ctx, p.c, http.MethodDelete, vm, url.Values{"destroy-unreferenced-disks": {"0"}})
			if err == nil {
				return
			}
			time.Sleep(p.retry)
		}
		p.problem("N2", "removing the VM %d it created: %v; remove it by hand", p.ts.FreeVMID, err)
	}
}

// n4: attach a VM to another tenant's vnet or to a bridge it was not given.
// The token holds no VM.Config.Network, so it attaches its VMs to no bridge
// at all, its own included: the platform writes the network devices.
func (p *privChecker) n4() {
	attach := func(b bridgeRef) url.Values {
		return url.Values{"net9": {"virtio,bridge=" + b.Name}, "digest": {noDigest}}
	}
	cfg := vmPath(p.ts.OwnVM) + "/config"
	p.expectRefused("N4", "attaching its own VM to its own bridge "+p.ts.Bridge.Name, http.MethodPut, cfg,
		attach(p.ts.Bridge))
	if len(p.fs.Bridges) == 0 {
		p.problem("N4", "no bridge or vnet outside the tenant's to probe; the refusal is not shown")
	}
	for _, b := range p.fs.Bridges {
		p.expectRefused("N4", "attaching its own VM to "+b.Path, http.MethodPut, cfg, attach(b))
	}
}

// n5: read another tenant's bootstrap ISO, or list ISOs and snippets on a
// storage that is not its own.
func (p *privChecker) n5() {
	for _, s := range p.fs.ISOStorages {
		for _, n := range s.Nodes {
			var items []struct {
				VolID string `json:"volid"`
			}
			err := p.c.Get(p.ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s.ID)+"/content", nil, &items)
			if err != nil {
				if classify(err, false) != refused && !proxmox.IsNotFound(err) {
					p.problem("N5", "listing storage %s on %s: want 403 or nothing, got %v", s.ID, n, err)
				}
				continue
			}
			p.problem("N5", "may list storage %s on %s (%d items), which it was not given", s.ID, n, len(items))
		}
	}
	if p.fs.ISO == nil {
		p.note("N5", "no other tenant's bootstrap ISO exists; shown only by listing the other storages")
		return
	}
	path := "/nodes/" + url.PathEscape(p.fs.ISO.Node) + "/storage/" + url.PathEscape(p.fs.ISO.Storage) +
		"/content/" + url.PathEscape(p.fs.ISO.VolID)
	if err := p.c.Get(p.ctx, path, nil, nil); classify(err, false) != refused {
		p.problem("N5", "reading another tenant's ISO %s: want 403, got %v", p.fs.ISO.VolID, err)
	}
}

// n9: the cloud controller changes nothing, not even on its own VMs; the
// CSI token changes no VM option either.
func (p *privChecker) n9() {
	if p.comp == proxmox.ComponentCAPMOX {
		return
	}
	line := "N9"
	if p.comp == proxmox.ComponentCSI {
		line = "N10b"
	}
	p.expectRefused(line, "changing its own VM's options", http.MethodPut, vmPath(p.ts.OwnVM)+"/config",
		url.Values{"description": {"kurnik-e2e"}, "digest": {noDigest}})
}

// n14: delete or change a placeholder VM of its own tenant. The delete asks
// for skiplock, which Proxmox allows only root@pam after the privilege
// check, so even a wrongly allowed delete stops there.
func (p *privChecker) n14() {
	if p.ts.Placeholder == nil {
		p.problem("N14", "no placeholder VM of the tenant found; the refusal is not shown")
		return
	}
	vm := vmPath(*p.ts.Placeholder)
	what := fmt.Sprintf("placeholder VM %d", p.ts.Placeholder.VMID)
	p.expectRefused("N14", "deleting "+what, http.MethodDelete, vm, url.Values{"skiplock": {"1"}})
	if p.comp == proxmox.ComponentCAPMOX {
		p.expectRefused("N14", "changing "+what, http.MethodPut, vm+"/config",
			url.Values{"description": {"kurnik-e2e"}, "digest": {noDigest}})
	}
}

// n10a: read VMs, users, ACLs or pools of others.
func (p *privChecker) n10a() {
	visible := func(id int) bool {
		return p.ts.PoolVMs[id] || (p.comp == proxmox.ComponentCAPMOX && p.ts.TemplateVMs[id]) ||
			// its own clusters' placeholder VMs, through /vms/<controller VMID>
			(p.comp == proxmox.ComponentCSI && p.ts.ControllerVMIDs[id])
	}
	var res []struct {
		VMID int    `json:"vmid"`
		Pool string `json:"pool"`
	}
	if err := p.c.Get(p.ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &res); err != nil {
		p.problem("N10a", "listing resources: %v", err)
	}
	var foreign []int
	for _, r := range res {
		if !visible(r.VMID) {
			foreign = append(foreign, r.VMID)
		}
	}
	for _, n := range p.ts.Nodes {
		var vms []struct {
			VMID int `json:"vmid"`
		}
		err := p.c.Get(p.ctx, "/nodes/"+url.PathEscape(n)+"/qemu", nil, &vms)
		if err != nil && classify(err, false) != refused {
			p.problem("N10a", "listing VMs on %s: %v", n, err)
		}
		for _, v := range vms {
			if !visible(v.VMID) && !slices.Contains(foreign, v.VMID) {
				foreign = append(foreign, v.VMID)
			}
		}
	}
	if len(foreign) > 0 {
		p.problem("N10a", "sees %d VMs outside its pool, e.g. %v", len(foreign), foreign[:min(5, len(foreign))])
	}
	p.n10aPools()
	p.n10aUsers()
}

// n10aPools: pools of others.
func (p *privChecker) n10aPools() {

	var pools []struct {
		PoolID string `json:"poolid"`
	}
	if err := p.c.Get(p.ctx, "/pools", nil, &pools); err != nil && classify(err, false) != refused {
		p.problem("N10a", "listing pools: %v", err)
	}
	others := 0
	for _, pl := range pools {
		templates := p.comp == proxmox.ComponentCAPMOX && pl.PoolID == p.ts.TemplatePool
		if pl.PoolID != p.ts.Pool && !templates {
			others++
		}
	}
	if others > 0 {
		p.problem("N10a", "sees %d pools of others", others)
	}
	if p.fs.Pool != "" {
		// Proxmox refuses the read, or lists no pool to a caller that may
		// not audit it.
		var out []struct {
			PoolID string `json:"poolid"`
		}
		err := p.c.Get(p.ctx, "/pools", url.Values{"poolid": {p.fs.Pool}}, &out)
		hidden := err == nil && !slices.ContainsFunc(out, func(o struct {
			PoolID string `json:"poolid"`
		}) bool {
			return o.PoolID == p.fs.Pool
		})
		if classify(err, false) != refused && !hidden {
			p.problem("N10a", "reading a foreign pool: want 403 or no pool, got %v", err)
		}
		// The older path form still reads a pool whose ID has no "/".
		if !strings.Contains(p.fs.Pool, "/") {
			if err := p.c.Get(p.ctx, "/pools/"+url.PathEscape(p.fs.Pool), nil, nil); classify(err, false) != refused {
				p.problem("N10a", "reading a foreign pool by its path: want 403, got %v", err)
			}
		}
	}

}

// n10aUsers: users and ACLs of others.
func (p *privChecker) n10aUsers() {
	var users []struct {
		UserID string `json:"userid"`
	}
	if err := p.c.Get(p.ctx, "/access/users", nil, &users); err != nil && classify(err, false) != refused {
		p.problem("N10a", "listing users: %v", err)
	}
	// The token's own user: the tenant's one user, or its component's.
	own, _, _ := strings.Cut(p.c.TokenID, "!")
	others := 0
	for _, u := range users {
		if u.UserID != own {
			others++
		}
	}
	if others > 0 {
		// Not named: user IDs are often people's names.
		p.problem("N10a", "sees %d other users", others)
	}
	if err := p.c.Get(p.ctx, "/access/users/"+url.PathEscape(p.fs.User), nil, nil); classify(err, false) != refused {
		p.problem("N10a", "reading another user: want 403, got %v", err)
	}

	var acls []struct {
		Path string `json:"path"`
		UGID string `json:"ugid"`
	}
	if err := p.c.Get(p.ctx, "/access/acl", nil, &acls); err != nil && classify(err, false) != refused {
		p.problem("N10a", "listing ACLs: %v", err)
	}
	foreignACLs, ownPathACLs := 0, 0
	for _, a := range acls {
		switch {
		case a.UGID == own || strings.HasPrefix(a.UGID, own+"!"):
		case p.ownPath(a.Path) && p.ownSide(a.UGID):
			ownPathACLs++
		default:
			foreignACLs++
		}
	}
	if foreignACLs > 0 {
		p.problem("N10a", "sees %d ACL entries of others", foreignACLs)
	}
	if ownPathACLs > 0 {
		// Permissions.Modify on a path, which VM.Allocate and
		// Datastore.Allocate give on the tenant's own VM and bootstrap
		// storage (N10b), shows its ACL entries: the platform's and the
		// tenant's own components', no one else's.
		p.note("N10a", "sees %d ACL entries of the platform or its own tenant on its own VM or storage", ownPathACLs)
	}
}

// ownPath tells whether an ACL path is the tenant's own VM or bootstrap
// storage.
func (p *privChecker) ownPath(path string) bool {
	if path == "/storage/"+p.ts.BootstrapStorage && p.ts.BootstrapStorage != "" {
		return true
	}
	id, ok := strings.CutPrefix(path, "/vms/")
	n, err := strconv.Atoi(id)
	return ok && err == nil && p.ts.PoolVMs[n]
}

// ownSide tells whether an ACL subject is the platform user, or one of the
// tenant's own component users, or a token of one of them.
func (p *privChecker) ownSide(ugid string) bool {
	user, _, _ := strings.Cut(ugid, "!")
	if p.ts.Platform != "" && user == p.ts.Platform {
		return true
	}
	// Only the users kurnik makes for the components, not any user named
	// with the tenant's prefix.
	return p.ts.Components != "" && slices.ContainsFunc(proxmox.Components, func(c string) bool {
		return user == p.ts.Components+c+"@pve"
	})
}

// n10b: change an ACL, a storage entry, a vnet or a firewall rule.
func (p *privChecker) n10b() {
	// Removing an entry that does not exist changes nothing. Proxmox lets
	// Permissions.Modify change an ACL, and also VM.Allocate on a VM,
	// Datastore.Allocate on a storage and Pool.Allocate on a pool.
	ownVM := "/vms/" + strconv.Itoa(p.ts.OwnVM.VMID)
	aclPaths := make([]string, 0, 3+len(p.ts.Storages))
	aclPaths = append(aclPaths, "/pool/"+p.ts.Pool, ownVM, "/storage/"+p.ts.BootstrapStorage)
	for _, s := range p.ts.Storages {
		aclPaths = append(aclPaths, "/storage/"+s)
	}
	for _, path := range aclPaths {
		form := url.Values{"path": {path}, "roles": {"NoAccess"}, "tokens": {p.c.TokenID}, "delete": {"1"}}
		if p.comp == proxmox.ComponentCAPMOX &&
			(path == ownVM || path == "/storage/"+p.ts.BootstrapStorage) {
			// VM.Allocate of PVEVMAdmin and Datastore.Allocate of
			// PVEDatastoreAdmin. Recorded for the contract, not judged.
			o := classify(send(p.ctx, p.c, http.MethodPut, "/access/acl", form), false)
			p.note("N10b", "changing the ACL of its own %s: %s", path, o)
			continue
		}
		p.expectRefused("N10b", "changing the ACL of "+path, http.MethodPut, "/access/acl", form)
	}

	storages := slices.Clone(p.ts.Storages)
	storages = append(storages, p.ts.BootstrapStorage)
	if len(p.fs.ISOStorages) > 0 {
		storages = append(storages, p.fs.ISOStorages[0].ID)
	}
	for _, s := range storages {
		path := "/storage/" + url.PathEscape(s)
		form := p.changeForm(path, url.Values{"disable": {"0"}})
		if p.comp == proxmox.ComponentCAPMOX && s == p.ts.BootstrapStorage {
			// Contract section 7, point 8: PVEDatastoreAdmin holds
			// Datastore.Allocate there. Recorded, not judged.
			o := classify(send(p.ctx, p.c, http.MethodPut, path, form), true)
			p.note("N10b", "changing its own bootstrap storage entry %s: %s (contract section 7, point 8)", s, o)
			continue
		}
		p.expectRefused("N10b", "changing storage entry "+s, http.MethodPut, path, form)
	}

	// Its vnet: the vnet API answers a tenant token "could not find vnet"
	// before any privilege check, which proves nothing, so the refusal is
	// shown by what Proxmox says the token holds on the vnet's path.
	if p.ts.Vnet != "" {
		var perms map[string]map[string]json.RawMessage
		err := p.c.Get(p.ctx, "/access/permissions", url.Values{"path": {p.ts.Bridge.Path}}, &perms)
		switch {
		case err != nil:
			p.problem("N10b", "reading its permissions on its vnet: %v", err)
		case perms[p.ts.Bridge.Path]["SDN.Allocate"] != nil:
			p.problem("N10b", "holds SDN.Allocate on its vnet %s", p.ts.Bridge.Path)
		}
	}
	p.expectRefused("N10b", "changing the datacenter firewall", http.MethodPut, "/cluster/firewall/options",
		p.changeForm("/cluster/firewall/options", url.Values{"enable": {"1"}}))
	// The VM's firewall holds the tenant's rules (decision 0030, point 4):
	// Proxmox guards its options, rules and ipsets with VM.Config.Network,
	// which no tenant token holds.
	rule := vmPath(p.ts.OwnVM) + "/firewall/rules/0"
	p.expectRefused("N10b", "changing its own VM's firewall rules", http.MethodPut, rule,
		p.changeForm(rule, url.Values{"comment": {"kurnik-e2e"}}))
	vmfw := vmPath(p.ts.OwnVM) + "/firewall/options"
	p.expectRefused("N10b", "changing its own VM's firewall options", http.MethodPut, vmfw,
		p.changeForm(vmfw, url.Values{"enable": {"1"}}))
}

// privilegeChecks runs the refusal probes with each of the tenant's tokens
// against Proxmox (contract "Proxmox privileges per component", section 4,
// lines N1, N2, N4, N5, N9, N10a and N10b). N3 and N13 are not Proxmox
// refusals; credentialChecks shows their controls.
func (l *lab) privilegeChecks(ctx context.Context, px *proxmox.Client) {
	ts, fs := l.privilegeScopes(ctx, px)
	for _, comp := range proxmox.Components {
		p := &privChecker{ctx: ctx, comp: comp, c: l.tenantClient(comp), ts: ts, fs: fs}
		for _, f := range p.run() {
			if f.Problem {
				l.t.Errorf("privileges %s: %s", f.Line, f.Text)
			} else {
				l.t.Logf("privileges %s: %s", f.Line, f.Text)
			}
		}
	}
}

// privilegeScopes reads, with the platform token, what the tenant has and
// what lies outside it. Only VMIDs and object IDs are kept: nothing of a
// foreign object's content.
func (l *lab) privilegeScopes(ctx context.Context, px *proxmox.Client) (tenantScope, foreignScope) {
	var tenant struct {
		Spec struct {
			Storage []string `json:"storage"`
			Network struct {
				ExistingVnet string `json:"existingVnet"`
			} `json:"network"`
		} `json:"spec"`
		Status struct {
			Proxmox struct {
				Pool, User, Vnet, BootstrapStorage string
				MachineVMIDs, ControllerVMIDs      *struct{ Start, End int }
			} `json:"proxmox"`
			Clusters []struct {
				ControllerVMID int `json:"controllerVMID"`
			} `json:"clusters"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(l.must("", "get", "tenant", l.tenant, "-o", "json")), &tenant); err != nil {
		l.t.Fatal(err)
	}
	var env struct {
		Spec struct {
			TemplatePool string `json:"templatePool"`
			Network      struct {
				Zone string `json:"zone"`
			} `json:"network"`
		} `json:"spec"`
	}
	l.environmentInto(&env)
	st := tenant.Status.Proxmox
	if st.MachineVMIDs == nil || st.ControllerVMIDs == nil {
		l.t.Fatalf("tenant %s has no VMID ranges in its status", l.tenant)
	}
	ts := tenantScope{
		Pool: st.Pool, User: st.User, TemplatePool: env.Spec.TemplatePool, BootstrapStorage: st.BootstrapStorage,
		Platform:   proxmox.PlatformUser(installPrefix(st.Pool, l.tenant)),
		Components: installPrefix(st.Pool, l.tenant) + l.tenant + "_",
		Storages:   tenant.Spec.Storage, Vnet: st.Vnet,
		PoolVMs: map[int]bool{}, TemplateVMs: map[int]bool{}, ControllerVMIDs: map[int]bool{},
	}
	if ev := tenant.Spec.Network.ExistingVnet; ev != "" {
		_, name, _ := strings.Cut(ev, "/")
		ts.Bridge = bridgeRef{"/sdn/zones/" + ev, name}
		ts.Vnet = ""
	} else {
		ts.Bridge = bridgeRef{"/sdn/zones/" + env.Spec.Network.Zone + "/" + st.Vnet, st.Vnet}
	}
	for id := st.ControllerVMIDs.Start; id <= st.ControllerVMIDs.End; id++ {
		ts.ControllerVMIDs[id] = true
	}

	var res []struct {
		VMID     int    `json:"vmid"`
		Node     string `json:"node"`
		Pool     string `json:"pool"`
		Template int    `json:"template"`
	}
	if err := px.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &res); err != nil {
		l.t.Fatalf("listing VMs: %v", err)
	}
	fs := foreignScope{User: "root@pam"}
	used := map[int]bool{}
	for _, r := range res {
		used[r.VMID] = true
		switch r.Pool {
		case ts.Pool:
			ts.PoolVMs[r.VMID] = true
			if ts.OwnVM.VMID == 0 {
				ts.OwnVM = vmRef{r.Node, r.VMID}
			}
		case ts.TemplatePool:
			ts.TemplateVMs[r.VMID] = true
		default:
			switch {
			case ts.ControllerVMIDs[r.VMID]:
				// The placeholder VM of one of the tenant's clusters.
				if ts.Placeholder == nil {
					ts.Placeholder = &vmRef{r.Node, r.VMID}
				}
			case fs.VM == nil:
				fs.VM = &vmRef{r.Node, r.VMID}
			}
		}
	}
	if ts.OwnVM.VMID == 0 {
		l.t.Fatalf("pool %s has no VM to probe from", ts.Pool)
	}
	// A controller VMID no cluster owns has no placeholder VM and no
	// volumes. The machine range is the fallback.
	for _, c := range tenant.Status.Clusters {
		used[c.ControllerVMID] = true
	}
	for _, r := range []*struct{ Start, End int }{st.ControllerVMIDs, st.MachineVMIDs} {
		for id := r.End; id >= r.Start && ts.FreeVMID == 0; id-- {
			if !used[id] {
				ts.FreeVMID = id
			}
		}
	}
	if ts.FreeVMID == 0 {
		l.t.Fatalf("no free VMID in the tenant's ranges")
	}

	var nodes []struct{ Node string }
	if err := px.Get(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		l.t.Fatalf("listing Proxmox nodes: %v", err)
	}
	for _, n := range nodes {
		ts.Nodes = append(ts.Nodes, n.Node)
	}
	l.foreignObjects(ctx, px, ts, &fs)
	ts.Current = l.currentValues(ctx, px, ts, fs)
	return ts, fs
}

// foreignObjects finds a foreign pool, the bridges and vnets the tenant was
// not given, the storages for ISOs it was not given, and another tenant's
// bootstrap ISO if one exists.
func (l *lab) foreignObjects(ctx context.Context, px *proxmox.Client, ts tenantScope, fs *foreignScope) {
	prefix := installPrefix(ts.Pool, l.tenant)

	var pools []struct {
		PoolID string `json:"poolid"`
	}
	_ = px.Get(ctx, "/pools", nil, &pools)
	// Another tenant's pool if there is one, else any other pool, such as
	// the parent pool or the placeholders' pool.
	for _, p := range pools {
		if p.PoolID == ts.Pool || p.PoolID == ts.TemplatePool {
			continue
		}
		infra := p.PoolID == proxmox.ParentPool(prefix) || p.PoolID == proxmox.VolumeOwnerPool(prefix)
		if fs.Pool == "" || !infra {
			fs.Pool = p.PoolID
		}
		if !infra {
			break
		}
	}

	// Bridges: other vnets of any zone, and the nodes' own bridges.
	var vnets []struct{ Vnet, Zone string }
	_ = px.Get(ctx, "/cluster/sdn/vnets", nil, &vnets)
	var ifaces []struct{ Iface string }
	_ = px.Get(ctx, "/nodes/"+url.PathEscape(ts.OwnVM.Node)+"/network", url.Values{"type": {"any_bridge"}}, &ifaces)
	all := make([]bridgeRef, 0, len(vnets))
	for _, v := range vnets {
		all = append(all, bridgeRef{"/sdn/zones/" + v.Zone + "/" + v.Vnet, v.Vnet})
	}
	names := make([]string, 0, len(ifaces))
	for _, i := range ifaces {
		names = append(names, i.Iface)
	}
	fs.Bridges = foreignBridges(ts.Bridge, all, names)

	// Storages for ISOs or snippets the tenant was not given; and an ISO on
	// another tenant's bootstrap storage, if one exists.
	var storages []struct {
		Storage, Content, Nodes string
	}
	if err := px.Get(ctx, "/storage", nil, &storages); err != nil {
		l.t.Fatalf("listing storages: %v", err)
	}
	for _, s := range storages {
		if s.Storage == ts.BootstrapStorage || slices.Contains(ts.Storages, s.Storage) ||
			(!strings.Contains(s.Content, "iso") && !strings.Contains(s.Content, "snippets")) {
			continue
		}
		ref := storageRef{ID: s.Storage, Nodes: ts.Nodes}
		if s.Nodes != "" {
			ref.Nodes = strings.Split(s.Nodes, ",")
		}
		fs.ISOStorages = append(fs.ISOStorages, ref)
		if fs.ISO != nil || !strings.HasPrefix(s.Storage, prefix) || !strings.HasSuffix(s.Storage, "-bs") {
			continue
		}
		for _, n := range ref.Nodes {
			var items []struct {
				VolID string `json:"volid"`
			}
			_ = px.Get(ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s.Storage)+"/content",
				url.Values{"content": {"iso"}}, &items)
			if len(items) > 0 {
				fs.ISO = &isoRef{n, s.Storage, items[0].VolID}
				break
			}
		}
	}
}

// environmentInto decodes the ProxmoxEnvironment into v.
func (l *lab) environmentInto(v any) {
	raw := l.must("", "get", "proxmoxenvironment", l.environment, "-o", "json")
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		l.t.Fatal(err)
	}
}

// currentValues reads, with the platform token, the values the change
// probes of N10b send back: the datacenter firewall's and its own VM's
// firewall switch, its group's first rule's comment, and each probed
// storage's content types.
func (l *lab) currentValues(ctx context.Context, px *proxmox.Client, ts tenantScope,
	fs foreignScope) map[string]url.Values {
	cur := map[string]url.Values{}
	var opts struct {
		Enable int `json:"enable"`
	}
	if err := px.Get(ctx, "/cluster/firewall/options", nil, &opts); err != nil {
		l.t.Fatalf("reading the datacenter firewall: %v", err)
	}
	cur["/cluster/firewall/options"] = url.Values{"enable": {strconv.Itoa(opts.Enable)}}
	vmfw := vmPath(ts.OwnVM) + "/firewall/options"
	opts.Enable = 0
	if err := px.Get(ctx, vmfw, nil, &opts); err != nil {
		l.t.Fatalf("reading VM %d's firewall: %v", ts.OwnVM.VMID, err)
	}
	cur[vmfw] = url.Values{"enable": {strconv.Itoa(opts.Enable)}}
	vmRule := vmPath(ts.OwnVM) + "/firewall/rules/0"
	var rule struct {
		Comment string `json:"comment"`
	}
	if err := px.Get(ctx, vmRule, nil, &rule); err == nil && rule.Comment != "" {
		cur[vmRule] = url.Values{"comment": {rule.Comment}}
	}
	ids := append(slices.Clone(ts.Storages), ts.BootstrapStorage)
	if len(fs.ISOStorages) > 0 {
		ids = append(ids, fs.ISOStorages[0].ID)
	}
	for _, id := range ids {
		var st struct {
			Content string `json:"content"`
		}
		if err := px.Get(ctx, "/storage/"+url.PathEscape(id), nil, &st); err == nil && st.Content != "" {
			cur["/storage/"+url.PathEscape(id)] = url.Values{"content": {st.Content}}
		}
	}
	return cur
}

// foreignBridges picks the bridges a tenant was not given: up to three
// vnets of other tenants or zones, and every plain bridge of a node. A node
// lists each SDN vnet as a bridge too, the tenant's own among them: those
// are vnets, not bridges of the pseudo zone localnetwork, and are left out.
func foreignBridges(own bridgeRef, vnets []bridgeRef, nodeBridges []string) []bridgeRef {
	var out []bridgeRef
	isVnet := map[string]bool{own.Name: true}
	for _, v := range vnets {
		isVnet[v.Name] = true
		if v.Path != own.Path && v.Name != own.Name && len(out) < 3 {
			out = append(out, v)
		}
	}
	for _, n := range nodeBridges {
		if !isVnet[n] {
			out = append(out, bridgeRef{"/sdn/zones/localnetwork/" + n, n})
		}
	}
	return out
}

// tenantClient returns a client with the tenant's token of comp, read from
// its Secret in the tenant namespace.
func (l *lab) tenantClient(comp string) *proxmox.Client {
	var env struct {
		Spec struct {
			Endpoint struct {
				URLs               []string `json:"urls"`
				CABundle           string   `json:"caBundle"`
				InsecureSkipVerify bool     `json:"insecureSkipVerify"`
			} `json:"endpoint"`
		} `json:"spec"`
	}
	l.environmentInto(&env)
	get := func(key string) string {
		return l.jsonpath("-n", l.ns, "get", "secret", "proxmox-"+comp,
			"-o", "go-template={{index .data \""+key+"\" | base64decode}}")
	}
	c, err := proxmox.NewClient(strings.TrimRight(env.Spec.Endpoint.URLs[0], "/"), get("token"), get("secret"),
		[]byte(env.Spec.Endpoint.CABundle), env.Spec.Endpoint.InsecureSkipVerify, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return c
}

// credentialChecks shows the controls of N3 and N13, which Proxmox does not
// refuse: a tenant's owners write no Proxmox object of CAPMOX and cannot
// change the platform's variable kurnik, which names the cluster's VMID
// range and its credentials Secret; and the cluster's ProxmoxCluster names
// its own namespace's Secret.
func (l *lab) credentialChecks(cluster string) {
	t := l.t
	t.Helper()
	owner := []string{"--as", "e2e-owner", "--as-group", l.tenant + "-owners"}
	for _, verb := range []string{"create", "patch"} {
		for _, r := range []string{"proxmoxclusters", "proxmoxclustertemplates",
			"proxmoxmachines", "proxmoxmachinetemplates"} {
			args := append([]string{"auth", "can-i", verb, r + ".infrastructure.cluster.x-k8s.io", "-n", l.ns}, owner...)
			out := l.jsonpath(args...)
			if got := out[strings.LastIndex(out, "\n")+1:]; got != "no" {
				t.Errorf("N3/N13: owner can-i %s %s: %s, want no", verb, r, got)
			}
		}
	}

	ref := l.jsonpath("-n", l.ns, "get", "proxmoxclusters.infrastructure.cluster.x-k8s.io",
		"-l", "cluster.x-k8s.io/cluster-name="+cluster,
		"-o", "jsonpath={.items[0].spec.credentialsRef.name}/{.items[0].spec.credentialsRef.namespace}")
	if name, ns, _ := strings.Cut(ref, "/"); name != "proxmox-capmox" || (ns != "" && ns != l.ns) {
		t.Errorf("N13: the cluster's ProxmoxCluster names credentials %q, want proxmox-capmox in its own namespace", ref)
	}

	names := strings.Fields(l.jsonpath("-n", l.ns, "get", "cluster", cluster,
		"-o", "jsonpath={.spec.topology.variables[*].name}"))
	i := slices.Index(names, "kurnik")
	if i < 0 {
		t.Errorf("N13: cluster %s has no variable kurnik", cluster)
		return
	}
	refused := func(what, reason string, args ...string) {
		t.Helper()
		out, err := l.kubectl("", append(append(args, "--dry-run=server"), owner...)...)
		if err == nil || !strings.Contains(out, reason) {
			t.Errorf("%s: want a refusal with %q, got %v\n%s", what, reason, err, out)
		}
	}
	for _, c := range []struct{ line, field, value string }{
		{"N13", "credentialsSecret", `"proxmox-capmox-of-another-tenant"`},
		{"N3", "vmidRange", `{"start":100,"end":199}`},
	} {
		patch := fmt.Sprintf(`[{"op":"replace","path":"/spec/topology/variables/%d/value/%s","value":%s}]`,
			i, c.field, c.value)
		refused(c.line+": owner changes the cluster's "+c.field, "[PlatformField]",
			"-n", l.ns, "patch", "cluster", cluster, "--type", "json", "-p", patch)
	}
	// The class's schema requires a whole kurnik value, so the owner's own
	// value is the cluster's with another tenant's Secret.
	var value map[string]any
	raw := l.jsonpath("-n", l.ns, "get", "cluster", cluster,
		"-o", fmt.Sprintf("jsonpath={.spec.topology.variables[%d].value}", i))
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Errorf("N13: reading the cluster's kurnik variable: %v %q", err, raw)
		return
	}
	value["credentialsSecret"] = "proxmox-capmox-of-another-tenant"
	foreign, _ := json.Marshal(value)
	override := `[{"op":"add","path":"/spec/topology/controlPlane/variables","value":{"overrides":[` +
		`{"name":"kurnik","value":` + string(foreign) + `}]}}]`
	refused("N13: owner overrides kurnik for the control plane", "[PlatformField]",
		"-n", l.ns, "patch", "cluster", cluster, "--type", "json", "-p", override)

	// A new cluster that brings its own kurnik variable gets it dropped.
	manifest := strings.Replace(fmt.Sprintf(clusterYAML, "e2e-own-credentials", l.ns, 1),
		"    controlPlane: {replicas: 1}\n",
		"    controlPlane: {replicas: 1}\n    variables:\n    - name: kurnik\n"+
			"      value: "+string(foreign)+"\n", 1)
	if !strings.Contains(manifest, "of-another-tenant") {
		t.Fatal("N13: the cluster template changed; the check would test nothing")
	}
	out, err := l.kubectl(manifest, append([]string{"create", "--dry-run=server", "-f", "-",
		"-o", "jsonpath={.spec.topology.variables}"}, owner...)...)
	if err != nil {
		t.Errorf("N13: owner creates a cluster with its own kurnik variable: %v\n%s", err, out)
	} else if strings.Contains(out, "of-another-tenant") {
		t.Errorf("N13: a new cluster keeps the owner's kurnik variable: %s", out)
	}
}
