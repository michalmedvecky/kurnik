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
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakePVE is a small Proxmox with VMs (one config each) and volumes, which
// frees a volume when an unused disk holding it is deleted.
type fakePVE struct {
	mu      sync.Mutex
	vms     map[int]*fakeVM
	volumes map[string]bool // volid on the shared storage "san"
	calls   []string        // "METHOD path"
}

type fakeVM struct {
	name, node, pool, tags string
	cfg                    map[string]string
}

func (f *fakePVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/api2/json")
	f.calls = append(f.calls, r.Method+" "+p)
	_ = r.ParseForm()
	reply := func(v any) {
		b, _ := json.Marshal(map[string]any{"data": v})
		_, _ = w.Write(b)
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/cluster/resources":
		out := make([]map[string]any, 0, len(f.vms))
		for id, vm := range f.vms {
			out = append(out, map[string]any{"type": "qemu", "vmid": id, "name": vm.name, "node": vm.node,
				"pool": vm.pool, "tags": vm.tags})
		}
		reply(out)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "qemu":
		id := atoi(r.Form.Get("vmid"))
		f.vms[id] = &fakeVM{name: r.Form.Get("name"), node: parts[1], pool: r.Form.Get("pool"),
			tags: r.Form.Get("tags"), cfg: map[string]string{}}
		reply(nil)
	case len(parts) >= 4 && parts[2] == "qemu":
		vm := f.vms[atoi(parts[3])]
		if vm == nil {
			http.Error(w, `{"message":"VM does not exist"}`, http.StatusInternalServerError)
			return
		}
		switch {
		case len(parts) == 5 && parts[4] == "migrate":
			vm.node = r.Form.Get("target")
			reply(nil)
		case len(parts) == 5 && parts[4] == "config" && r.Method == http.MethodGet:
			reply(vm.cfg)
		case len(parts) == 5 && parts[4] == "config":
			if d := r.Form.Get("delete"); d != "" {
				delete(f.volumes, vm.cfg[d])
				delete(vm.cfg, d)
			}
			for k := range r.Form {
				if strings.HasPrefix(k, "unused") {
					if !f.volumes[r.Form.Get(k)] {
						http.Error(w, `{"message":"volume does not exist"}`, http.StatusInternalServerError)
						return
					}
					vm.cfg[k] = r.Form.Get(k)
				}
			}
			reply(nil)
		case len(parts) == 4 && r.Method == http.MethodDelete:
			delete(f.vms, atoi(parts[3]))
			reply(nil)
		}
	case len(parts) == 5 && parts[4] == "content":
		var out []map[string]any
		for v := range f.volumes {
			out = append(out, map[string]any{"volid": v, "vmid": atoi(strings.Split(strings.TrimPrefix(v, "san:vm-"), "-")[0])})
		}
		reply(out)
	default:
		http.Error(w, "unexpected "+r.Method+" "+p, http.StatusNotImplemented)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func newFakePVE(t *testing.T) (*fakePVE, *Client) {
	f := &fakePVE{vms: map[int]*fakeVM{}, volumes: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
}

func TestPlaceholderLifecycle(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	p := Placeholder{VMID: 104900, Name: PlaceholderName("kurnik-x7k2p-", "team-a", "web"),
		Pool: "kurnik-x7k2p-team-a", Tag: "kurnik-x7k2p"}
	if err := c.EnsurePlaceholder(ctx, "pve1", p); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsurePlaceholder(ctx, "pve1", p); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	vm := f.vms[104900]
	if vm == nil || vm.name != "kurnik-x7k2p-team-a-web-volumes" || vm.pool != p.Pool || vm.tags != "kurnik-x7k2p;kurnik-volumes" {
		t.Fatalf("placeholder = %+v", vm)
	}

	f.volumes["san:vm-104900-pvc-1"] = true
	f.volumes["san:vm-104900-pvc-2"] = true
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "", "san:vm-104900-pvc-1"); err != nil {
		t.Fatal(err)
	}
	if f.volumes["san:vm-104900-pvc-1"] || !f.volumes["san:vm-104900-pvc-2"] || len(vm.cfg) != 0 {
		t.Fatalf("after delete: volumes %v, config %v", f.volumes, vm.cfg)
	}
	// Gone already: no error.
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "", "san:vm-104900-pvc-1"); err != nil {
		t.Errorf("deleting a gone volume: %v", err)
	}
	// Another owner's volume is refused before any call.
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "", "san:vm-2001-disk-0"); err == nil {
		t.Error("deleted a volume of another VMID")
	}
	// A node-local volume moves the placeholder to its node first.
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "pve2", "san:vm-104900-pvc-2"); err != nil {
		t.Fatal(err)
	}
	if vm.node != "pve2" || f.volumes["san:vm-104900-pvc-2"] {
		t.Fatalf("node %s, volumes %v", vm.node, f.volumes)
	}

	f.volumes["san:vm-104900-pvc-3"] = true
	deleted, err := c.DeletePlaceholder(ctx, 104900, p.Tag, []string{"san"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"san:vm-104900-pvc-3"}) || f.vms[104900] != nil {
		t.Fatalf("deleted %v, VM left: %v", deleted, f.vms[104900] != nil)
	}
	if !slices.Contains(f.calls, "DELETE /nodes/pve2/qemu/104900") {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestPlaceholderRefusesForeignVM(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	f.vms[104901] = &fakeVM{name: "someones-vm", node: "pve1", pool: "kurnik-x7k2p-team-a", cfg: map[string]string{}}
	p := Placeholder{VMID: 104901, Name: "kurnik-x7k2p-team-a-web-volumes", Pool: "kurnik-x7k2p-team-a", Tag: "kurnik-x7k2p"}
	if err := c.EnsurePlaceholder(ctx, "pve1", p); !errors.Is(err, ErrForeignVM) {
		t.Errorf("ensure over a foreign VM: %v", err)
	}
	if _, err := c.DeletePlaceholder(ctx, 104901, p.Tag, []string{"san"}); !errors.Is(err, ErrForeignVM) {
		t.Errorf("delete of a foreign VM: %v", err)
	}
	if f.vms[104901] == nil {
		t.Error("the foreign VM was deleted")
	}
}

func TestPlaceholderName(t *testing.T) {
	long := PlaceholderName("kurnik-x7k2p-", strings.Repeat("t", 30), strings.Repeat("c", 30))
	other := PlaceholderName("kurnik-x7k2p-", strings.Repeat("t", 30), strings.Repeat("c", 29)+"d")
	if len(long) > 63 || long == other {
		t.Errorf("long names %q and %q", long, other)
	}
}

func TestGuardUnusedVolumeOfOwnVMOnly(t *testing.T) {
	g := testGuard()
	path := "/nodes/pve1/qemu/104900/config"
	if err := g.Check(http.MethodPut, path, v("unused0", "san:vm-104900-pvc-1")); err != nil {
		t.Errorf("own volume refused: %v", err)
	}
	for _, vol := range []string{"san:vm-104901-pvc-1", "san:vm-2001-disk-0", "san:iso/x.iso"} {
		if err := g.Check(http.MethodPut, path, v("unused0", vol)); err == nil {
			t.Errorf("unused0=%s allowed", vol)
		}
	}
}
