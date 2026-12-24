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
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakePVE is a small Proxmox with nodes, VMs (one config each) and volumes,
// which frees a volume when an unused disk holding it is deleted. Storage
// "san" is shared; "local" is on each node, its volumes keyed by node.
type fakePVE struct {
	mu      sync.Mutex
	nodes   map[string]bool // name: online
	pools   map[string]bool
	vms     map[int]*fakeVM
	volumes map[string]bool // "san:..." or "<node>/local:..."
	seesAll bool            // the token has rights on every volume, also of no VM
	calls   []string        // "METHOD path"
	// putErr, when set, answers the next config PUT that adds a disk.
	putErr string
}

type fakeVM struct {
	name, node, pool, tags string
	cfgName                string // the name in its configuration; listed as name unless lagging
	cfg                    map[string]string
	desc                   string
}

// vol is the key of volid as seen from node.
func vol(node, volid string) string {
	if strings.HasPrefix(volid, "local:") {
		return node + "/" + volid
	}
	return volid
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
	fail := func(msg string) {
		http.Error(w, `{"message":"`+msg+`"}`, http.StatusInternalServerError)
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/cluster/resources":
		out := make([]map[string]any, 0, len(f.vms))
		for n, up := range f.nodes {
			out = append(out, map[string]any{"type": "node", "node": n, "status": map[bool]string{true: "online", false: "offline"}[up]},
				map[string]any{"type": "storage", "storage": "san", "node": n, "shared": 1},
				map[string]any{"type": "storage", "storage": "local", "node": n, "shared": 0})
		}
		for id, vm := range f.vms {
			out = append(out, map[string]any{"type": "qemu", "vmid": id, "name": vm.name, "node": vm.node,
				"pool": vm.pool, "tags": vm.tags})
		}
		reply(out)
	case p == "/pools":
		f.poolsAPI(r, reply, fail)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "qemu":
		id := atoi(r.Form.Get("vmid"))
		if !f.pools[r.Form.Get("pool")] {
			http.Error(w, `{"message":"pool does not exist"}`, http.StatusInternalServerError)
			return
		}
		if r.Form.Has("tags") {
			// Proxmox checks a new VM's tags on /vms/<id>, which the
			// narrow platform role does not reach before the VM is in
			// its pool.
			http.Error(w, `{"message":"Permission check failed (/vms/`+r.Form.Get("vmid")+`, VM.Config.Options)"}`,
				http.StatusForbidden)
			return
		}
		f.vms[id] = &fakeVM{name: r.Form.Get("name"), cfgName: r.Form.Get("name"), node: parts[1], pool: r.Form.Get("pool"),
			tags: r.Form.Get("tags"), cfg: map[string]string{}, desc: r.Form.Get("description")}
		reply(nil)
	case len(parts) >= 4 && parts[2] == "qemu":
		f.qemu(r, parts, reply, fail)
	case len(parts) == 5 && parts[4] == "content":
		reply(f.content(r, parts))
	default:
		http.Error(w, "unexpected "+r.Method+" "+p, http.StatusNotImplemented)
	}
}

// poolsAPI serves /pools as Proxmox VE 8.1 and later do, with the pool's ID
// in the poolid parameter: a nested pool needs its parent, and a pool with
// sub-pools cannot be deleted.
func (f *fakePVE) poolsAPI(r *http.Request, reply func(any), fail func(string)) {
	id := r.Form.Get("poolid")
	if r.Method == http.MethodDelete {
		id = r.URL.Query().Get("poolid")
	}
	parent, _, nested := strings.Cut(id, "/")
	switch r.Method {
	case http.MethodGet:
		if !f.pools[id] {
			fail("pool '" + id + "' does not exist")
			return
		}
		members := []map[string]any{}
		for vmid, vm := range f.vms {
			if vm.pool == id {
				members = append(members, map[string]any{"type": "qemu", "vmid": vmid})
			}
		}
		reply([]map[string]any{{"poolid": id, "members": members}})
	case http.MethodPost:
		if nested && !f.pools[parent] {
			fail("parent '" + parent + "' does not exist")
			return
		}
		f.pools[id] = true
		reply(nil)
	case http.MethodPut:
		if !f.pools[id] {
			fail("pool '" + id + "' does not exist")
			return
		}
		for s := range strings.SplitSeq(r.Form.Get("vms"), ",") {
			vm := f.vms[atoi(s)]
			switch {
			case vm == nil:
				fail("no such VM " + s)
				return
			case vm.pool != "" && r.Form.Get("allow-move") != "1":
				fail("VM " + s + " is already a pool member")
				return
			}
			vm.pool = id
		}
		reply(nil)
	case http.MethodDelete:
		for other := range f.pools {
			if strings.HasPrefix(other, id+"/") {
				fail("pool '" + id + "' is not empty (contains sub-pools)")
				return
			}
		}
		for _, vm := range f.vms {
			if vm.pool == id {
				fail("pool '" + id + "' is not empty")
				return
			}
		}
		delete(f.pools, id)
		reply(nil)
	}
}

func (f *fakePVE) qemu(r *http.Request, parts []string, reply func(any), fail func(string)) {
	vm := f.vms[atoi(parts[3])]
	if vm == nil || vm.node != parts[1] {
		fail("VM does not exist")
		return
	}
	switch {
	case len(parts) == 5 && parts[4] == "migrate":
		vm.node = r.Form.Get("target")
		reply(nil)
	case len(parts) == 5 && parts[4] == "config" && r.Method == http.MethodGet:
		cfg := map[string]string{"name": vm.cfgName, "tags": vm.tags, "description": vm.desc + "\n"}
		maps.Copy(cfg, vm.cfg)
		reply(cfg)
	case len(parts) == 5 && parts[4] == "config":
		if d := r.Form.Get("delete"); d != "" {
			delete(f.volumes, vol(vm.node, vm.cfg[d]))
			delete(vm.cfg, d)
		}
		if tags, ok := r.Form["tags"]; ok {
			vm.tags = tags[0]
		}
		if desc, ok := r.Form["description"]; ok {
			vm.desc = desc[0]
		}
		for k := range r.Form {
			if strings.HasPrefix(k, "unused") {
				if f.putErr != "" {
					fail(f.putErr)
					f.putErr = ""
					return
				}
				if !f.volumes[vol(vm.node, r.Form.Get(k))] {
					fail("volume does not exist")
					return
				}
				vm.cfg[k] = r.Form.Get(k)
			}
		}
		reply(nil)
	case len(parts) == 4 && r.Method == http.MethodDelete:
		for _, v := range vm.cfg {
			delete(f.volumes, vol(vm.node, v))
		}
		delete(f.vms, atoi(parts[3]))
		reply(nil)
	}
}

func (f *fakePVE) content(r *http.Request, parts []string) []map[string]any {
	var out []map[string]any
	for k := range f.volumes {
		node, volid, local := strings.Cut(k, "/local:")
		switch {
		case local && node == parts[1] && parts[3] == "local":
			volid = "local:" + volid
		case !local && parts[3] == "san" && strings.HasPrefix(k, "san:"):
			volid = k
		default:
			continue
		}
		owner, _ := VolumeOwner(volid)
		if f.vms[owner] == nil && !f.seesAll {
			continue // the narrow platform token has no right on such a volume
		}
		if id := r.Form.Get("vmid"); id == "" || owner == atoi(id) {
			out = append(out, map[string]any{"volid": volid, "vmid": owner, "size": 1 << 30})
		}
	}
	return out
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
	f := &fakePVE{nodes: map[string]bool{"pve1": true, "pve2": true}, pools: map[string]bool{},
		vms: map[int]*fakeVM{}, volumes: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{BaseURL: srv.URL, HTTP: srv.Client(), Guard: testGuard()}
}

var (
	testNodes    = []string{"pve1", "pve2"}
	testStorages = []string{"san", "local"}
	testPH       = Placeholder{VMID: 104900, Name: PlaceholderName("kurnik-x7k2p-", "team-a", "web"),
		Pool: VolumeOwnerPool("kurnik-x7k2p-"), Tag: "kurnik-x7k2p"}
)

func TestPlaceholderLifecycle(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	p := testPH
	f.nodes["pve1"] = false // made on the first node that is online
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, p, false); err != nil {
		t.Fatal(err)
	}
	f.nodes["pve1"] = true
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, p, false); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	vm := f.vms[104900]
	if vm == nil || vm.name != "kurnik-x7k2p-team-a-web-volumes" || vm.pool != "kurnik-x7k2p/volume_owners" ||
		vm.tags != "kurnik-x7k2p;kurnik-volumes" || vm.node != "pve2" || !f.pools[vm.pool] {
		t.Fatalf("placeholder = %+v, pools %v", vm, f.pools)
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
	// Refused by Proxmox for another reason while the volume exists: an error.
	f.putErr = "permission check failed"
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "", "san:vm-104900-pvc-2"); err == nil {
		t.Error("a refused change was taken for a gone volume")
	}
	// Another owner's volume, or a linked clone's, is refused before any call.
	for _, v := range []string{"san:vm-2001-disk-0", "san:base-104900-disk-0/vm-104901-disk-0", "san:104901/vm-104900-disk-0.raw"} {
		if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "", v); err == nil {
			t.Errorf("deleted %s", v)
		}
	}
	// A node-local volume moves the placeholder to its node first; a file
	// storage names it <vmid>/vm-<vmid>-...
	f.volumes["pve1/local:104900/vm-104900-pvc-4.raw"] = true
	if err := c.DeleteThroughPlaceholder(ctx, 104900, p.Tag, "pve1", "local:104900/vm-104900-pvc-4.raw"); err != nil {
		t.Fatal(err)
	}
	if vm.node != "pve1" || f.volumes["pve1/local:104900/vm-104900-pvc-4.raw"] {
		t.Fatalf("node %s, volumes %v", vm.node, f.volumes)
	}

	f.volumes["san:vm-104900-pvc-3"] = true
	f.volumes["pve2/local:vm-104900-pvc-5"] = true
	f.volumes["pve2/local:vm-104999-pvc-1"] = true // another cluster's
	deleted, _, err := c.DeletePlaceholder(ctx, p, testNodes, []string{"san", "local"}, true, removeAll)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(deleted)
	if !slices.Equal(deleted, []string{"local:vm-104900-pvc-5", "san:vm-104900-pvc-2", "san:vm-104900-pvc-3"}) || f.vms[104900] != nil {
		t.Fatalf("deleted %v, VM left: %v", deleted, f.vms[104900] != nil)
	}
	if !f.volumes["pve2/local:vm-104999-pvc-1"] {
		t.Error("another cluster's volume was deleted")
	}
	if f.pools[p.Pool] {
		t.Error("the placeholders' pool is left without placeholders")
	}
	for _, call := range f.calls {
		if strings.Contains(call, "destroy-unreferenced") {
			t.Errorf("call %s", call)
		}
	}
}

// A placeholder made before parent pools sits in the flat pool
// kurnik-<ID>-volume_owners: it still deletes volumes there, and the next
// ensure moves it under the parent pool and removes the emptied flat pool.
func TestPlaceholderMovesFromLegacyPool(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	legacy := "kurnik-x7k2p-volume_owners"
	f.pools[legacy] = true
	f.vms[104900] = &fakeVM{name: testPH.Name, cfgName: testPH.Name, node: "pve1", pool: legacy,
		tags: "kurnik-x7k2p;kurnik-volumes", cfg: map[string]string{}}
	f.volumes["san:vm-104900-pvc-1"] = true
	if err := c.DeleteThroughPlaceholder(ctx, 104900, testPH.Tag, "", "san:vm-104900-pvc-1"); err != nil {
		t.Fatalf("deleting through a placeholder in the flat pool: %v", err)
	}
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil {
		t.Fatal(err)
	}
	if vm := f.vms[104900]; vm.pool != testPH.Pool || f.pools[legacy] || !f.pools["kurnik-x7k2p"] {
		t.Fatalf("pool %q, pools %v", vm.pool, f.pools)
	}
	if _, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"san"}, true, removeAll); err != nil {
		t.Fatal(err)
	}
	if f.pools[testPH.Pool] || !f.pools["kurnik-x7k2p"] {
		t.Errorf("pools after the last placeholder: %v (the parent pool stays)", f.pools)
	}
}

// A placeholder deleted by hand is made again to delete what it owned.
func TestDeletePlaceholderRemakesMissing(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	if deleted, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"san"}, true, removeAll); err != nil || len(deleted) != 0 || len(f.vms) != 0 {
		t.Fatalf("nothing to delete: %v, %v, VMs %v", deleted, err, f.vms)
	}
	f.volumes["san:vm-104900-pvc-1"] = true
	deleted, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"san"}, true, removeAll)
	if err != nil || !slices.Equal(deleted, []string{"san:vm-104900-pvc-1"}) || len(f.volumes) != 0 || len(f.vms) != 0 {
		t.Fatalf("deleted %v, %v; volumes %v, VMs %v", deleted, err, f.volumes, f.vms)
	}
}

// An offline node that holds a node-local storage stops the deletion, so no
// volume is left behind unseen.
func TestDeletePlaceholderWaitsForOfflineNode(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil {
		t.Fatal(err)
	}
	f.nodes["pve2"] = false
	if _, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"local"}, true, removeAll); err == nil || f.vms[104900] == nil {
		t.Fatalf("deleted with a node offline: %v", err)
	}
}

// The placeholder does not move while it holds an unused disk, nor to an
// offline node.
func TestPlaceholderMoveRefused(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil {
		t.Fatal(err)
	}
	f.vms[104900].cfg["unused0"] = "san:vm-104900-pvc-9"
	f.volumes["pve2/local:vm-104900-pvc-1"] = true
	if err := c.DeleteThroughPlaceholder(ctx, 104900, testPH.Tag, "pve2", "local:vm-104900-pvc-1"); err == nil {
		t.Error("moved with an unused disk")
	}
	delete(f.vms[104900].cfg, "unused0")
	f.nodes["pve2"] = false
	if err := c.DeleteThroughPlaceholder(ctx, 104900, testPH.Tag, "pve2", "local:vm-104900-pvc-1"); err == nil {
		t.Error("moved to an offline node")
	}
	if f.vms[104900].node != "pve1" {
		t.Errorf("placeholder on %s", f.vms[104900].node)
	}
}

func TestPlaceholderRefusesForeignVM(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	for name, vm := range map[string]*fakeVM{
		"other name": {name: "someones-vm", node: "pve1", pool: testPH.Pool, tags: "kurnik-x7k2p;kurnik-volumes"},
		// A tenant's CAPMOX token may create any VMID in its own pool, with any name and tags.
		"tenant pool": {name: testPH.Name, node: "pve1", pool: "kurnik-x7k2p-team-a", tags: "kurnik-x7k2p;kurnik-volumes"},
	} {
		vm.cfg = map[string]string{}
		f.vms[104900] = vm
		if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); !errors.Is(err, ErrForeignVM) {
			t.Errorf("%s: ensure over a foreign VM: %v", name, err)
		}
		if _, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"san"}, true, removeAll); !errors.Is(err, ErrForeignVM) {
			t.Errorf("%s: delete of a foreign VM: %v", name, err)
		}
		if f.vms[104900] == nil {
			t.Errorf("%s: the foreign VM was deleted", name)
		}
	}
	// Just made: listed in its pool with its tags, but without its name yet.
	f.vms[104900] = &fakeVM{node: "pve1", pool: testPH.Pool, tags: "kurnik-x7k2p;kurnik-volumes",
		cfgName: testPH.Name, cfg: map[string]string{}}
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil {
		t.Errorf("listing without the name yet: %v", err)
	}
	// Made, but its tagging failed: tagged now.
	f.vms[104900] = &fakeVM{name: testPH.Name, node: "pve1", pool: testPH.Pool, cfgName: testPH.Name,
		cfg: map[string]string{}}
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil ||
		f.vms[104900].tags != "kurnik-x7k2p;kurnik-volumes" {
		t.Errorf("untagged placeholder: %v, tags %q", err, f.vms[104900].tags)
	}
}

// A new cluster does not inherit volumes an earlier one left on its VMID.
func TestPlaceholderRefusesOrphanVolumes(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	f.seesAll = true
	f.volumes["pve2/local:vm-104900-pvc-old"] = true
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); !errors.Is(err, ErrOrphanVolumes) {
		t.Fatalf("ensure over orphan volumes: %v", err)
	}
	if len(f.vms) != 0 {
		t.Error("placeholder made over orphan volumes")
	} // A cluster that ran a CSI controller before placeholders existed
	// keeps its volumes.
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, true); err != nil || f.vms[104900] == nil {
		t.Fatalf("adopting: %v", err)
	}
	if !f.volumes["pve2/local:vm-104900-pvc-old"] {
		t.Error("an adopted volume was deleted")
	}
}

// Volumes the placeholder reaches where it is go first: a leftover unused
// disk there would keep it from moving.
func TestDeletePlaceholderStartsWhereItIs(t *testing.T) {
	ctx := context.Background()
	f, c := newFakePVE(t)
	if err := c.EnsurePlaceholder(ctx, testNodes, testStorages, testPH, false); err != nil {
		t.Fatal(err)
	}
	f.vms[104900].node = "pve2"
	f.volumes["pve1/local:vm-104900-pvc-a"] = true
	f.volumes["pve2/local:vm-104900-pvc-b"] = true
	f.vms[104900].cfg["unused0"] = "local:vm-104900-pvc-b" // left by a pass that stopped
	deleted, _, err := c.DeletePlaceholder(ctx, testPH, testNodes, []string{"local"}, true, removeAll)
	if err != nil || len(deleted) != 2 || len(f.volumes) != 0 || len(f.vms) != 0 {
		t.Fatalf("deleted %v, %v; volumes %v", deleted, err, f.volumes)
	}
}

func removeAll(string) bool { return true }

// A volume that stays keeps its owner, also one that was deleted by hand.
func TestDeletePlaceholderKeepsVolumes(t *testing.T) {
	f, c := newFakePVE(t)
	const kept, gone = "san:vm-104900-pvc-kept", "san:vm-104900-pvc-gone"
	f.volumes[kept], f.volumes[gone] = true, true
	for range 2 {
		deleted, stay, err := c.DeletePlaceholder(t.Context(), testPH, testNodes, []string{"san"}, true, func(v string) bool { return v == gone })
		if err != nil || !slices.Equal(stay, []OwnedVolume{{VolID: kept, Size: 1 << 30}}) || !f.volumes[kept] || f.volumes[gone] ||
			f.vms[104900] == nil {
			t.Fatalf("deleted %v, stay %v, %v; volumes %v, VMs %v", deleted, stay, err, f.volumes, f.vms)
		}
	}
	if _, stay, err := c.DeletePlaceholder(t.Context(), testPH, testNodes, []string{"san"}, true, removeAll); err != nil || len(stay) != 0 ||
		len(f.volumes) != 0 || len(f.vms) != 0 {
		t.Errorf("stay %v, %v; volumes %v, VMs %v", stay, err, f.volumes, f.vms)
	}
}

// One name on two nodes: neither goes, whatever remove says of the name.
func TestDeletePlaceholderKeepsAmbiguousVolumes(t *testing.T) {
	f, c := newFakePVE(t)
	f.volumes["pve1/local:vm-104900-pvc-a"], f.volumes["pve2/local:vm-104900-pvc-a"] = true, true
	deleted, stay, err := c.DeletePlaceholder(t.Context(), testPH, testNodes, []string{"local"}, true, removeAll)
	if err != nil || len(deleted) != 0 || len(stay) != 2 || len(f.volumes) != 2 {
		t.Errorf("deleted %v, stay %v, %v", deleted, stay, err)
	}
}

// UIDs tell a cluster's placeholder from that of an earlier one of its name.
func TestPlaceholderOwner(t *testing.T) {
	f, c := newFakePVE(t)
	p := testPH
	p.Owner = PlaceholderOwner{Tenant: "team-a", TenantUID: "t-1", Cluster: "web", ClusterUID: "c-1"}
	ensure := func(p Placeholder, adopt bool) error {
		return c.EnsurePlaceholder(t.Context(), testNodes, []string{"san"}, p, adopt)
	}
	owner := func() PlaceholderOwner {
		t.Helper()
		res, err := c.Resources(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		o, err := c.OwnerOfPlaceholder(t.Context(), *vmOf(res, p.VMID))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if err := ensure(testPH, false); err != nil || owner() != (PlaceholderOwner{}) {
		t.Fatalf("%v, owner %+v", err, owner())
	}
	// One from before kurnik wrote the owner down gets it.
	if err := ensure(p, false); err != nil || owner() != p.Owner {
		t.Fatalf("%v, owner %+v", err, owner())
	}
	later := p
	later.Owner.ClusterUID = "c-2"
	if err := ensure(later, false); !errors.Is(err, ErrForeignVM) || owner() != p.Owner {
		t.Errorf("a new cluster took the placeholder of an earlier one: %v, %+v", err, owner())
	}
	// A cluster that moved to another management cluster keeps its volumes.
	if err := ensure(later, true); err != nil || owner() != later.Owner {
		t.Errorf("%v, owner %+v", err, owner())
	}

	// On a lost storage: the VM stays for good.
	if err := c.MarkLostVolumes(t.Context(), testNodes, []string{"san"}, testPH, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.DeletePlaceholder(t.Context(), testPH, testNodes, []string{"san"}, true, removeAll); err != nil || f.vms[p.VMID] == nil {
		t.Errorf("%v, VMs %v", err, f.vms)
	}
	if err := ensure(later, false); err != nil {
		t.Errorf("a marked placeholder is not recognised: %v", err)
	}
}

// Volumes on a VMID without a VM do not show until the placeholder is there: a
// new cluster must not get them, nor may anyone take them for gone.
func TestHiddenVolumes(t *testing.T) {
	f, c := newFakePVE(t)
	const old = "san:vm-104900-pvc-old"
	f.volumes[old] = true
	p := testPH
	p.Owner = PlaceholderOwner{Tenant: "team-a", TenantUID: "t-1", Cluster: "web", ClusterUID: "c-1"}
	for i := range 3 {
		if err := c.EnsurePlaceholder(t.Context(), testNodes, []string{"san"}, p, false); !errors.Is(err, ErrOrphanVolumes) {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if vm := f.vms[p.VMID]; vm == nil || !strings.Contains(vm.tags, TagUnknownVolumes) || strings.Contains(vm.desc, "c-1") {
		t.Errorf("placeholder %+v", vm)
	}
	// A pass that stopped before it had looked is no way around that.
	f.vms[p.VMID].tags = "kurnik-x7k2p;kurnik-volumes"
	if err := c.EnsurePlaceholder(t.Context(), testNodes, []string{"san"}, p, false); !errors.Is(err, ErrOrphanVolumes) {
		t.Error(err)
	}

	// Nor are the deletion of that cluster, a storage given up as lost, and a
	// deletion that claims to know better. The same without the first pass.
	for i, before := range []func(){func() {}, func() { delete(f.vms, p.VMID) }} {
		before()
		if _, stay, err := c.DeletePlaceholder(t.Context(), p, testNodes, []string{"san"}, false, removeAll); !errors.Is(err, ErrOrphanVolumes) || stay != nil {
			t.Errorf("%d: stay %v, %v", i, stay, err)
		}
		if err := c.MarkLostVolumes(t.Context(), testNodes, []string{"san"}, p, false); !errors.Is(err, ErrOrphanVolumes) {
			t.Errorf("%d: %v", i, err)
		}
		if err := c.EnsurePlaceholder(t.Context(), testNodes, []string{"san"}, p, true); !errors.Is(err, ErrOrphanVolumes) {
			t.Errorf("%d: %v", i, err)
		}
		if err := c.DeleteThroughPlaceholder(t.Context(), p.VMID, p.Tag, "", old); !errors.Is(err, ErrOrphanVolumes) {
			t.Errorf("%d: %v", i, err)
		}
		if vm := f.vms[p.VMID]; !f.volumes[old] || vm == nil || !strings.Contains(vm.tags, TagUnknownVolumes) || strings.Contains(vm.desc, "c-1") {
			t.Errorf("%d: placeholder %+v, volumes %v", i, vm, f.volumes)
		}
	}

	delete(f.vms, p.VMID)
	deleted, stay, err := c.DeletePlaceholder(t.Context(), p, testNodes, []string{"san"}, true, func(string) bool { return false })
	if err != nil || len(deleted) != 0 || len(stay) != 1 || stay[0].VolID != old || f.vms[p.VMID] == nil {
		t.Errorf("deleted %v, stay %v, %v", deleted, stay, err)
	}
}

// While a node is offline nothing tells whether there are such volumes on it, so
// a cluster's deletion says nothing of whose they are.
func TestHiddenVolumesOnOfflineNode(t *testing.T) {
	const old = "pve2/local:vm-104900-pvc-old"
	p := testPH
	p.Owner = PlaceholderOwner{Tenant: "team-a", TenantUID: "t-1", Cluster: "web", ClusterUID: "c-1"}
	for name, pass := range map[string]func(c *Client) error{
		"deleted": func(c *Client) error {
			_, stay, err := c.DeletePlaceholder(t.Context(), p, testNodes, []string{"local"}, false, removeAll)
			if stay != nil {
				t.Errorf("gives away %v", stay)
			}
			return err
		},
		"given up as lost": func(c *Client) error {
			return c.MarkLostVolumes(t.Context(), testNodes, []string{"local"}, p, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFakePVE(t)
			f.volumes[old] = true
			f.nodes["pve2"] = false
			if err := pass(c); err == nil || errors.Is(err, ErrOrphanVolumes) {
				t.Fatalf("with the node offline: %v", err)
			}
			f.nodes["pve2"] = true
			if err := pass(c); !errors.Is(err, ErrOrphanVolumes) {
				t.Errorf("with the node back: %v", err)
			}
			if vm := f.vms[p.VMID]; !f.volumes[old] || vm == nil || !strings.Contains(vm.tags, TagUnknownVolumes) {
				t.Errorf("placeholder %+v, volumes %v", vm, f.volumes)
			}
		})
	}
}

func TestVolumesIn(t *testing.T) {
	f, c := newFakePVE(t)
	f.seesAll = true
	for _, v := range []string{"san:vm-104899-pvc-a", "san:vm-104900-pvc-a", "pve2/local:vm-104901-pvc-a", "san:vm-104902-pvc-a"} {
		f.volumes[v] = true
	}
	res, err := c.Resources(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.VolumesIn(t.Context(), res, testNodes, []string{"san", "local"}, 104900, 104901)
	if err != nil || len(got) != 2 || got[0].VolID != "san:vm-104900-pvc-a" || got[1].Node != "pve2" {
		t.Errorf("%+v, %v", got, err)
	}
	_, err = c.VolumesIn(t.Context(), res, testNodes, []string{"san", "gone"}, 104900, 104901)
	if s, ok := errors.AsType[*StorageError](err); !ok || s.Storage != "gone" {
		t.Errorf("a storage that Proxmox does not have: %v", err)
	}
}

func TestPlaceholderName(t *testing.T) {
	long := PlaceholderName("kurnik-x7k2p-", strings.Repeat("t", 30), strings.Repeat("c", 30))
	other := PlaceholderName("kurnik-x7k2p-", strings.Repeat("t", 30), strings.Repeat("c", 29)+"d")
	if len(long) > 63 || long == other {
		t.Errorf("long names %q and %q", long, other)
	}
}

func TestVolumeOwner(t *testing.T) {
	for volid, want := range map[string]int{
		"san:vm-104900-pvc-1":              104900,
		"local:104900/vm-104900-pvc-1.raw": 104900,
		"local:104901/vm-104900-pvc-1.raw": 0,
		"san:base-104900-disk-0/vm-1-x":    0,
		"san:vm-104900-x/../vm-1-y":        0,
		"local:iso/user-data-104900.iso":   0,
		"vm-104900-pvc-1":                  0,
		"san:vm-0104900-pvc-1":             0,
	} {
		got, ok := VolumeOwner(volid)
		if got != want || ok != (want != 0) {
			t.Errorf("VolumeOwner(%q) = %d, %v", volid, got, ok)
		}
	}
}

func TestGuardUnusedVolumeOfOwnVMOnly(t *testing.T) {
	g := testGuard()
	path := "/nodes/pve1/qemu/104900/config"
	for _, vol := range []string{"san:vm-104900-pvc-1", "local:104900/vm-104900-pvc-1.raw"} {
		if err := g.Check(http.MethodPut, path, v("unused0", vol)); err != nil {
			t.Errorf("own volume %s refused: %v", vol, err)
		}
	}
	for _, vol := range []string{"san:vm-104901-pvc-1", "san:vm-2001-disk-0", "san:iso/x.iso",
		"san:base-104900-disk-0/vm-104901-disk-0", "san:vm-104901-a/vm-104900-b"} {
		if err := g.Check(http.MethodPut, path, v("unused0", vol)); err == nil {
			t.Errorf("unused0=%s allowed", vol)
		}
	}
}

// No subject of a tenant may be granted anything on the placeholders' pool.
func TestGuardNoGrantOnVolumeOwnerPool(t *testing.T) {
	g := testGuard()
	for _, role := range []string{"PVEVMAdmin", "kurnik-x7k2p-csi-vm"} {
		err := g.Check(http.MethodPut, "/access/acl", v("path", "/pool/"+VolumeOwnerPool("kurnik-x7k2p-"),
			"roles", role, "tokens", "kurnik-x7k2p-team-a@pve!capmox"))
		if err == nil {
			t.Errorf("%s granted on the placeholders' pool", role)
		}
	}
}
