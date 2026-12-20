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
	"reflect"
	"slices"
	"strings"
	"testing"
)

// uninstallPVE holds the objects ListInstallation reads and records every
// DELETE in order.
type uninstallPVE struct {
	lists   map[string][]map[string]any // GET path -> entries
	members map[string]int              // pool -> member count
	content []string                    // volids on storage kurnik-x7k2p-bs-1
	rules   int                         // rules in firewall group kurnik-x7k2p-4lrni
	offline bool                        // node pve1 is offline
	noNode  bool                        // the storage is on no node /cluster/resources lists
	deleted []string
}

func (f *uninstallPVE) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json"))
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	if r.Method == http.MethodDelete {
		if p == "/pools" {
			p += "?" + r.Form.Get("poolid")
		}
		f.deleted = append(f.deleted, p)
		reply(nil)
		return
	}
	switch {
	case p == "/pools" && r.Form.Get("poolid") != "":
		id := r.Form.Get("poolid")
		reply([]map[string]any{{"poolid": id, "members": make([]map[string]any, f.members[id])}})
	case p == "/cluster/resources":
		status := "online"
		if f.offline {
			status = "offline"
		}
		res := []map[string]any{{"type": "node", "node": "pve1", "status": status}}
		if !f.noNode {
			res = append(res, map[string]any{"type": "storage", "storage": "kurnik-x7k2p-bs-1", "node": "pve1"})
		}
		reply(res)
	case p == "/nodes/pve1/storage/kurnik-x7k2p-bs-1/content":
		out := make([]map[string]any, 0, len(f.content))
		for _, v := range f.content {
			out = append(out, map[string]any{"volid": v})
		}
		reply(out)
	case p == "/cluster/firewall/groups/kurnik-x7k2p-4lrni":
		out := make([]map[string]any, 0, f.rules)
		for i := range f.rules {
			out = append(out, map[string]any{"pos": i})
		}
		reply(out)
	case f.lists[p] != nil:
		reply(f.lists[p])
	default:
		http.Error(w, `{"message":"no such path"}`, http.StatusNotImplemented)
	}
}

func newUninstallPVE(t *testing.T) (*uninstallPVE, *Client) {
	t.Helper()
	names := func(field string, ns ...string) []map[string]any {
		out := make([]map[string]any, 0, len(ns))
		for _, n := range ns {
			out = append(out, map[string]any{field: n})
		}
		return out
	}
	f := &uninstallPVE{members: map[string]int{}, rules: 2, lists: map[string][]map[string]any{
		"/access/users": names("userid", "kurnik-x7k2p-platform@pve", "svc-backup@pve",
			"kurnik-x7k2pq-platform@pve", "root@pam"),
		"/access/groups":           names("groupid", "kurnik-x7k2p-capmox", "kurnik-x7k2p-storage-san", "dev"),
		"/access/roles":            names("roleid", "kurnik-x7k2p-platform", "kurnik-x7k2p-audit", "PVEAdmin"),
		"/storage":                 names("storage", "kurnik-x7k2p-bs-1", "san", "local"),
		"/pools":                   names("poolid", "kurnik-x7k2p", "kurnik-x7k2p/volume_owners", "kurnik-x7k2p-legacy",
			"kurnik-x7k2pq", "kurnik-x7k2pq/sub", "dev", "kurnik-images"),
		"/cluster/firewall/groups": names("group", "kurnik-x7k2p-4lrni", "int"),
		"/cluster/firewall/ipset":  names("name", "kurnik-x7k2p-tenants", "dev-hosts"),
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	g := testGuard()
	g.Install = true
	return f, &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: g}
}

func TestListInstallationTakesOnlyItsOwn(t *testing.T) {
	_, c := newUninstallPVE(t)
	o, err := c.ListInstallation(context.Background(), "kurnik-x7k2p-")
	if err != nil {
		t.Fatal(err)
	}
	want := InstallationObjects{
		Users:          []string{"kurnik-x7k2p-platform@pve"},
		Groups:         []string{"kurnik-x7k2p-capmox", "kurnik-x7k2p-storage-san"},
		Roles:          []string{"kurnik-x7k2p-audit", "kurnik-x7k2p-platform"},
		Storages:       []string{"kurnik-x7k2p-bs-1"},
		Pools:          []string{"kurnik-x7k2p", "kurnik-x7k2p-legacy", "kurnik-x7k2p/volume_owners"},
		FirewallGroups: []string{"kurnik-x7k2p-4lrni"},
		IPSets:         []string{"kurnik-x7k2p-tenants"},
	}
	if !reflect.DeepEqual(o, want) {
		t.Fatalf("got %+v\nwant %+v", o, want)
	}
	if _, err := c.ListInstallation(context.Background(), "kurnik-"); err == nil {
		t.Error("listed with a prefix that is no installation's")
	}
}

func TestDeleteInstallationOrder(t *testing.T) {
	f, c := newUninstallPVE(t)
	ctx := context.Background()
	o, err := c.ListInstallation(ctx, "kurnik-x7k2p-")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteInstallation(ctx, o); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/access/users/kurnik-x7k2p-platform@pve",
		"/access/groups/kurnik-x7k2p-capmox", "/access/groups/kurnik-x7k2p-storage-san",
		"/storage/kurnik-x7k2p-bs-1",
		"/cluster/firewall/groups/kurnik-x7k2p-4lrni/1", "/cluster/firewall/groups/kurnik-x7k2p-4lrni/0",
		"/cluster/firewall/groups/kurnik-x7k2p-4lrni",
		"/cluster/firewall/ipset/kurnik-x7k2p-tenants",
		"/pools?kurnik-x7k2p/volume_owners", "/pools?kurnik-x7k2p", "/pools?kurnik-x7k2p-legacy",
		"/access/roles/kurnik-x7k2p-audit", "/access/roles/kurnik-x7k2p-platform",
	}
	if !slices.Equal(f.deleted, want) {
		t.Fatalf("deleted\n%v\nwant\n%v", f.deleted, want)
	}
}

// A pool with members, a storage with volumes or one whose content cannot
// be read, or a user kurnik does not make: nothing is deleted.
func TestDeleteInstallationKeepsWhatIsInUse(t *testing.T) {
	for name, set := range map[string]func(*uninstallPVE){
		"pool member":     func(f *uninstallPVE) { f.members["kurnik-x7k2p/volume_owners"] = 1 },
		"storage volume":  func(f *uninstallPVE) { f.content = []string{"kurnik-x7k2p-bs-1:iso/web-cp.iso"} },
		"storage no node": func(f *uninstallPVE) { f.noNode = true },
		"node offline":    func(f *uninstallPVE) { f.offline = true },
		"foreign realm": func(f *uninstallPVE) {
			f.lists["/access/users"] = append(f.lists["/access/users"], map[string]any{"userid": "kurnik-x7k2p-x@pam"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newUninstallPVE(t)
			set(f)
			ctx := context.Background()
			o, err := c.ListInstallation(ctx, "kurnik-x7k2p-")
			if err != nil {
				t.Fatal(err)
			}
			err = c.DeleteInstallation(ctx, o)
			if err == nil || !strings.Contains(err.Error(), "deleted nothing") {
				t.Fatalf("err = %v", err)
			}
			if len(f.deleted) > 0 {
				t.Fatalf("deleted %v", f.deleted)
			}
		})
	}
}
