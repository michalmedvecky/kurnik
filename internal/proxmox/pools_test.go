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
	"net/http"
	"net/http/httptest"
	"testing"
)

// A new tenant's pool sits under the parent pool; a tenant made before
// decision 0030 keeps its flat pool.
func TestTenantPool(t *testing.T) {
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a"}
	if got := p.Pool(); got != "kurnik-x7k2p/team-a" {
		t.Errorf("pool = %q", got)
	}
	p.FlatPool = true
	if got := p.Pool(); got != "kurnik-x7k2p-team-a" {
		t.Errorf("flat pool = %q", got)
	}
}

// ensurePool makes the parent pool first, once; deletePool leaves it.
func TestEnsureNestedPool(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	for range 2 {
		if err := c.ensurePool(ctx, "kurnik-x7k2p/team-a", "x"); err != nil {
			t.Fatal(err)
		}
	}
	if !f.pools["kurnik-x7k2p"] || !f.pools["kurnik-x7k2p/team-a"] {
		t.Fatalf("pools %v", f.pools)
	}
	if err := c.deletePool(ctx, "kurnik-x7k2p/team-a"); err != nil {
		t.Fatal(err)
	}
	if err := c.deletePool(ctx, "kurnik-x7k2p/team-a"); err != nil {
		t.Errorf("deleting a gone pool: %v", err)
	}
	if f.pools["kurnik-x7k2p/team-a"] || !f.pools["kurnik-x7k2p"] {
		t.Errorf("pools %v", f.pools)
	}
	if _, err := c.PoolVMs(ctx, "kurnik-x7k2p/team-a"); !IsNotFound(err) {
		t.Errorf("listing a gone pool: %v, want not found", err)
	}
}

// A tenant whose status lost its pool keeps its flat pool if Proxmox has
// it; Proxmox listing no pool counts as missing.
func TestDetectLegacyPool(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a"}
	if err := c.DetectLegacy(ctx, &p, "", ""); err != nil || p.FlatPool {
		t.Fatalf("no flat pool: FlatPool=%v, %v", p.FlatPool, err)
	}
	f.pools["kurnik-x7k2p-team-a"] = true
	if err := c.DetectLegacy(ctx, &p, "kurnik-x7k2p/team-a", ""); err != nil || p.FlatPool {
		t.Fatalf("status names the nested pool: FlatPool=%v, %v", p.FlatPool, err)
	}
	if err := c.DetectLegacy(ctx, &p, "", ""); err != nil || !p.FlatPool {
		t.Fatalf("flat pool exists: FlatPool=%v, %v", p.FlatPool, err)
	}
}

// Proxmox lists only the pools the caller may audit: an answer without the
// pool is a missing pool.
func TestPoolNotListed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	if _, err := c.PoolVMs(context.Background(), "kurnik-x7k2p/team-a"); !IsNotFound(err) {
		t.Errorf("err = %v, want not found", err)
	}
}

// A tenant whose status lost its user keeps its one user if Proxmox has it
// with kurnik's comment; a user of that name that kurnik did not make stops
// the tenant rather than be taken.
func TestDetectLegacyUser(t *testing.T) {
	ctx := context.Background()
	f, c := newUsersPVE(t)
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", ComponentUsers: true, FlatPool: true}
	if err := c.DetectLegacy(ctx, &p, "kurnik-x7k2p-team-a", ""); err != nil || !p.ComponentUsers {
		t.Fatalf("no user: ComponentUsers=%v, %v", p.ComponentUsers, err)
	}
	f.users["kurnik-x7k2p-team-a@pve"] = map[string]string{"comment": "a person"}
	if err := c.DetectLegacy(ctx, &p, "kurnik-x7k2p-team-a", ""); err == nil {
		t.Fatal("a foreign user was taken for the tenant's")
	}
	f.users["kurnik-x7k2p-team-a@pve"]["comment"] = "kurnik kurnik-x7k2p tenant team-a"
	if err := c.DetectLegacy(ctx, &p, "kurnik-x7k2p-team-a", ""); err != nil || p.ComponentUsers {
		t.Fatalf("kurnik's user: ComponentUsers=%v, %v", p.ComponentUsers, err)
	}
	p.ComponentUsers = true
	if err := c.DetectLegacy(ctx, &p, "kurnik-x7k2p-team-a", "kurnik-x7k2p-team-a@pve"); err != nil || !p.ComponentUsers {
		t.Fatalf("status names the user: the plan decides, not the lookup: %v, %v", p.ComponentUsers, err)
	}
}

// The narrow platform token may not audit a pool outside the parent pool:
// Proxmox refuses the lookup of the flat pool, which then counts as absent
// (lab run of PR 100 on a fresh installation).
func TestDetectLegacyPoolForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Permission check failed (/pool/kurnik-x7k2p-team-a, Pool.Audit)"}`, http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a"}
	if err := c.DetectLegacy(context.Background(), &p, "", ""); err != nil || p.FlatPool {
		t.Errorf("FlatPool=%v, %v", p.FlatPool, err)
	}
}
