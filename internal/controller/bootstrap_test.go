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

package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// bsServer answers the storage list, one storage per name, and the nodes,
// each holding nothing.
func bsServer(t *testing.T, storages []string, offline bool) *proxmox.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/api2/json")
		reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
		switch {
		case p == "/storage":
			out := make([]map[string]string, 0, len(storages))
			for _, s := range storages {
				out = append(out, map[string]string{"storage": s})
			}
			reply(out)
		case strings.HasPrefix(p, "/storage/"):
			for _, s := range storages {
				if p == "/storage/"+s {
					reply(map[string]string{})
					return
				}
			}
			// As Proxmox answers a token without Datastore.Allocate there.
			http.Error(w, `{"message":"Permission check failed"}`, http.StatusForbidden)
		case p == "/cluster/resources":
			st := "online"
			if offline {
				st = "offline"
			}
			out := []map[string]string{{"type": "node", "node": "pve1", "status": st}}
			for _, s := range storages {
				out = append(out, map[string]string{"type": "storage", "storage": s, "node": "pve1"})
			}
			reply(out)
		default:
			reply([]map[string]string{})
		}
	}))
	t.Cleanup(srv.Close)
	return &proxmox.Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: &proxmox.Guard{Prefix: "kurnik-x7k2p-"}}
}

func bsTenant(name, env, bs string) *kurnikv1.Tenant {
	t := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: name}}
	t.Spec.EnvironmentName = env
	t.Spec.Network.Subnets = []kurnikv1.Subnet{{CIDR: "192.0.2.0/24"}}
	t.Status.Proxmox.BootstrapStorage = bs
	return t
}

// A new tenant gets the first bootstrap storage no tenant of its
// environment holds; another environment's tenants do not count.
func TestAssignBootstrap(t *testing.T) {
	inst := Installation{ID: "x7k2p"}
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	held := bsTenant("team-a", "lab", "kurnik-x7k2p-bs-1")
	elsewhere := bsTenant("team-c", "other", "kurnik-x7k2p-bs-2")
	newcomer := bsTenant("team-b", "lab", "")
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(held, elsewhere, newcomer).
		WithStatusSubresource(&kurnikv1.Tenant{}).Build()
	r := &TenantReconciler{Client: cl, APIReader: cl}
	ctx := context.Background()
	owners, err := r.bootstrapOwners(ctx, env)
	if err != nil || len(owners) != 1 || owners["kurnik-x7k2p-bs-1"] != "team-a" {
		t.Fatalf("owners %v, %v", owners, err)
	}
	px := bsServer(t, []string{"kurnik-x7k2p-bs-1", "kurnik-x7k2p-bs-2", "kurnik-x7k2p-bs-10"}, false)
	if err := r.assignBootstrap(ctx, px, inst, env, newcomer, owners); err != nil {
		t.Fatal(err)
	}
	if newcomer.Status.Proxmox.BootstrapStorage != "kurnik-x7k2p-bs-2" || owners["kurnik-x7k2p-bs-2"] != "team-b" {
		t.Errorf("assigned %q, owners %v", newcomer.Status.Proxmox.BootstrapStorage, owners)
	}
	if p := tenantPlan(inst, env, newcomer); p.BootstrapStorage() != "kurnik-x7k2p-bs-2" {
		t.Errorf("plan uses %s", p.BootstrapStorage())
	}
	// All held: the tenant says what to do.
	late := bsTenant("team-d", "lab", "")
	err = r.assignBootstrap(ctx, px, inst, env, late, map[string]string{
		"kurnik-x7k2p-bs-1": "a", "kurnik-x7k2p-bs-2": "b", "kurnik-x7k2p-bs-10": "c"})
	if err == nil || !strings.Contains(err.Error(), "--bootstrap-storages") {
		t.Errorf("none free: %v", err)
	}
	// A node that cannot be read: not given.
	if err := r.assignBootstrap(ctx, bsServer(t, []string{"kurnik-x7k2p-bs-1"}, true), inst, env, late,
		map[string]string{}); err == nil || !strings.Contains(err.Error(), "emptied") {
		t.Errorf("offline node: %v", err)
	}
	// An installation whose kurnik init made none: the tenant keeps the old way.
	if err := r.assignBootstrap(ctx, bsServer(t, nil, false), inst, env, late, map[string]string{}); err != nil ||
		late.Status.Proxmox.BootstrapStorage != "" {
		t.Errorf("no shared storages: %v, %q", err, late.Status.Proxmox.BootstrapStorage)
	}
	// A tenant whose own storage exists keeps it.
	if err := r.assignBootstrap(ctx, bsServer(t, []string{"kurnik-x7k2p-team-d-bs", "kurnik-x7k2p-bs-1"}, false),
		inst, env, late, map[string]string{}); err != nil || late.Status.Proxmox.BootstrapStorage != "" {
		t.Errorf("own storage: %v, %q", err, late.Status.Proxmox.BootstrapStorage)
	}
}

// Two statuses naming one storage: neither tenant is given grants on it.
func TestBootstrapOwnersRefuseTwoClaimants(t *testing.T) {
	env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		bsTenant("team-a", "lab", "kurnik-x7k2p-bs-1"), bsTenant("team-b", "lab", "kurnik-x7k2p-bs-1")).Build()
	r := &TenantReconciler{Client: cl, APIReader: cl}
	if _, err := r.bootstrapOwners(context.Background(), env); err == nil || !strings.Contains(err.Error(), "both name") {
		t.Errorf("err = %v", err)
	}
}
