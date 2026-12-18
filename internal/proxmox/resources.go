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
	"errors"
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
	Name        string
	Node        string
	Pool        string
	Template    bool
	CPUs        int
	MemoryBytes int64
	Tags        []string
}

// ClusterResources is what /cluster/resources reports.
type ClusterResources struct {
	Nodes []NodeResource
	VMs   []VMResource
	// Shared tells, per storage ID, whether every node sees the same content.
	Shared map[string]bool
	// StorageNodes lists, per storage ID, the nodes the storage is
	// configured on, whatever its state there.
	StorageNodes map[string][]string
}

// Resources lists the cluster's nodes, VMs and storages in one call.
func (c *Client) Resources(ctx context.Context) (*ClusterResources, error) {
	var all []struct {
		Type     string `json:"type"`
		Node     string `json:"node"`
		Status   string `json:"status"`
		MaxCPU   int    `json:"maxcpu"`
		MaxMem   int64  `json:"maxmem"`
		VMID     int    `json:"vmid"`
		Name     string `json:"name"`
		Pool     string `json:"pool"`
		Template int    `json:"template"`
		Tags     string `json:"tags"`
		Storage  string `json:"storage"`
		Shared   int    `json:"shared"`
	}
	if err := c.Get(ctx, "/cluster/resources", nil, &all); err != nil {
		return nil, err
	}
	var nodes []NodeResource
	var vms []VMResource
	shared := map[string]bool{}
	storageNodes := map[string][]string{}
	for _, r := range all {
		switch r.Type {
		case resourceNode:
			nodes = append(nodes, NodeResource{Name: r.Node, Online: r.Status == nodeOnline, CPUs: r.MaxCPU, MemoryBytes: r.MaxMem})
		case "qemu":
			var tags []string
			if r.Tags != "" {
				tags = strings.Split(r.Tags, ";")
			}
			vms = append(vms, VMResource{VMID: r.VMID, Name: r.Name, Node: r.Node, Pool: r.Pool, Template: r.Template == 1,
				CPUs: r.MaxCPU, MemoryBytes: r.MaxMem, Tags: tags})
		case paramStorage:
			shared[r.Storage] = r.Shared == 1
			storageNodes[r.Storage] = append(storageNodes[r.Storage], r.Node)
		}
	}
	slices.SortFunc(nodes, func(a, b NodeResource) int { return strings.Compare(a.Name, b.Name) })
	return &ClusterResources{Nodes: nodes, VMs: vms, Shared: shared, StorageNodes: storageNodes}, nil
}

// VolumeBytes sums the sizes of the volumes on the given storages whose
// owner VMID lies in [first, last], as res describes the storages. A shared
// storage is listed from the first node that answers. Any other storage is
// listed from every given node it is configured on, and such a node that
// cannot list it, offline for example, is an error, so nothing is left out
// silently.
func (c *Client) VolumeBytes(ctx context.Context, nodes, storages []string, res *ClusterResources,
	first, last int) (int64, error) {
	if len(nodes) == 0 {
		return 0, errors.New("no Proxmox node to read volumes from")
	}
	shared := res.Shared
	var total int64
	for _, s := range storages {
		on := nodes
		if !shared[s] {
			on = slices.DeleteFunc(slices.Clone(nodes), func(n string) bool { return !slices.Contains(res.StorageNodes[s], n) })
		}
		var lastErr error
		for _, n := range on {
			var content []struct {
				VMID int   `json:"vmid"`
				Size int64 `json:"size"`
			}
			if err := c.Get(ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s)+"/content", nil, &content); err != nil {
				if !shared[s] {
					return 0, fmt.Errorf("listing storage %s on node %s: %w", s, n, err)
				}
				lastErr = err
				continue
			}
			lastErr = nil
			for _, v := range content {
				if v.VMID >= first && v.VMID <= last {
					total += v.Size
				}
			}
			if shared[s] {
				break
			}
		}
		if lastErr != nil {
			return 0, fmt.Errorf("listing shared storage %s: %w", s, lastErr)
		}
	}
	return total, nil
}
