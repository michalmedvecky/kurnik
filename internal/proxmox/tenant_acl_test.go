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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Sys.Audit on / or a node opens the task log of every tenant and of the
// platform (decision 0023, item 3): only CAPMOX may hold it.
// The CAPMOX token's role on the pool holds no VM.Config.Network: Proxmox
// guards a VM's firewall with it.
func TestCAPMOXCannotChangeFirewalls(t *testing.T) {
	privs := strings.Split(installationRoles("kurnik-x7k2p-")["kurnik-x7k2p-capmox-vm"], ",")
	for _, no := range []string{"VM.Config.Network", "VM.Snapshot.Rollback", "VM.Backup"} {
		if slices.Contains(privs, no) {
			t.Errorf("capmox-vm holds %s", no)
		}
	}
	if !slices.Contains(privs, "VM.Allocate") {
		t.Errorf("capmox-vm privileges = %v", privs)
	}
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates", Zone: "kurnik", VnetPrefix: "k"}
	for _, a := range p.acls()[ComponentCAPMOX] {
		if a.role == "PVEVMAdmin" {
			t.Errorf("capmox holds PVEVMAdmin on %s", a.path)
		}
	}
}

func TestTaskLogOnlyForCAPMOX(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, ControllerVMIDs: []int{7390}, Zone: "kurnik", VnetPrefix: "k"}
	for comp, list := range p.acls() {
		for _, a := range list {
			if (a.path == "/" || a.path == pathNodes) && comp != ComponentCAPMOX {
				t.Errorf("%s is granted %s on %s, which shows the task log", comp, a.role, a.path)
			}
		}
	}
}

// A grant the plan no longer holds is removed: a storage taken from the
// tenant, the audit role that csi and ccm held before 0028. Grants of
// other subjects and current grants stay.
func TestStaleGrants(t *testing.T) {
	// A tenant made before decision 0030, which keeps its flat pool.
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, ControllerVMIDs: []int{7390}, Zone: "kurnik", VnetPrefix: "k", FlatPool: true}
	u := p.User()
	entries := []aclEntry{
		{"/storage/san", "kurnik-x7k2p-space", "user", u},
		{"/storage/san", "kurnik-x7k2p-space", "token", u + "!csi"},
		{"/storage/old", "kurnik-x7k2p-space", "user", u},
		{"/storage/old", "kurnik-x7k2p-space", "token", u + "!csi"},
		{"/", "kurnik-x7k2p-audit", "user", u},
		{"/", "kurnik-x7k2p-audit", "token", u + "!capmox"},
		{"/", "kurnik-x7k2p-audit", "token", u + "!ccm"},
		{"/pool/kurnik-old-templates", "PVETemplateUser", "token", u + "!capmox"},
		{"/storage/old", "kurnik-x7k2p-space", "user", "kurnik-x7k2p-team-b@pve"},
		{"/storage/old", "kurnik-x7k2p-space", "token", "kurnik-x7k2p-team-ab@pve!csi"},
		{"/storage/old", "kurnik-x7k2p-space", "group", u},
		// Before the CAPMOX token lost VM.Config.Network.
		{"/pool/kurnik-x7k2p-team-a", "PVEVMAdmin", "token", u + "!capmox"},
		{"/pool/kurnik-x7k2p-team-a", "kurnik-x7k2p-capmox-vm", "token", u + "!capmox"},
	}
	got := p.staleGrants(entries, nil)
	want := []aclEntry{entries[2], entries[3], entries[6], entries[7], entries[11]}
	if !slices.Equal(got, want) {
		t.Errorf("stale grants = %+v, want %+v", got, want)
	}
}

// The removal reads /access/acl and takes each stale grant away from the
// user or the token it belongs to, through the guard.
func TestRemoveStaleGrants(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, ControllerVMIDs: []int{104990}, Zone: "kurnik", VnetPrefix: "k"}
	var removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api2/json/access/acl":
			_, _ = w.Write([]byte(`{"data":[` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-a@pve","path":"/storage/old","roleid":"kurnik-x7k2p-space"},` +
				`{"type":"token","ugid":"kurnik-x7k2p-team-a@pve!csi","path":"/storage/old","roleid":"kurnik-x7k2p-space"},` +
				`{"type":"token","ugid":"kurnik-x7k2p-team-a@pve!csi","path":"/storage/san","roleid":"kurnik-x7k2p-space"}]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api2/json/access/acl":
			removed = append(removed, r.Form.Get("delete")+" "+r.Form.Get("path")+" users="+r.Form.Get("users")+" tokens="+r.Form.Get("tokens"))
			_, _ = w.Write([]byte(`{"data":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	if err := c.removeStaleGrants(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"1 /storage/old users=kurnik-x7k2p-team-a@pve tokens=",
		"1 /storage/old users= tokens=kurnik-x7k2p-team-a@pve!csi"}
	if !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
}

// A failure after tokens were created still hands their secrets back:
// Proxmox shows a token's secret only once.
func TestEnsureTenantKeepsNewTokensOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/api2/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/token"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && (p == "/access/roles" || p == "/storage" || p == "/cluster/resources"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && p == "/pools":
			_, _ = w.Write([]byte(`{"data":[{"poolid":"` + r.URL.Query().Get("poolid") + `"}]}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"data":{}}`))
		case r.Method == http.MethodPost && strings.Contains(p, "/token/"):
			comp := p[strings.LastIndex(p, "/")+1:]
			_, _ = w.Write([]byte(`{"data":{"full-tokenid":"kurnik-x7k2p-team-a@pve!` + comp + `","value":"secret-` + comp + `"}}`))
		case p == "/access/acl":
			http.Error(w, `{"errors":{"path":"no such path"}}`, http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{"data":null}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, ControllerVMIDs: []int{104990}, Zone: "tenants", VnetPrefix: "kx7k",
		ExistingBridge: "localnetwork/vmbr0"}
	st, err := c.EnsureTenant(context.Background(), p, nil)
	if err == nil {
		t.Fatal("the failed grant was not reported")
	}
	if st == nil || len(st.NewTokens) != len(Components) {
		t.Fatalf("state = %+v: the new tokens' secrets are lost", st)
	}
	for _, comp := range Components {
		if st.NewTokens[comp].Secret != "secret-"+comp {
			t.Errorf("%s: %+v", comp, st.NewTokens[comp])
		}
	}
}

// A grant the CAPMOX token made on its own pool, VM or bootstrap storage,
// for anyone, is found; kurnik's own grants and other paths are not.
func TestForeignGrants(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Zone: "kurnik", VnetPrefix: "k", Storage: []string{"san"}, ControllerVMIDs: []int{104999}}
	entries := []aclEntry{
		{"/pool/kurnik-x7k2p/team-a", CAPMOXVMRole("kurnik-x7k2p-"), "token", "kurnik-x7k2p-team-a@pve!capmox"}, // kurnik's
		{"/pool/kurnik-x7k2p/team-a", "kurnik-x7k2p-csi-vm", "token", "kurnik-x7k2p-team-a@pve!csi"},            // kurnik's
		{"/vms/104999", "kurnik-x7k2p-csi-vm", "token", "kurnik-x7k2p-team-a@pve!csi"},                          // kurnik's, controller VMID
		{"/vms/104101", "PVEVMAdmin", "token", "kurnik-x7k2p-team-b@pve!capmox"},                                // another tenant let in
		{"/vms/104101", "kurnik-x7k2p-csi-vm", "token", "kurnik-x7k2p-team-a@pve!csi"},                          // own token, not kurnik's grant
		{"/pool/kurnik-x7k2p/team-a", "PVEVMUser", "user", "someone@pve"},                                       // anyone
		{"/storage/kurnik-x7k2p-team-a-bs", "PVEDatastoreAdmin", "group", "outsiders"},                          // a group
		{"/vms/2001", "PVEVMAdmin", "user", "someone@pve"},                                                      // not the tenant's VM
		{"/storage/san", "PVEDatastoreUser", "user", "someone@pve"},                                             // shared storage: not the tenant's
	}
	got := p.foreignGrants(entries, []int{104101, 104102})
	if len(got) != 4 || got[0].UGID != "kurnik-x7k2p-team-b@pve!capmox" || got[1].UGID != "kurnik-x7k2p-team-a@pve!csi" ||
		got[2].UGID != "someone@pve" || got[3].UGID != "outsiders" {
		t.Errorf("foreign grants = %+v", got)
	}
}

// The platform user's grant on the tenant's shared bootstrap storage is
// kurnik's (decision 0030); the same grant to anyone else is not.
func TestForeignGrantsSharedBootstrap(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", SharedBootstrap: "kurnik-x7k2p-bs-1"}
	entries := []aclEntry{
		{"/storage/kurnik-x7k2p-bs-1", roleDatastoreAdmin, aclUser, PlatformUser("kurnik-x7k2p-")},
		{"/storage/kurnik-x7k2p-bs-1", roleDatastoreAdmin, aclUser, "someone@pve"},
		{"/storage/kurnik-x7k2p-bs-1", "PVEVMAdmin", aclUser, PlatformUser("kurnik-x7k2p-")},
	}
	got := p.foreignGrants(entries, nil)
	if len(got) != 2 || got[0].UGID != "someone@pve" || got[1].RoleID != "PVEVMAdmin" {
		t.Errorf("foreign grants = %+v", got)
	}
}

// The CSI user is granted a controller VMID only once it holds a VM: the
// narrow platform role cannot set an ACL on an empty VMID (decision 0030).
// A grant made earlier on a VMID that is empty now is kurnik's, not stale.
func TestControllerGrantOnlyOnHeldVMIDs(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates", Zone: "kurnik",
		VnetPrefix: "k", ControllerVMIDs: []int{104990, 104991}, ControllerVMs: map[int]bool{104991: true},
		ComponentUsers: true}
	var vms []string
	for _, a := range p.acls()[ComponentCSI] {
		if strings.HasPrefix(a.path, "/vms/") {
			vms = append(vms, a.path)
		}
	}
	if !slices.Equal(vms, []string{"/vms/104991"}) {
		t.Errorf("CSI granted %v, want only /vms/104991", vms)
	}
	csi := p.ComponentUser(ComponentCSI)
	entries := []aclEntry{
		{"/vms/104990", "kurnik-x7k2p-csi-vm", aclUser, csi}, // VMID empty now
		{"/vms/104999", "kurnik-x7k2p-csi-vm", aclUser, csi}, // not a controller VMID
	}
	got := p.staleGrants(entries, map[string][]string{ComponentCSI: {ComponentCSI}})
	if len(got) != 1 || got[0].Path != "/vms/104999" {
		t.Errorf("stale grants = %+v", got)
	}
}

func TestGuardRemovesAnyGrantOnTenantPaths(t *testing.T) {
	g := testGuard()
	for _, path := range []string{"/vms/104101", "/pool/kurnik-x7k2p-team-a", "/pool/kurnik-x7k2p/team-a", "/storage/kurnik-x7k2p-team-a-bs"} {
		for _, subj := range [][2]string{{"users", "someone@pve"}, {"groups", "outsiders"}, {"tokens", "root@pam!x"}} {
			if err := g.Check(http.MethodPut, "/access/acl", v("path", path, "roles", "PVEVMAdmin", "delete", "1", subj[0], subj[1])); err != nil {
				t.Errorf("removing %s from %s refused: %v", path, subj[1], err)
			}
		}
	}
	for _, path := range []string{"/vms/2001", "/pool/kurnik-templates", "/storage/san", "/pool/dev", "/", "/pool/kurnik-x7k2p-a/b", "/pool/kurnik-x7k2p", "/pool/kurnik-x7k2p/volume_owners", "/pool/kurnik-x7k2p/team-a/x"} {
		if err := g.Check(http.MethodPut, "/access/acl", v("path", path, "roles", "PVEVMAdmin", "delete", "1", "users", "someone@pve")); err == nil {
			t.Errorf("removing someone's grant on %s allowed", path)
		}
	}
	// Granting there is still only for the installation's own subjects.
	if err := g.Check(http.MethodPut, "/access/acl", v("path", "/vms/104101", "roles", "kurnik-x7k2p-csi-vm", "users", "someone@pve")); err == nil {
		t.Error("granting someone allowed")
	}
}

// Every foreign grant is tried, through the guarded client, with the
// parameter of its subject's type; one that cannot be removed (a VM in the
// pool outside the installation's VMIDs, which the guard refuses) does not
// shield the others, and is named in the error.
func TestRemoveForeignGrantsTriesEach(t *testing.T) {
	var puts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
		switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
		case p == "/pools" && r.Form.Get("poolid") == "kurnik-x7k2p/team-a":
			reply([]map[string]any{{"poolid": "kurnik-x7k2p/team-a",
				"members": []map[string]any{{"type": "qemu", "vmid": 100}, {"type": "qemu", "vmid": 104101}}}})
		case p == "/access/acl" && r.Method == http.MethodGet:
			reply([]map[string]any{
				{"path": "/vms/100", "roleid": "PVEVMAdmin", "type": "user", "ugid": "someone@pve"},
				{"path": "/vms/104101", "roleid": "PVEVMAdmin", "type": "token", "ugid": "kurnik-x7k2p-team-b@pve!capmox"},
				{"path": "/pool/kurnik-x7k2p/team-a", "roleid": "PVEVMUser", "type": "group", "ugid": "outsiders"},
				{"path": "/storage/kurnik-x7k2p-team-a-bs", "roleid": "PVEDatastoreUser", "type": "user", "ugid": "someone@pve"},
			})
		case p == "/access/acl" && r.Method == http.MethodPut:
			puts = append(puts, r.Form.Encode())
			reply(nil)
		default:
			http.Error(w, "unexpected", http.StatusNotImplemented)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates", Zone: "kurnik", VnetPrefix: "k"}
	removed, err := c.RemoveForeignGrants(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "/vms/100") {
		t.Errorf("error = %v", err)
	}
	if len(removed) != 3 || len(puts) != 3 {
		t.Fatalf("removed %v, requests %v", removed, puts)
	}
	for i, want := range []string{"tokens=kurnik-x7k2p-team-b%40pve%21capmox", "groups=outsiders", "users=someone%40pve"} {
		if !strings.Contains(puts[i], want) || !strings.Contains(puts[i], "delete=1") {
			t.Errorf("request %d = %s, want %s", i, puts[i], want)
		}
	}
}
