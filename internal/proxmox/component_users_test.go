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
	"sync"
	"testing"
)

// usersPVE is a small Proxmox with users, their passwords and tokens,
// groups and sign-in.
type usersPVE struct {
	mu            sync.Mutex
	users         map[string]map[string]string // userid: comment, password, groups
	tokens        map[string]string            // full token ID: privsep
	groups        map[string]bool
	tickets       map[string]string // ticket: user
	tokenErr      bool              // the next token creation fails
	noGroupGrants bool              // kurnik init did not grant the groups
	storageGrants []string          // storages whose group kurnik init granted
	calls         []string
}

func newUsersPVE(t *testing.T) (*usersPVE, *Client) {
	f := &usersPVE{users: map[string]map[string]string{}, tokens: map[string]string{},
		groups: map[string]bool{}, tickets: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard(), TokenID: "platform@pve!k", Secret: "s"}
}

func (f *usersPVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	p := strings.TrimPrefix(r.URL.Path, "/api2/json")
	f.calls = append(f.calls, r.Method+" "+p)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	fail := func(code int, msg string) { http.Error(w, `{"message":"`+msg+`"}`, code) }
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/access/acl" && r.Method == http.MethodGet:
		reply(f.groupACLs())
	case p == "/access/ticket" && r.Method == http.MethodPost:
		f.signIn(r, reply, fail)
	case p == "/access/users" && r.Method == http.MethodGet:
		out := make([]map[string]string, 0, len(f.users))
		for id, u := range f.users {
			out = append(out, map[string]string{"userid": id, "comment": u["comment"]})
		}
		reply(out)
	case p == "/access/users" && r.Method == http.MethodPost:
		id := r.Form.Get("userid")
		if f.users[id] != nil {
			fail(http.StatusInternalServerError, "user '"+id+"' already exists")
			return
		}
		for g := range strings.SplitSeq(r.Form.Get("groups"), ",") {
			if !f.groups[g] {
				fail(http.StatusInternalServerError, "no such group "+g)
				return
			}
		}
		f.users[id] = map[string]string{"comment": r.Form.Get("comment"), "password": r.Form.Get("password"), "groups": r.Form.Get("groups")}
		reply(nil)
	case len(parts) == 3 && parts[1] == "users" && r.Method == http.MethodDelete:
		delete(f.users, parts[2])
		for id := range f.tokens {
			if strings.HasPrefix(id, parts[2]+"!") {
				delete(f.tokens, id)
			}
		}
		reply(nil)
	case len(parts) == 3 && parts[1] == "users" && (r.Method == http.MethodGet || r.Method == http.MethodPut):
		f.user(r, parts[2], reply, fail)
	case len(parts) == 5 && parts[3] == "token" && r.Method == http.MethodPost:
		f.createToken(r, parts[2], parts[4], reply, fail)
	case strings.HasPrefix(p, "/access/groups"):
		f.groupsAPI(r, parts, reply, fail)
	default:
		fail(http.StatusNotImplemented, "unexpected "+r.Method+" "+p)
	}
}

// user reads a user, or changes its groups.
func (f *usersPVE) user(r *http.Request, id string, reply func(any), fail func(int, string)) {
	u := f.users[id]
	if u == nil {
		fail(http.StatusInternalServerError, "no such user")
		return
	}
	if r.Method == http.MethodPut {
		u["groups"] = r.Form.Get("groups")
		reply(nil)
		return
	}
	groups := []string{}
	if u["groups"] != "" {
		groups = strings.Split(u["groups"], ",")
	}
	reply(map[string]any{"comment": u["comment"], "groups": groups})
}

// groupsAPI reads and creates groups.
func (f *usersPVE) groupsAPI(r *http.Request, parts []string, reply func(any), fail func(int, string)) {
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		out := make([]map[string]string, 0, len(f.groups))
		for g := range f.groups {
			out = append(out, map[string]string{"groupid": g})
		}
		reply(out)
	case len(parts) == 3 && r.Method == http.MethodGet:
		// The narrow platform token lacks Sys.Audit on /access/groups.
		fail(http.StatusForbidden, "Permission check failed (/access/groups, Sys.Audit|Group.Allocate)")
	case len(parts) == 2 && r.Method == http.MethodPost:
		f.groups[r.Form.Get("groupid")] = true
		reply(nil)
	default:
		fail(http.StatusNotImplemented, "unexpected")
	}
}

// groupACLs are what kurnik init grants the groups for no storage.
func (f *usersPVE) groupACLs() []map[string]any {
	if f.noGroupGrants {
		return []map[string]any{}
	}
	out := []map[string]any{
		{"type": "group", "ugid": "kurnik-x7k2p-capmox", "path": "/", "roleid": "kurnik-x7k2p-audit", "propagate": 0},
		{"type": "group", "ugid": "kurnik-x7k2p-capmox", "path": "/nodes", "roleid": "kurnik-x7k2p-audit", "propagate": 1},
	}
	for _, s := range f.storageGrants {
		out = append(out, map[string]any{"type": "group", "ugid": "kurnik-x7k2p-storage-" + s, "path": "/storage/" + s,
			"roleid": "kurnik-x7k2p-space", "propagate": 1})
	}
	return out
}

// createToken lets only the signed-in user create its token.
func (f *usersPVE) createToken(r *http.Request, user, name string, reply func(any), fail func(int, string)) {
	c, err := r.Cookie("PVEAuthCookie")
	if err != nil || f.tickets[c.Value] != user || r.Header.Get("CSRFPreventionToken") != "csrf" {
		fail(http.StatusForbidden, "only the user may create a token without privilege separation here")
		return
	}
	if f.tokenErr {
		f.tokenErr = false
		fail(http.StatusInternalServerError, "token failed")
		return
	}
	id := user + "!" + name
	f.tokens[id] = r.Form.Get("privsep")
	reply(map[string]any{"full-tokenid": id, "value": "secret-" + name})
}

var cuPlan = TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", ComponentUsers: true}

// Each component gets a user in its group, signed in once to create its
// own token without privilege separation; the password is not kept.
func TestComponentTokensCreated(t *testing.T) {
	f, c := newUsersPVE(t)
	live, created, err := c.ensureComponentTokens(context.Background(), cuPlan, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, comp := range Components {
		user := "kurnik-x7k2p-team-a_" + comp + "@pve"
		u := f.users[user]
		if u == nil || u["groups"] != "kurnik-x7k2p-"+comp || u["comment"] != cuPlan.userComment(comp) {
			t.Errorf("%s: user %v", comp, u)
		}
		if tok := created[comp]; tok.ID != user+"!"+comp || tok.Name != comp || tok.Secret != "secret-"+comp || tok.ID != cuPlan.TokenID(comp) {
			t.Errorf("%s: token %+v", comp, tok)
		}
		if f.tokens[user+"!"+comp] != "0" {
			t.Errorf("%s: privsep = %q, want 0", comp, f.tokens[user+"!"+comp])
		}
		if !slices.Equal(live[comp], []string{comp}) {
			t.Errorf("%s: live %v", comp, live[comp])
		}
	}
	// The groups were missing, so they were made.
	if !f.groups["kurnik-x7k2p-capmox"] {
		t.Error("group not made")
	}
}

// A rotation makes the next user and keeps the current one while named;
// once it is no longer named, its user goes with its token.
func TestComponentTokensRotate(t *testing.T) {
	f, c := newUsersPVE(t)
	ctx := context.Background()
	if _, _, err := c.ensureComponentTokens(ctx, cuPlan, nil); err != nil {
		t.Fatal(err)
	}
	held := map[string]TokenWant{ComponentCAPMOX: {Current: "capmox"}, ComponentCSI: {Current: "csi", Rotate: true}, ComponentCCM: {Current: "ccm"}}
	live, created, err := c.ensureComponentTokens(ctx, cuPlan, held)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created["csi"].ID != "kurnik-x7k2p-team-a_csi-2@pve!csi-2" || !slices.Equal(live["csi"], []string{"csi-2", "csi"}) {
		t.Fatalf("created %+v, live %v", created, live)
	}
	held[ComponentCSI] = TokenWant{Current: "csi-2"}
	if _, _, err := c.ensureComponentTokens(ctx, cuPlan, held); err != nil {
		t.Fatal(err)
	}
	if f.users["kurnik-x7k2p-team-a_csi@pve"] != nil || f.users["kurnik-x7k2p-team-a_csi-2@pve"] == nil {
		t.Errorf("users after the rotation: %v", f.users)
	}
}

// A user left without its token is deleted and the next name used; a user
// named like a component user but without kurnik's comment (made by a
// person) is not touched, and the tenant's own users are not confused with
// another tenant's one user (tenant team-a-ccm made before decision 0030).
func TestComponentTokensLeftoverAndForeignUser(t *testing.T) {
	f, c := newUsersPVE(t)
	ctx := context.Background()
	f.groups["kurnik-x7k2p-csi"] = true
	f.users["kurnik-x7k2p-team-a_ccm@pve"] = map[string]string{"comment": "made by hand"}
	f.users["kurnik-x7k2p-team-a-ccm@pve"] = map[string]string{"comment": "kurnik kurnik-x7k2p tenant team-a-ccm"}
	f.tokenErr = true
	if _, created, err := c.ensureComponentTokens(ctx, cuPlan, nil); err == nil || len(created) != 0 {
		t.Fatalf("created %v, err %v", created, err)
	}
	_, created, err := c.ensureComponentTokens(ctx, cuPlan, nil)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("taking the foreign user's name: created %v, err %v", created, err)
	}
	if f.users["kurnik-x7k2p-team-a_capmox@pve"] != nil || f.users["kurnik-x7k2p-team-a_capmox-2@pve"] == nil {
		t.Errorf("leftover user kept or next name not used: %v", f.users)
	}
	if f.users["kurnik-x7k2p-team-a_ccm@pve"]["comment"] != "made by hand" || f.users["kurnik-x7k2p-team-a-ccm@pve"] == nil {
		t.Error("a foreign user was changed")
	}
}

// Grants go to the component users only; their tokens have their rights.
// Stale and foreign grants are judged for live component users only.
func TestComponentUserGrants(t *testing.T) {
	p := cuPlan
	p.TemplatePool, p.Storage, p.Zone, p.VnetPrefix = "kurnik-templates", []string{"san"}, "kurnik", "k"
	if got := p.grantSubjects([]string{"csi-2", "csi"}); got.Encode() != "users=kurnik-x7k2p-team-a_csi-2%40pve%2Ckurnik-x7k2p-team-a_csi%40pve" {
		t.Errorf("subjects %s", got.Encode())
	}
	live := map[string][]string{"csi": {"csi-2"}}
	entries := []aclEntry{
		{"/storage/san", "kurnik-x7k2p-space", "user", "kurnik-x7k2p-team-a_csi-2@pve"},         // through the group now: stale
		{"/storage/old", "kurnik-x7k2p-space", "user", "kurnik-x7k2p-team-a_csi-2@pve"},         // stale
		{"/storage/san", "kurnik-x7k2p-space", aclToken, "kurnik-x7k2p-team-a_csi-2@pve!csi-2"}, // tokens hold nothing: not judged
		{"/storage/old", "kurnik-x7k2p-space", "user", "kurnik-x7k2p-team-a_csi@pve"},           // not live: maybe another tenant's
	}
	if got := p.staleGrants(entries, live); !slices.Equal(got, entries[:2]) {
		t.Errorf("stale %+v", got)
	}
	pool := []aclEntry{
		{"/pool/kurnik-x7k2p/team-a", "kurnik-x7k2p-csi-vm", "user", "kurnik-x7k2p-team-a_csi-2@pve"},
		{"/pool/kurnik-x7k2p/team-a", "kurnik-x7k2p-csi-vm", aclToken, "kurnik-x7k2p-team-a_csi-2@pve!csi-2"},
		{"/pool/kurnik-x7k2p/team-a", "kurnik-x7k2p-capmox-vm", "user", "kurnik-x7k2p-team-a_csi@pve"},
	}
	if got := p.foreignGrants(pool, nil); !slices.Equal(got, pool[1:]) {
		t.Errorf("foreign %+v", got)
	}
}

// The guard lets a tenant's component users, and only them, be granted the
// tenant's pool.
func TestGuardComponentUsers(t *testing.T) {
	g := testGuard()
	for subj, ok := range map[string]bool{
		"kurnik-x7k2p-team-a_capmox@pve":   true,
		"kurnik-x7k2p-team-a_capmox-3@pve": true,
		"kurnik-x7k2p-team-b-capmox@pve":   false,
		"kurnik-x7k2p-team-a-other@pve":    false,
		"kurnik-x7k2p-team-a_capmox-x@pve": false,
		"kurnik-x7k2p-team-a-capmox@pve":   false, // tenant team-a-capmox's one user
	} {
		err := g.Check(http.MethodPut, "/access/acl", v("path", "/pool/kurnik-x7k2p/team-a", "roles", "kurnik-x7k2p-capmox-vm", "users", subj))
		if (err == nil) != ok {
			t.Errorf("%s: allowed=%v (%v)", subj, err == nil, err)
		}
	}
	// A component user's token gets no grant of its own.
	if err := g.Check(http.MethodPut, "/access/acl", v("path", "/pool/kurnik-x7k2p/team-a", "roles", "kurnik-x7k2p-capmox-vm",
		"tokens", "kurnik-x7k2p-team-a_capmox@pve!capmox")); err == nil {
		t.Error("a component user's token was granted")
	}
}

// Deleting the tenant deletes its component users, and only its own.
func TestDeleteTenantComponentUsers(t *testing.T) {
	f, c := newUsersPVE(t)
	if _, _, err := c.ensureComponentTokens(context.Background(), cuPlan, nil); err != nil {
		t.Fatal(err)
	}
	f.users["kurnik-x7k2p-team-a_ccm-9@pve"] = map[string]string{"comment": "someone else"}
	f.users["kurnik-x7k2p-team-a@pve"] = map[string]string{"comment": "someone else"}
	names, err := c.componentUsers(context.Background(), cuPlan)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"capmox", "ccm", "csi"}) {
		t.Errorf("component users %v, %v", names, err)
	}
	if err := c.deleteTenantUsers(context.Background(), cuPlan); err != nil {
		t.Fatal(err)
	}
	left := make([]string, 0, len(f.users))
	for u := range f.users {
		left = append(left, u)
	}
	slices.Sort(left)
	if !slices.Equal(left, []string{"kurnik-x7k2p-team-a@pve", "kurnik-x7k2p-team-a_ccm-9@pve"}) {
		t.Errorf("users left %v, want only the two others'", left)
	}
}

// A tenant's CAPMOX and CSI users are in the groups of its storages, and
// follow when the tenant's storages change; the cloud controller's is not.
func TestComponentUsersStorageGroups(t *testing.T) {
	f, c := newUsersPVE(t)
	ctx := context.Background()
	p := cuPlan
	p.Storage = []string{"san"}
	f.storageGrants = []string{"san", "fast"}
	c.Guard.SharedStorage = append(c.Guard.SharedStorage, "fast", "other")
	f.groups["kurnik-x7k2p-storage-san"], f.groups["kurnik-x7k2p-storage-fast"] = true, true
	if _, _, err := c.ensureComponentTokens(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if g := f.users["kurnik-x7k2p-team-a_csi@pve"]["groups"]; g != "kurnik-x7k2p-csi,kurnik-x7k2p-storage-san" {
		t.Errorf("csi groups %q", g)
	}
	if g := f.users["kurnik-x7k2p-team-a_ccm@pve"]["groups"]; g != "kurnik-x7k2p-ccm" {
		t.Errorf("ccm groups %q", g)
	}
	p.Storage = []string{"fast"}
	held := map[string]TokenWant{ComponentCAPMOX: {Current: "capmox"}, ComponentCSI: {Current: "csi"}, ComponentCCM: {Current: "ccm"}}
	if _, created, err := c.ensureComponentTokens(ctx, p, held); err != nil || len(created) != 0 {
		t.Fatalf("created %v, %v", created, err)
	}
	if g := f.users["kurnik-x7k2p-team-a_capmox@pve"]["groups"]; g != "kurnik-x7k2p-capmox,kurnik-x7k2p-storage-fast" {
		t.Errorf("capmox groups after the change %q", g)
	}
	// A storage whose group kurnik init has not granted stops it.
	p.Storage = []string{"other"}
	if _, _, err := c.ensureComponentTokens(ctx, p, held); err == nil || !strings.Contains(err.Error(), "kurnik-x7k2p-storage-other") {
		t.Errorf("err %v", err)
	}
}

// Without the groups' grants, which only kurnik init can set, no user is
// made, and the error says what to do.
func TestComponentTokensNeedGroupGrants(t *testing.T) {
	f, c := newUsersPVE(t)
	f.noGroupGrants = true
	_, _, err := c.ensureComponentTokens(context.Background(), cuPlan, nil)
	if err == nil || !strings.Contains(err.Error(), "run kurnik init again") || len(f.users) != 0 {
		t.Fatalf("err %v, users %v", err, f.users)
	}
}

// signIn answers POST /access/ticket like Proxmox.
func (f *usersPVE) signIn(r *http.Request, reply func(any), fail func(int, string)) {
	if r.Header.Get("Authorization") != "" {
		// Proxmox refuses a sign-in that carries an API token.
		fail(http.StatusForbidden, "Permission check failed "+
			"(URI '/access/ticket' not available with API token, need proper ticket.)")
		return
	}
	u := f.users[r.Form.Get("username")]
	if u == nil || u["password"] != r.Form.Get("password") {
		fail(http.StatusUnauthorized, "authentication failure")
		return
	}
	tk := "ticket-" + r.Form.Get("username")
	f.tickets[tk] = r.Form.Get("username")
	reply(map[string]any{"ticket": tk, "CSRFPreventionToken": "csrf"})
}
