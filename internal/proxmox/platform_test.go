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
	"net/url"
	"slices"
	"strings"
	"testing"
)

// platformPVE keeps roles, users, user ACLs and tokens.
type platformPVE struct {
	roles   map[string]string
	users   map[string]bool
	acls    map[userGrant]bool // grants to the platform user
	tokens  map[string]url.Values
	changes int
}

func (f *platformPVE) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json"))
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	if r.Method != http.MethodGet {
		f.changes++
	}
	switch {
	case p == "/access/roles" && r.Method == http.MethodGet:
		out := make([]map[string]string, 0, len(f.roles))
		for id, privs := range f.roles {
			out = append(out, map[string]string{"roleid": id, "privs": privs})
		}
		reply(out)
	case p == "/access/roles":
		f.roles[r.Form.Get("roleid")] = r.Form.Get("privs")
		reply(nil)
	case p == "/access/users":
		f.users[r.Form.Get("userid")] = true
		reply(nil)
	case strings.HasPrefix(p, "/access/users/") && strings.Contains(p, "/token/"):
		if r.Method == http.MethodDelete {
			delete(f.tokens, p)
			reply(nil)
			return
		}
		f.tokens[p] = r.PostForm
		reply(map[string]string{"full-tokenid": "x", "value": "s3cret"})
	case strings.HasPrefix(p, "/access/users/"):
		if !f.users[strings.TrimPrefix(p, "/access/users/")] {
			http.Error(w, `{"message":"no such user"}`, http.StatusInternalServerError)
			return
		}
		reply(map[string]string{})
	case p == "/access/acl" && r.Method == http.MethodGet:
		out := []map[string]any{{"path": "/", "roleid": "Administrator", "type": "user", "ugid": "root@pam", "propagate": 1}}
		for g := range f.acls {
			out = append(out, map[string]any{"path": g.path, "roleid": g.role, "type": "user",
				"ugid": "kurnik-x7k2p-platform@pve", "propagate": map[bool]int{true: 1}[g.propagate]})
		}
		reply(out)
	case p == "/access/acl":
		g := userGrant{r.Form.Get("path"), r.Form.Get("roles"), r.Form.Get("propagate") == "1"}
		if r.Form.Get("delete") == "1" {
			for k := range f.acls {
				if k.path == g.path && k.role == g.role {
					delete(f.acls, k)
				}
			}
		} else {
			f.acls[g] = true
		}
		reply(nil)
	default:
		http.Error(w, `{"message":"no such path"}`, http.StatusNotImplemented)
	}
}

func TestEnsurePlatformUser(t *testing.T) {
	f := &platformPVE{roles: map[string]string{}, users: map[string]bool{}, acls: map[userGrant]bool{
		{"/", "Administrator", true}: true, // more than it should hold
		// The administrator's, for a tenant with existingVnet: it stays.
		{"/sdn/zones/tenants/vlan20", "PVESDNAdmin", true}: true,
		// A whole zone the environment no longer names: it goes.
		{"/sdn/zones/old", "PVESDNAdmin", true}: true,
	}, tokens: map[string]url.Values{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	g := testGuard()
	g.Install, g.Zone = true, "kurnik"
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: g}
	ctx := context.Background()
	scope := PlatformScope{Zone: "kurnik", TemplatePool: "kurnik-templates", Storages: []string{"san"},
		Bootstrap: []string{"kurnik-x7k2p-bs-1", "kurnik-x7k2p-bs-2"}}
	g.TemplatePool = scope.TemplatePool
	if err := c.EnsurePlatformUser(ctx, "kurnik-x7k2p-", scope); err != nil {
		t.Fatal(err)
	}
	if !f.users["kurnik-x7k2p-platform@pve"] || f.roles["kurnik-x7k2p-platform"] == "" || f.roles["kurnik-x7k2p-group"] != "User.Modify" {
		t.Errorf("users %v, roles %v", f.users, f.roles)
	}
	want := platformGrants("kurnik-x7k2p-", scope)
	if len(f.acls) != len(want)+1 || !f.acls[userGrant{"/sdn/zones/tenants/vlan20", "PVESDNAdmin", true}] {
		t.Errorf("%d grants, want %d: %v", len(f.acls), len(want), f.acls)
	}
	for _, w := range want {
		if !f.acls[w] {
			t.Errorf("missing %s", w)
		}
	}
	if f.acls[userGrant{"/", "Administrator", true}] {
		t.Error("the extra grant stays")
	}
	if f.roles["kurnik-x7k2p-templates"] != "Pool.Allocate,Pool.Audit,VM.Audit,VM.Clone" {
		t.Errorf("template pool role %q", f.roles["kurnik-x7k2p-templates"])
	}
	for _, must := range []userGrant{
		{"/storage/kurnik-x7k2p-bs-2", "PVEDatastoreAdmin", true},
		{"/access/groups/kurnik-x7k2p-storage-san", "kurnik-x7k2p-group", false},
		{"/pool/kurnik-templates", "kurnik-x7k2p-templates", true},
		{"/sdn", "kurnik-x7k2p-sdn", false},
	} {
		if !f.acls[must] {
			t.Errorf("no %s", must)
		}
	}
	before := f.changes
	if err := c.EnsurePlatformUser(ctx, "kurnik-x7k2p-", scope); err != nil || f.changes != before {
		t.Errorf("second run: %v, %d changes", err, f.changes-before)
	}
	id, secret, err := c.PlatformToken(ctx, "kurnik-x7k2p-")
	if err != nil || id != "kurnik-x7k2p-platform@pve!operator" || secret != "s3cret" {
		t.Fatalf("token %s %s %v", id, secret, err)
	}
	if tk := f.tokens["/access/users/kurnik-x7k2p-platform@pve/token/operator"]; tk.Get("privsep") != "0" {
		t.Errorf("token %v", tk)
	}
}

// Only kurnik init grants the platform user, and only its table.
func TestGuardPlatformGrants(t *testing.T) {
	g := testGuard()
	g.Zone = "kurnik"
	g.TemplatePool = "kurnik-images"
	acl := func(path, role string) url.Values {
		v := url.Values{"path": {path}, "roles": {role}, "users": {"kurnik-x7k2p-platform@pve"}}
		if p, ok := strings.CutSuffix(path, "!"); ok { // "!" marks propagate=0
			v.Set("path", p)
			v.Set("propagate", "0")
		}
		return v
	}
	if g.Check("PUT", "/access/acl", acl("/access/realm/pve", "kurnik-x7k2p-users")) == nil {
		t.Error("the operator's guard lets it grant the platform user")
	}
	g.Install = true
	for _, tc := range []struct {
		path, role string
		ok         bool
	}{
		{"/access/realm/pve!", "kurnik-x7k2p-users", true},
		{"/access/realm/pve", "kurnik-x7k2p-users", false}, // propagated: not the table's
		{"/sdn!", "kurnik-x7k2p-sdn", true},
		{"/sdn", "kurnik-x7k2p-sdn", false},
		{"/pool/kurnik-images", "kurnik-x7k2p-templates", true},
		{"/pool/kurnik-images", "kurnik-x7k2p-platform", false},
		{"/storage/kurnik-x7k2p-bs-7!", "PVEDatastoreAdmin", false},
		{"/storage/kurnik-x7k2p-bs-x", "PVEDatastoreAdmin", false},
		{"/pool/kurnik-x7k2p", "kurnik-x7k2p-platform", true},
		{"/storage/kurnik-x7k2p-bs-7", "PVEDatastoreAdmin", true},
		{"/sdn/zones/kurnik", "PVESDNAdmin", true},
		{"/", "Administrator", false},
		{"/access", "kurnik-x7k2p-group", false},
		{"/sdn/zones/zdev", "PVESDNAdmin", false},
		{"/storage/local", "kurnik-x7k2p-space", false},
	} {
		err := g.Check("PUT", "/access/acl", acl(tc.path, tc.role))
		if (err == nil) != tc.ok {
			t.Errorf("%s on %s: %v", tc.role, tc.path, err)
		}
	}
}

// kurnik init finds what the narrow token could not reach, also for a tenant
// whose status was lost, and removes component users' early direct grants
// through the guard.
func TestLegacyObjectsAndEarlyGrants(t *testing.T) {
	var removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
		case p == "/pools":
			_, _ = w.Write([]byte(`{"data":[{"poolid":"kurnik-x7k2p"},{"poolid":"kurnik-x7k2p/team-b"},` +
				`{"poolid":"kurnik-x7k2p-team-a"},{"poolid":"dev"},{"poolid":"kurnik-y9-team-c"}]}`))
		case p == "/storage":
			_, _ = w.Write([]byte(`{"data":[{"storage":"san"},{"storage":"kurnik-x7k2p-bs-1"},` +
				`{"storage":"kurnik-x7k2p-team-d-bs"}]}`))
		case p == "/access/users":
			_, _ = w.Write([]byte(`{"data":[` +
				`{"userid":"kurnik-x7k2p-team-a@pve","comment":"kurnik kurnik-x7k2p tenant team-a"},` +
				`{"userid":"kurnik-x7k2p-team-b_csi@pve","comment":"kurnik kurnik-x7k2p tenant team-b"},` +
				`{"userid":"kurnik-x7k2p-platform@pve","comment":"kurnik x7k2p platform (operator)"},` +
				`{"userid":"svc-backup@pve","comment":"kurnik kurnik-x7k2p tenant team-a"}]}`))
		case p == "/access/acl" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"data":[` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-b_capmox@pve","path":"/","roleid":"kurnik-x7k2p-audit"},` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-b_capmox@pve","path":"/nodes","roleid":"kurnik-x7k2p-audit"},` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-b_csi@pve","path":"/storage/san","roleid":"kurnik-x7k2p-space"},` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-b_csi@pve","path":"/vms/104990","roleid":"kurnik-x7k2p-csi-vm"},` +
				`{"type":"user","ugid":"kurnik-x7k2p-team-a@pve","path":"/","roleid":"kurnik-x7k2p-audit"},` +
				`{"type":"group","ugid":"kurnik-x7k2p-capmox","path":"/","roleid":"kurnik-x7k2p-audit"}]}`))
		case p == "/access/acl":
			removed = append(removed, r.Form.Get("users")+" "+r.Form.Get("path"))
			_, _ = w.Write([]byte(`{"data":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	g := testGuard()
	g.Install = true
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: g}
	ctx := context.Background()
	legacy, err := c.LegacyObjects(ctx, "kurnik-x7k2p-")
	if err != nil || !slices.Equal(legacy, []string{"pool kurnik-x7k2p-team-a", "storage kurnik-x7k2p-team-d-bs",
		"user kurnik-x7k2p-team-a@pve"}) {
		t.Errorf("legacy %v, %v", legacy, err)
	}
	n, err := c.RemoveEarlyComponentGrants(ctx, "kurnik-x7k2p-")
	want := []string{"kurnik-x7k2p-team-b_capmox@pve /", "kurnik-x7k2p-team-b_capmox@pve /nodes",
		"kurnik-x7k2p-team-b_csi@pve /storage/san"}
	if err != nil || n != 3 || !slices.Equal(removed, want) {
		t.Errorf("removed %v (%d), %v", removed, n, err)
	}
}
