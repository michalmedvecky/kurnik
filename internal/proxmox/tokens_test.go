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

func TestTokenNames(t *testing.T) {
	for n, want := range map[int]string{0: "csi", 1: "csi", 2: "csi-2", 17: "csi-17"} {
		if got := TokenName("csi", n); got != want {
			t.Errorf("TokenName(csi, %d) = %q, want %q", n, got, want)
		}
	}
	for name, want := range map[string]int{"capmox": 1, "capmox-2": 2, "capmox-10": 10} {
		if n, ok := tokenNumber("capmox", name); !ok || n != want {
			t.Errorf("tokenNumber(capmox, %q) = %d, %v; want %d", name, n, ok, want)
		}
	}
	// Not capmox's: another component, a padded or a non-number suffix,
	// "-1" (the first token has no suffix), something a person made.
	for _, name := range []string{"ccm", "capmox-", "capmox-1", "capmox-02", "capmox-x", "capmoxx", "capmox-2-old"} {
		if n, ok := tokenNumber("capmox", name); ok {
			t.Errorf("tokenNumber(capmox, %q) = %d, want not capmox's", name, n)
		}
	}
}

func TestTokenPlan(t *testing.T) {
	cases := []struct {
		name     string
		existing []string
		want     TokenWant
		keep     []string
		del      []string
		create   string
	}{
		{name: "new tenant", create: "csi"},
		{name: "steady", existing: []string{"csi", "ccm"}, want: TokenWant{Current: "csi"}, keep: []string{"csi"}},
		{name: "steady after rotations", existing: []string{"csi-4"}, want: TokenWant{Current: "csi-4"}, keep: []string{"csi-4"}},
		{name: "secret lost", existing: []string{"csi"}, del: []string{"csi"}, create: "csi-2"},
		{name: "token gone on Proxmox", existing: []string{"csi-3"}, want: TokenWant{Current: "csi-2"},
			del: []string{"csi-3"}, create: "csi-4"},
		{name: "rotate", existing: []string{"csi"}, want: TokenWant{Current: "csi", Rotate: true},
			keep: []string{"csi"}, create: "csi-2"},
		{name: "consumers moving", existing: []string{"csi", "csi-2"}, want: TokenWant{Current: "csi-2", Previous: "csi"},
			keep: []string{"csi-2", "csi"}},
		{name: "previous retired", existing: []string{"csi", "csi-2"}, want: TokenWant{Current: "csi-2"},
			keep: []string{"csi-2"}, del: []string{"csi"}},
		// Created on Proxmox, then the operator stopped before the Secret
		// was written. csi-3 could as well be in use, read from an old copy
		// of the Secret: it stays while a new one is made...
		{name: "rotation interrupted", existing: []string{"csi-2", "csi-3"}, want: TokenWant{Current: "csi-2", Rotate: true},
			keep: []string{"csi-2", "csi-3"}, create: "csi-4"},
		{name: "stale Secret", existing: []string{"csi", "csi-2"}, want: TokenWant{Current: "csi", Rotate: true},
			keep: []string{"csi", "csi-2"}, create: "csi-3"},
		// Only the newest stays: failed retries do not pile tokens up.
		{name: "retries failed", existing: []string{"csi-2", "csi-3", "csi-4"}, want: TokenWant{Current: "csi-2", Rotate: true},
			keep: []string{"csi-2", "csi-4"}, del: []string{"csi-3"}, create: "csi-5"},
		// ...and goes once the caller holds a newer token.
		{name: "orphan after the switch", existing: []string{"csi-2", "csi-3", "csi-4"}, want: TokenWant{Current: "csi-4", Previous: "csi-2"},
			keep: []string{"csi-4", "csi-2"}, del: []string{"csi-3"}},
		{name: "newer token, no rotation", existing: []string{"csi-2", "csi-3"}, want: TokenWant{Current: "csi-2"},
			keep: []string{"csi-2"}, del: []string{"csi-3"}},
		{name: "others untouched", existing: []string{"capmox", "ccm-2", "backup"}, want: TokenWant{Current: "csi"},
			create: "csi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keep, del, create := tokenPlan("csi", tc.existing, tc.want)
			if !slices.Equal(keep, tc.keep) || !slices.Equal(del, tc.del) || create != tc.create {
				t.Errorf("tokenPlan = keep %v, delete %v, create %q; want %v, %v, %q", keep, del, create, tc.keep, tc.del, tc.create)
			}
		})
	}
}

// tokenFake serves the token and ACL calls of ensureTokens and the grants.
type tokenFake struct {
	tokens []string
	calls  []string
}

func (f *tokenFake) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	const users = "/api2/json/access/users/kurnik-x7k2p-team-a@pve/token"
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == users:
		out := make([]map[string]string, 0, len(f.tokens))
		for _, n := range f.tokens {
			out = append(out, map[string]string{"tokenid": n})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
		return
	case r.Method == http.MethodPost && strings.HasPrefix(p, users+"/"):
		name := strings.TrimPrefix(p, users+"/")
		f.tokens = append(f.tokens, name)
		f.calls = append(f.calls, "create "+name)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"full-tokenid": "kurnik-x7k2p-team-a@pve!" + name, "value": "s-" + name}})
		return
	case r.Method == http.MethodDelete && strings.HasPrefix(p, users+"/"):
		name := strings.TrimPrefix(p, users+"/")
		f.tokens = slices.DeleteFunc(f.tokens, func(s string) bool { return s == name })
		f.calls = append(f.calls, "delete "+name)
	}
	_, _ = w.Write([]byte(`{"data":null}`))
}

// A rotation through the real client and guard: the new token is created
// under the next name, both live tokens are reported, and the previous one
// is deleted only once the caller stops naming it.
func TestEnsureTokensRotation(t *testing.T) {
	f := &tokenFake{tokens: []string{"capmox", "csi", "ccm"}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a"}
	ctx := context.Background()

	steady := map[string]TokenWant{"capmox": {Current: "capmox"}, "csi": {Current: "csi"}, "ccm": {Current: "ccm"}}
	rotate := map[string]TokenWant{"capmox": {Current: "capmox"}, "csi": {Current: "csi", Rotate: true}, "ccm": {Current: "ccm"}}
	moving := map[string]TokenWant{"capmox": {Current: "capmox"}, "csi": {Current: "csi-2", Previous: "csi"}, "ccm": {Current: "ccm"}}
	done := map[string]TokenWant{"capmox": {Current: "capmox"}, "csi": {Current: "csi-2"}, "ccm": {Current: "ccm"}}

	_, created, err := c.ensureTokens(ctx, p, "c", steady)
	if err != nil || len(created) != 0 || len(f.calls) != 0 {
		t.Fatalf("steady: created %v, calls %v, err %v", created, f.calls, err)
	}
	live, created, err := c.ensureTokens(ctx, p, "c", rotate)
	if err != nil {
		t.Fatal(err)
	}
	if tok := created["csi"]; tok.Name != "csi-2" || tok.ID != "kurnik-x7k2p-team-a@pve!csi-2" || tok.Secret != "s-csi-2" {
		t.Errorf("rotate created %+v", created)
	}
	if !slices.Equal(live["csi"], []string{"csi-2", "csi"}) || !slices.Equal(live["capmox"], []string{"capmox"}) {
		t.Errorf("rotate live %v", live)
	}
	if _, _, err = c.ensureTokens(ctx, p, "c", moving); err != nil || !slices.Equal(f.calls, []string{"create csi-2"}) {
		t.Fatalf("moving: calls %v, err %v", f.calls, err)
	}
	live, _, err = c.ensureTokens(ctx, p, "c", done)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"create csi-2", "delete csi"}) || !slices.Equal(live["csi"], []string{"csi-2"}) {
		t.Errorf("done: calls %v, live %v", f.calls, live)
	}
}

// During a rotation both tokens hold the grants, and neither is removed as
// stale.
func TestStaleGrantsKeepBothTokens(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", TemplatePool: "kurnik-templates",
		Storage: []string{"san"}, Zone: "kurnik", VnetPrefix: "k"}
	u := p.User()
	entries := []aclEntry{
		{"/storage/san", "kurnik-x7k2p-space", "token", u + "!csi"},
		{"/storage/san", "kurnik-x7k2p-space", "token", u + "!csi-2"},
		{"/storage/san", "kurnik-x7k2p-space", "token", u + "!csi-3"},
	}
	got := p.staleGrants(entries, map[string][]string{"csi": {"csi-2", "csi"}})
	if !slices.Equal(got, entries[2:]) {
		t.Errorf("stale grants = %+v, want only csi-3's", got)
	}
}

// Grants during a rotation go to both tokens in one call; the guard takes
// the list apart and checks each.
func TestGuardTakesTokenLists(t *testing.T) {
	g := testGuard()
	params := map[string][]string{paramPath: {"/pool/kurnik-x7k2p-team-a"}, paramRoles: {"kurnik-x7k2p-csi-vm"}, "propagate": {"1"},
		paramUsers: {"kurnik-x7k2p-team-a@pve"}, paramTokens: {"kurnik-x7k2p-team-a@pve!csi-2,kurnik-x7k2p-team-a@pve!csi"}}
	if err := g.Check(http.MethodPut, "/access/acl", params); err != nil {
		t.Errorf("own tokens refused: %v", err)
	}
	params[paramTokens] = []string{"kurnik-x7k2p-team-a@pve!csi-2,someone@pve!csi"}
	if err := g.Check(http.MethodPut, "/access/acl", params); err == nil {
		t.Error("a list with a foreign token was accepted")
	}
}
