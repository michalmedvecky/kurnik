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
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

const (
	gib = int64(1) << 30
	// chunk is what the CSI plugin rounds every size up to.
	chunk = int64(512) << 20
)

// Lister reads Proxmox; the guard only reads.
type Lister interface {
	Get(ctx context.Context, path string, query url.Values, out any) error
}

// Ask is one call that makes or grows a disk.
type Ask struct {
	// Target is the disk the call makes or grows, vm-<vmid>-<name>. If it
	// exists already (a retried create), only the growth counts.
	Target string
	// Size is the size the call asks for.
	Size int64
	// Source is the CSI ID of a volume or snapshot the call copies, or "":
	// a copy takes at least the source's size, whatever the call asks.
	Source string
}

// Quota bounds the disk a tenant's volumes take (decision 0011, spec 3.3
// item 3): the tenant's diskGiB, less what its clusters reserve for their
// VMs, less the volumes of all its clusters as they are on Proxmox now, less
// what this guard has let through and Proxmox does not show yet. Guards of
// two clusters of a tenant that grow at the same moment may together pass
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

	mu       sync.Mutex
	inflight map[string]int64
}

// Check refuses an ask that passes the quota. Otherwise it holds the growth
// until release is called, after the call it guards has returned.
func (q *Quota) Check(ctx context.Context, a Ask) (release func(), err error) {
	var t kurnikv1.Tenant
	if err := q.K8s.Get(ctx, client.ObjectKey{Name: q.Tenant}, &t); err != nil {
		return nil, status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read tenant %s's quota: %v", q.Tenant, err)
	}
	if t.Status.Usage == nil {
		return nil, status.Errorf(codes.Unavailable, "tenant %s has no usage yet; kurnik's volume guard waits for it", q.Tenant)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	volumes, err := q.volumes(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read the tenant's volumes on Proxmox: %v", err)
	}
	var used, current, source int64
	for volid, n := range volumes {
		used += n
		if diskOf(volid) == diskOf(a.Target) {
			current = n
		}
		if a.Source != "" && volid == volID(a.Source) {
			source = n
		}
	}
	// This guard's token sees only the storages that the tenant has now.
	used += int64(t.Status.Usage.FormerStoragesGiB) * gib
	for target, n := range q.inflight {
		if target != a.Target {
			used += n
		}
	}
	growth := max(roundUp(a.Size), source) - current
	if growth <= 0 {
		return func() {}, nil
	}
	reservedGiB := t.Status.Usage.Reserved.DiskGiB
	quota := int64(t.Spec.Quota.DiskGiB) * gib
	if left := quota - int64(reservedGiB)*gib - used; growth > left {
		return nil, status.Errorf(codes.ResourceExhausted, "tenant %s has %s of disk left for volumes and this needs %s: "+
			"its quota is %d GiB, its clusters reserve %d GiB for their nodes, and its volumes take %s. "+
			"Delete volumes it no longer needs, or ask an admin to raise the tenant's quota diskGiB",
			q.Tenant, gibString(max(left, 0)), gibString(growth), t.Spec.Quota.DiskGiB, reservedGiB, gibString(used))
	}
	if q.inflight == nil {
		q.inflight = map[string]int64{}
	}
	q.inflight[a.Target] += growth
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.inflight[a.Target] -= growth; q.inflight[a.Target] <= 0 {
			delete(q.inflight, a.Target)
		}
	}, nil
}

// volumes are the sizes of the tenant's volumes, by Proxmox volume ID. A
// shared storage is read on any one node; a node-local one on every node it
// is on, and a node that cannot be read fails the check.
func (q *Quota) volumes(ctx context.Context) (map[string]int64, error) {
	var res []struct {
		Storage string `json:"storage"`
		Node    string `json:"node"`
		Shared  int    `json:"shared"`
	}
	if err := q.Proxmox.Get(ctx, "/cluster/resources", url.Values{"type": {"storage"}}, &res); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, s := range q.Storages {
		var on []string
		shared := false
		for _, r := range res {
			if r.Storage == s && slices.Contains(q.Nodes, r.Node) {
				on = append(on, r.Node)
				shared = shared || r.Shared == 1
			}
		}
		if len(on) == 0 {
			return nil, fmt.Errorf("storage %s is on none of the nodes %v", s, q.Nodes)
		}
		var lastErr error
		for _, n := range on {
			var content []storageEntry
			if err := q.Proxmox.Get(ctx, "/nodes/"+url.PathEscape(n)+"/storage/"+url.PathEscape(s)+"/content", nil, &content); err != nil {
				if !shared {
					return nil, fmt.Errorf("storage %s on node %s: %w", s, n, err)
				}
				lastErr = err
				continue
			}
			lastErr = nil
			for _, c := range content {
				if c.VMID >= q.Controllers.Start && c.VMID <= q.Controllers.End {
					out[c.VolID] = c.Size
				}
			}
			if shared {
				break
			}
		}
		if lastErr != nil {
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

// VolumeID is the Proxmox volume ID, storage:disk, of a CSI volume ID, or "".
func VolumeID(id string) string { return volID(id) }

// volID is the Proxmox volume ID, storage:disk, of a CSI volume ID.
func volID(id string) string {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) != 4 {
		return ""
	}
	return parts[2] + ":" + parts[3]
}

// diskOf is the bare disk name of a volume ID, disk, or file-storage path:
// storage:7150/vm-7150-pvc-a.raw and vm-7150-pvc-a are the same disk.
func diskOf(v string) string {
	if _, after, ok := strings.Cut(v, ":"); ok {
		v = after
	}
	v = v[strings.LastIndex(v, "/")+1:]
	if i := strings.LastIndex(v, "."); i > 0 {
		switch v[i+1:] {
		case "raw", "qcow2", "vmdk":
			v = v[:i]
		}
	}
	return v
}

func roundUp(n int64) int64 {
	return (n + chunk - 1) / chunk * chunk
}

func gibString(b int64) string {
	return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
}
