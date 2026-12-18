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
	"strings"
	"sync"
	"testing"
)

// installPVE is a small Proxmox with roles, groups and pools.
type installPVE struct {
	mu                   sync.Mutex
	roles                map[string]string
	groups, pools        map[string]bool
	acls                 map[string]string // "group path role": propagate
	creates, roleChanges int
}

func (f *installPVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	p := strings.TrimPrefix(r.URL.Path, "/api2/json")
	reply := func(v any) {
		b, _ := json.Marshal(map[string]any{"data": v})
		_, _ = w.Write(b)
	}
	missing := func() { http.Error(w, `{"message":"does not exist"}`, http.StatusInternalServerError) }
	switch {
	case r.Method == http.MethodGet && p == "/access/roles":
		out := make([]map[string]string, 0, len(f.roles))
		for id, privs := range f.roles {
			out = append(out, map[string]string{"roleid": id, "privs": privs})
		}
		reply(out)
	case r.Method == http.MethodPost && p == "/access/roles":
		f.creates++
		f.roles[r.Form.Get("roleid")] = r.Form.Get("privs")
		reply(nil)
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/access/roles/"):
		f.roleChanges++
		f.roles[strings.TrimPrefix(p, "/access/roles/")] = r.Form.Get("privs")
		reply(nil)
	case r.Method == http.MethodGet && p == "/access/groups":
		out := []map[string]string{}
		for g := range f.groups {
			out = append(out, map[string]string{"groupid": g})
		}
		reply(out)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/access/groups/"):
		if !f.groups[strings.TrimPrefix(p, "/access/groups/")] {
			missing()
			return
		}
		reply(map[string]any{"members": []string{}})
	case r.Method == http.MethodPost && p == "/access/groups":
		f.creates++
		f.groups[r.Form.Get("groupid")] = true
		reply(nil)
	case r.Method == http.MethodGet && p == "/pools":
		id := r.Form.Get("poolid")
		if !f.pools[id] {
			missing()
			return
		}
		reply([]map[string]any{{"poolid": id, "members": []any{}}})
	case r.Method == http.MethodGet && p == "/access/acl":
		out := make([]map[string]any, 0, len(f.acls))
		for k, prop := range f.acls {
			parts := strings.Fields(k)
			out = append(out, map[string]any{"type": "group", "ugid": parts[0], "path": parts[1], "roleid": parts[2],
				"propagate": map[string]int{"0": 0, "1": 1}[prop]})
		}
		reply(out)
	case r.Method == http.MethodPut && p == "/access/acl":
		f.creates++
		for g := range strings.SplitSeq(r.Form.Get("groups"), ",") {
			f.acls[g+" "+r.Form.Get("path")+" "+r.Form.Get("roles")] = r.Form.Get("propagate")
		}
		reply(nil)
	case r.Method == http.MethodPost && p == "/pools":
		f.creates++
		f.pools[r.Form.Get("poolid")] = true
		reply(nil)
	default:
		http.Error(w, "unexpected "+r.Method+" "+p, http.StatusNotImplemented)
	}
}

// EnsureInstallation makes roles, component groups and the parent pool
// once, corrects a changed role, and touches nothing on a second run.
func TestEnsureInstallation(t *testing.T) {
	f := &installPVE{roles: map[string]string{"kurnik-x7k2p-space": "Sys.Modify"}, groups: map[string]bool{}, pools: map[string]bool{},
		acls: map[string]string{"kurnik-x7k2p-capmox /nodes kurnik-x7k2p-audit": "0"}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: &Guard{Prefix: "kurnik-x7k2p-", SharedStorage: []string{"san", "nfs_share"}}}
	ctx := context.Background()
	if err := c.EnsureInstallation(ctx, "kurnik-x7k2p-", []string{"san", "nfs_share"}); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"kurnik-x7k2p-capmox", "kurnik-x7k2p-csi", "kurnik-x7k2p-ccm"} {
		if !f.groups[g] {
			t.Errorf("group %s missing: %v", g, f.groups)
		}
	}
	for k, prop := range map[string]string{
		"kurnik-x7k2p-capmox / kurnik-x7k2p-audit":                 "0",
		"kurnik-x7k2p-capmox /nodes kurnik-x7k2p-audit":            "1", // corrected
		"kurnik-x7k2p-storage-san /storage/san kurnik-x7k2p-space": "1",
		// Proxmox storage IDs may hold "_" or ".".
		"kurnik-x7k2p-storage-nfs_share /storage/nfs_share kurnik-x7k2p-space": "1",
	} {
		if f.acls[k] != prop {
			t.Errorf("group grant %s: propagate %q, want %q", k, f.acls[k], prop)
		}
	}
	if len(f.acls) != 4 || !f.groups["kurnik-x7k2p-storage-san"] || !f.groups["kurnik-x7k2p-storage-nfs_share"] {
		t.Errorf("group grants %v", f.acls)
	}
	if !f.pools["kurnik-x7k2p"] {
		t.Errorf("parent pool missing: %v", f.pools)
	}
	for id, privs := range installationRoles("kurnik-x7k2p-") {
		if !samePrivs(f.roles[id], privs) {
			t.Errorf("role %s = %q, want %q", id, f.roles[id], privs)
		}
	}
	if f.roleChanges != 1 {
		t.Errorf("%d role changes, want 1 (space)", f.roleChanges)
	}
	creates, changes := f.creates, f.roleChanges
	if err := c.EnsureInstallation(ctx, "kurnik-x7k2p-", []string{"san", "nfs_share"}); err != nil {
		t.Fatal(err)
	}
	if f.creates != creates || f.roleChanges != changes {
		t.Errorf("second run changed Proxmox: %d creates, %d role changes", f.creates-creates, f.roleChanges-changes)
	}
}
