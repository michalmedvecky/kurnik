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
