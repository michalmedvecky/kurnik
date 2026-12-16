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

package volumeguard

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

const gib = int64(1) << 30

// Lister reads Proxmox; the guard only reads.
type Lister interface {
	Get(ctx context.Context, path string, query url.Values, out any) error
}

// Quota bounds the disk a tenant's volumes take (decision 0011, spec 3.3
// item 3): the tenant's diskGiB, less what its clusters reserve for their
// VMs, less the volumes of all its clusters as they are on Proxmox now.
// Two clusters of a tenant that grow at the same moment may together pass
// the quota, the race spec 3.3 item 6 accepts.
type Quota struct {
	Tenant string
	// Controllers is the tenant's range of controller VMIDs: every volume
	// of every cluster of the tenant is named after one of them.
	Controllers kurnikv1.Range
	Nodes       []string
	Storages    []string
	K8s         client.Reader
	Proxmox     Lister
}

// Check refuses to let volume id (empty for a new volume) be size bytes
// when that passes the quota.
func (q *Quota) Check(ctx context.Context, id string, size int64) error {
	var t kurnikv1.Tenant
	if err := q.K8s.Get(ctx, client.ObjectKey{Name: q.Tenant}, &t); err != nil {
		return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read tenant %s's quota: %v", q.Tenant, err)
	}
	volumes, err := q.volumes(ctx)
	if err != nil {
		return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read the tenant's volumes on Proxmox: %v", err)
	}
	var used, current int64
	for volid, n := range volumes {
		used += n
		if id != "" && volid == volID(id) {
			current = n
		}
	}
	if size <= current {
		return nil
	}
	var reservedGiB int
	if t.Status.Usage != nil {
		reservedGiB = t.Status.Usage.Reserved.DiskGiB
	}
	reserved := int64(reservedGiB) * gib
	quota := int64(t.Spec.Quota.DiskGiB) * gib
	if left := quota - reserved - used; size-current > left {
		return status.Errorf(codes.ResourceExhausted, "tenant %s has %s of disk left for volumes and this needs %s: "+
			"its quota is %d GiB, its clusters reserve %d GiB for their nodes, and its volumes take %s. "+
			"Delete volumes it no longer needs, or ask an admin to raise the tenant's quota diskGiB",
			q.Tenant, gibString(max(left, 0)), gibString(size-current), t.Spec.Quota.DiskGiB,
			reservedGiB, gibString(used))
	}
	return nil
}

// volumes are the sizes of the tenant's volumes, by Proxmox volume ID.
func (q *Quota) volumes(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	// Every node is read: a storage local to some nodes holds volumes on
	// each. A storage no node could list fails the check.
	for _, s := range q.Storages {
		var lastErr error
		read := false
		for _, n := range q.Nodes {
			var content []storageEntry
			if err := q.Proxmox.Get(ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s)+"/content", nil, &content); err != nil {
				lastErr = err
				continue
			}
			read = true
			for _, c := range content {
				if c.VMID >= q.Controllers.Start && c.VMID <= q.Controllers.End {
					out[c.VolID] = c.Size
				}
			}
		}
		if !read {
			return nil, fmt.Errorf("storage %s: %w", s, lastErr)
		}
	}
	return out, nil
}

// storageEntry is one volume in a Proxmox storage listing.
type storageEntry struct {
	VolID string `json:"volid"`
	VMID  int    `json:"vmid"`
	Size  int64  `json:"size"`
}

// volID is the Proxmox volume ID, storage:disk, of a CSI volume ID.
func volID(id string) string {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) != 4 {
		return ""
	}
	return parts[2] + ":" + parts[3]
}

func gibString(b int64) string {
	return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
}
