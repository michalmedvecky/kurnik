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
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// NodeResource is one Proxmox node as /cluster/resources reports it.
type NodeResource struct {
	Name        string
	Online      bool
	CPUs        int
	MemoryBytes int64
}

// VMResource is one VM or template as /cluster/resources reports it.
type VMResource struct {
	VMID        int
	Node        string
	Pool        string
	Template    bool
	CPUs        int
	MemoryBytes int64
	Tags        []string
}

// Resources lists the cluster's nodes and VMs in one call.
func (c *Client) Resources(ctx context.Context) ([]NodeResource, []VMResource, error) {
	var all []struct {
		Type     string `json:"type"`
		Node     string `json:"node"`
		Status   string `json:"status"`
		MaxCPU   int    `json:"maxcpu"`
		MaxMem   int64  `json:"maxmem"`
		VMID     int    `json:"vmid"`
		Pool     string `json:"pool"`
		Template int    `json:"template"`
		Tags     string `json:"tags"`
	}
	if err := c.Get(ctx, "/cluster/resources", nil, &all); err != nil {
		return nil, nil, err
	}
	var nodes []NodeResource
	var vms []VMResource
	for _, r := range all {
		switch r.Type {
		case "node":
			nodes = append(nodes, NodeResource{Name: r.Node, Online: r.Status == "online", CPUs: r.MaxCPU, MemoryBytes: r.MaxMem})
		case "qemu":
			var tags []string
			if r.Tags != "" {
				tags = strings.Split(r.Tags, ";")
			}
			vms = append(vms, VMResource{VMID: r.VMID, Node: r.Node, Pool: r.Pool, Template: r.Template == 1,
				CPUs: r.MaxCPU, MemoryBytes: r.MaxMem, Tags: tags})
		}
	}
	slices.SortFunc(nodes, func(a, b NodeResource) int { return strings.Compare(a.Name, b.Name) })
	return nodes, vms, nil
}

// VolumeBytes sums the sizes of the volumes on the given storages whose
// owner VMID lies in [first, last], as seen from the given nodes. A volume
// on a shared storage is seen from every node and counted once. A storage
// that no node can list is an error; one that some nodes lack is not.
func (c *Client) VolumeBytes(ctx context.Context, nodes, storages []string, first, last int) (int64, error) {
	seen := map[string]bool{}
	var total int64
	for _, s := range storages {
		var lastErr error
		listed := false
		for _, n := range nodes {
			var content []struct {
				VolID string `json:"volid"`
				VMID  int    `json:"vmid"`
				Size  int64  `json:"size"`
			}
			if err := c.Get(ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s)+"/content", nil, &content); err != nil {
				lastErr = err
				continue
			}
			listed = true
			for _, v := range content {
				if v.VMID < first || v.VMID > last || seen[v.VolID] {
					continue
				}
				seen[v.VolID] = true
				total += v.Size
			}
		}
		if !listed && lastErr != nil {
			return 0, fmt.Errorf("listing storage %s: %w", s, lastErr)
		}
	}
	return total, nil
}
