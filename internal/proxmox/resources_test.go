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

func fakeProxmox(t *testing.T, answers map[string]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Path]
		if !ok {
			http.Error(w, `{"errors":{"storage":"storage 'x' is not available on node"}}`, http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":` + body + `}`))
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, HTTP: srv.Client()}
}

func TestResources(t *testing.T) {
	c := fakeProxmox(t, map[string]string{"/api2/json/cluster/resources": `[
		{"type":"node","node":"pve2","status":"online","maxcpu":64,"maxmem":274877906944},
		{"type":"node","node":"pve1","status":"offline","maxcpu":32,"maxmem":137438953472},
		{"type":"qemu","vmid":7301,"node":"pve1","pool":"p","maxcpu":4,"maxmem":8589934592,"tags":"kurnik-abcde;web"},
		{"type":"qemu","vmid":7001,"node":"pve1","template":1,"maxcpu":2,"maxmem":2147483648},
		{"type":"storage","storage":"san","node":"pve1","shared":1},
		{"type":"storage","storage":"local","node":"pve1","shared":0}]`})
	res, err := c.Resources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	nodes, vms := res.Nodes, res.VMs
	if !res.Shared["san"] || res.Shared["local"] || len(res.StorageNodes["local"]) != 1 {
		t.Fatalf("shared = %v", res.Shared)
	}
	if len(nodes) != 2 || nodes[0].Name != "pve1" || nodes[0].Online || !nodes[1].Online || nodes[1].CPUs != 64 {
		t.Fatalf("nodes = %+v", nodes)
	}
	if len(vms) != 2 || vms[0].Tags[0] != "kurnik-abcde" || vms[0].Pool != "p" || !vms[1].Template {
		t.Fatalf("vms = %+v", vms)
	}
}

func TestVolumeBytes(t *testing.T) {
	san := `[{"volid":"san:vm-7301-disk-0","vmid":7301,"size":100},
		{"volid":"san:vm-7390-pvc-a","vmid":7390,"size":10},
		{"volid":"san:vm-7400-disk-0","vmid":7400,"size":1000},
		{"volid":"san:vm-2000-disk-0","vmid":2000,"size":5000}]`
	c := fakeProxmox(t, map[string]string{
		"/api2/json/nodes/pve1/storage/san/content":   san,
		"/api2/json/nodes/pve2/storage/san/content":   san, // shared: read from one node only
		"/api2/json/nodes/pve1/storage/local/content": `[{"volid":"local:vm-7302-disk-0","vmid":7302,"size":1}]`,
		"/api2/json/nodes/pve2/storage/local/content": `[{"volid":"local:vm-7303-disk-0","vmid":7303,"size":2}]`,
	})
	res := &ClusterResources{
		Shared:       map[string]bool{"san": true},
		StorageNodes: map[string][]string{"local": {"pve1", "pve2", "pve3"}, "pve1only": {"pve1"}},
	}
	c2 := fakeProxmox(t, map[string]string{"/api2/json/nodes/pve1/storage/pve1only/content": `[{"vmid":7304,"size":4}]`})
	ctx := context.Background()
	got, err := c.VolumeBytes(ctx, []string{"pve1", "pve2"}, []string{"san", "local"}, res, 7300, 7399)
	if err != nil {
		t.Fatal(err)
	}
	if got != 113 {
		t.Fatalf("bytes = %d, want 113: shared once, local from every node, foreign VMIDs left out", got)
	}
	// A shared storage is read from the next node when one fails.
	if got, err := c.VolumeBytes(ctx, []string{"pve3", "pve1"}, []string{"san"}, res, 7300, 7399); err != nil || got != 110 {
		t.Fatalf("shared via the second node: %d, %v", got, err)
	}
	// A local storage a node cannot list is an error, not a silent gap.
	if _, err := c.VolumeBytes(ctx, []string{"pve1", "pve3"}, []string{"local"}, res, 7300, 7399); err == nil {
		t.Fatal("a node that could not list a local storage was ignored")
	}
	if _, err := c.VolumeBytes(ctx, []string{"pve3"}, []string{"san"}, res, 7300, 7399); err == nil {
		t.Fatal("a shared storage no node can list was not an error")
	}
	// A local storage configured on some nodes only is read from those.
	if got, err := c2.VolumeBytes(ctx, []string{"pve1", "pve2"}, []string{"pve1only"}, res, 7300, 7399); err != nil || got != 4 {
		t.Fatalf("storage on one node: %d, %v", got, err)
	}
	if _, err := c.VolumeBytes(ctx, nil, []string{"san"}, res, 7300, 7399); err == nil {
		t.Fatal("no nodes was not an error")
	}
}
