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

// bsPVE keeps storages and their content per node.
type bsPVE struct {
	storages map[string]url.Values
	content  map[string][]string // "<node>/<storage>" -> volids
	nodes    map[string]string   // node -> status
	acls     []aclEntry
	removed  []string // "<subject> <path> <role>"
}

func (f *bsPVE) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json"))
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/storage" && r.Method == http.MethodGet:
		out := make([]map[string]string, 0, len(f.storages))
		for id := range f.storages {
			out = append(out, map[string]string{"storage": id})
		}
		reply(out)
	case p == "/storage" && r.Method == http.MethodPost:
		f.storages[r.Form.Get("storage")] = r.PostForm
		reply(nil)
	case len(parts) == 2 && parts[0] == "storage":
		if f.storages[parts[1]] == nil {
			http.Error(w, `{"message":"storage '`+parts[1]+`' does not exist"}`, http.StatusInternalServerError)
			return
		}
		reply(map[string]string{"storage": parts[1]})
	case p == "/access/acl" && r.Method == http.MethodGet:
		reply(f.acls)
	case p == "/access/acl" && r.Form.Get("delete") == "1":
		subj := r.Form.Get("users") + r.Form.Get("tokens") + r.Form.Get("groups")
		f.removed = append(f.removed, subj+" "+r.Form.Get("path")+" "+r.Form.Get("roles"))
		reply(nil)
	case p == "/cluster/resources":
		out := []map[string]string{}
		for n, st := range f.nodes {
			out = append(out, map[string]string{"type": "node", "node": n, "status": st})
		}
		for id, s := range f.storages {
			for n := range f.nodes {
				if on := s.Get("nodes"); on == "" || slices.Contains(strings.Split(on, ","), n) {
					out = append(out, map[string]string{"type": "storage", "storage": id, "node": n})
				}
			}
		}
		reply(out)
	case p == "/nodes":
		out := []map[string]string{}
		for n, st := range f.nodes {
			out = append(out, map[string]string{"node": n, "status": st})
		}
		reply(out)
	case len(parts) >= 5 && parts[0] == "nodes" && parts[4] == "content":
		key := parts[1] + "/" + parts[3]
		if on := f.storages[parts[3]].Get("nodes"); on != "" && !slices.Contains(strings.Split(on, ","), parts[1]) {
			http.Error(w, `{"message":"storage '`+parts[3]+`' is not available on node '`+parts[1]+`'"}`,
				http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodDelete {
			f.content[key] = slices.DeleteFunc(f.content[key], func(v string) bool { return v == strings.Join(parts[5:], "/") })
			reply(nil)
			return
		}
		out := []map[string]string{}
		for _, v := range f.content[key] {
			out = append(out, map[string]string{"volid": v})
		}
		reply(out)
	default:
		http.Error(w, `{"message":"no such path"}`, http.StatusNotImplemented)
	}
}

func newBSPVE(t *testing.T) (*bsPVE, *Client) {
	t.Helper()
	f := &bsPVE{storages: map[string]url.Values{}, content: map[string][]string{},
		nodes: map[string]string{"pve1": "online", "pve2": "online"}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
}

func TestSharedBootstrapNumber(t *testing.T) {
	for s, want := range map[string]int{
		"kurnik-x7k2p-bs-1": 1, "kurnik-x7k2p-bs-16": 16, "kurnik-x7k2p-bs-01": 0, "kurnik-x7k2p-bs-0": 0,
		"kurnik-x7k2p-bs-": 0, "kurnik-x7k2p-bs-1a": 0, "kurnik-x7k2p-team-a-bs": 0, "kurnik-other-bs-1": 0,
	} {
		if got := sharedBootstrapNumber("kurnik-x7k2p-", s); got != want {
			t.Errorf("%s: %d, want %d", s, got, want)
		}
	}
	if sharedBootstrapNumber("", "bs-1") != 0 {
		t.Error("no prefix, yet a number")
	}
}

// kurnik init makes them once; the operator lists them by number.
func TestEnsureBootstrapStorages(t *testing.T) {
	f, c := newBSPVE(t)
	ctx := context.Background()
	f.storages["local"] = url.Values{}
	if err := c.EnsureBootstrapStorages(ctx, "kurnik-x7k2p-", "/var/lib/vz/kurnik/", []string{"pve1"}, 11); err != nil {
		t.Fatal(err)
	}
	s := f.storages["kurnik-x7k2p-bs-3"]
	if s.Get("path") != "/var/lib/vz/kurnik/kurnik-x7k2p-bs-3" || s.Get("content") != "iso" || s.Get("nodes") != "pve1" {
		t.Errorf("bs-3 = %v", s)
	}
	ids, err := c.StorageIDs(ctx)
	got := SharedBootstrapStorages("kurnik-x7k2p-", ids)
	if err != nil || len(got) != 11 || got[1] != "kurnik-x7k2p-bs-2" || got[10] != "kurnik-x7k2p-bs-11" {
		t.Errorf("listed %v, %v", got, err)
	}
	before := len(f.storages)
	if err := c.EnsureBootstrapStorages(ctx, "kurnik-x7k2p-", "/var/lib/vz/kurnik", nil, 11); err != nil || len(f.storages) != before {
		t.Errorf("second run: %v, %d storages", err, len(f.storages))
	}
}

// A bootstrap storage is emptied on every node it is on before a tenant
// gets it, and not given while such a node, which may hold a join secret,
// cannot be read. Nodes without the storage are not asked (lab run of
// PR 97: Proxmox answers 500 there).
func TestEmptyBootstrapStorage(t *testing.T) {
	f, c := newBSPVE(t)
	ctx := context.Background()
	p := TenantPlan{Prefix: "kurnik-x7k2p-", Tenant: "team-a", SharedBootstrap: "kurnik-x7k2p-bs-2"}
	f.storages[p.SharedBootstrap] = url.Values{"nodes": {"pve1,pve2"}}
	f.nodes["pve3"] = "offline" // the storage is not there
	f.content["pve1/kurnik-x7k2p-bs-2"] = []string{"kurnik-x7k2p-bs-2:iso/user-data-104001.iso"}
	f.content["pve2/kurnik-x7k2p-bs-2"] = []string{"kurnik-x7k2p-bs-2:iso/left-by-a-tenant.iso"}
	f.nodes["pve2"] = "offline"
	if err := c.EmptyBootstrapStorage(ctx, p); err == nil || !strings.Contains(err.Error(), "pve2") {
		t.Errorf("an offline node: %v", err)
	}
	f.nodes["pve2"] = "online"
	// A grant an earlier tenant's token made for someone goes; the
	// platform's own stays, and so do grants on other paths.
	f.acls = []aclEntry{
		{"/storage/kurnik-x7k2p-bs-2", "PVEDatastoreAdmin", "user", "kurnik-x7k2p-platform@pve"},
		{"/storage/kurnik-x7k2p-bs-2", "PVEDatastoreAdmin", "user", "someone@pve"},
		{"/storage/kurnik-x7k2p-bs-2", "PVEDatastoreUser", "token", "someone@pve!t"},
		{"/storage/kurnik-x7k2p-bs-2", "PVEDatastoreAdmin", "group", "friends"},
		{"/storage/kurnik-x7k2p-bs-3", "PVEDatastoreAdmin", "user", "someone@pve"},
	}
	if err := c.EmptyBootstrapStorage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if want := []string{"someone@pve /storage/kurnik-x7k2p-bs-2 PVEDatastoreAdmin",
		"someone@pve!t /storage/kurnik-x7k2p-bs-2 PVEDatastoreUser",
		"friends /storage/kurnik-x7k2p-bs-2 PVEDatastoreAdmin"}; !slices.Equal(f.removed, want) {
		t.Errorf("removed %v, want %v", f.removed, want)
	}
	if len(f.content["pve1/kurnik-x7k2p-bs-2"])+len(f.content["pve2/kurnik-x7k2p-bs-2"]) != 0 {
		t.Errorf("left: %v", f.content)
	}
	if p.BootstrapStorage() != "kurnik-x7k2p-bs-2" || p.LegacyBootstrapStorage() != "kurnik-x7k2p-team-a-bs" {
		t.Errorf("names %s, %s", p.BootstrapStorage(), p.LegacyBootstrapStorage())
	}
}
