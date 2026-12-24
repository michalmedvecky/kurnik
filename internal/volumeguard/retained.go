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
	"net/url"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// Retained tells which cluster of the tenant has a volume that outlived the
// cluster it was made in (decision 0045). The volume keeps the name with that
// cluster's VMID, so its RetainedVolume decides, and not the name.
type Retained struct {
	// K8s may list the RetainedVolumes of Namespace, the tenant namespace. It
	// must not cache: an old answer could attach a volume twice.
	K8s       client.Reader
	Namespace string
	// ClusterUID is of the Cluster whose guard this is.
	ClusterUID string
	// Controllers is the tenant's range of controller VMIDs. Their VMs are
	// placeholders, which use no volume.
	Controllers kurnikv1.Range
	Proxmox     Lister
	// Exists reports whether a volume is on Proxmox.
	Exists func(ctx context.Context, id string) (bool, error)
}

// of returns the RetainedVolumes of volume id. A node-local storage may have a
// disk of the same name on another node: an ID without a node means each.
func (r *Retained) of(ctx context.Context, id string) ([]kurnikv1.RetainedVolume, error) {
	parts := strings.SplitN(id, "/", 4)
	if r == nil || len(parts) != 4 {
		return nil, nil
	}
	var l kurnikv1.RetainedVolumeList
	if err := r.K8s.List(ctx, &l, client.InNamespace(r.Namespace)); err != nil {
		return nil, status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read which cluster has the volume: %v", err)
	}
	var out []kurnikv1.RetainedVolume
	for _, v := range l.Items {
		if at := v.Status.ProxmoxNode; v.Status.VolumeID == volID(id) && (at == parts[1] || at == "" || parts[1] == "") {
			out = append(out, v)
		}
	}
	return out, nil
}

// has tells whether this cluster has the volume, also one that is being taken
// from it.
func (r *Retained) has(kept []kurnikv1.RetainedVolume) bool {
	for i := range kept {
		if string(kept[i].Status.ClusterUID) != r.ClusterUID {
			return false
		}
	}
	return true
}

// given returns nil if this cluster may use v.
func (r *Retained) given(v *kurnikv1.RetainedVolume) error {
	s := &v.Status
	switch {
	case s.ClusterUID == "":
		return status.Errorf(codes.FailedPrecondition, "volume %s is retained and no cluster has it yet. If this one is to have it, "+
			"set spec.clusterName of RetainedVolume %s in the management cluster, and see its conditions", s.VolumeID, v.Name)
	case string(s.ClusterUID) != r.ClusterUID:
		return status.Errorf(codes.PermissionDenied, "volume %s is retained and cluster %s has it: see RetainedVolume %s in the "+
			"management cluster", s.VolumeID, s.ClusterName, v.Name)
	case s.ReleasingSince != nil:
		return status.Errorf(codes.FailedPrecondition, "volume %s is being taken from this cluster: see RetainedVolume %s in the "+
			"management cluster", s.VolumeID, v.Name)
	}
	return nil
}

// gone tells whether id is a volume of the tenant that is no longer on
// Proxmox: its RetainedVolume may go sooner than its PersistentVolume.
func (r *Retained) gone(ctx context.Context, id string) bool {
	owner := DiskOwner(id)
	if r == nil || owner < r.Controllers.Start || owner > r.Controllers.End {
		return false
	}
	ok, err := r.Exists(ctx, id)
	return err == nil && !ok
}

// vmHolder is a VM that has a volume in its configuration.
type vmHolder struct {
	VMID int    `json:"vmid"`
	Name string `json:"name"`
	Node string `json:"node"`
	Type string `json:"type"`
}

// is tells whether the CSI node ID, <name>/<vmid> or <name>, names the VM.
func (v *vmHolder) is(node string) bool {
	name, vmid, ok := strings.Cut(node, "/")
	if n, err := strconv.Atoi(vmid); ok && err == nil && n > 0 {
		return n == v.VMID
	}
	return name == v.Name
}

// holder returns the VM that has the volume, or nil.
func (r *Retained) holder(ctx context.Context, id string, kept *kurnikv1.RetainedVolume) (*vmHolder, error) {
	var vms []vmHolder
	failed := func(err error) error {
		return status.Errorf(codes.Unavailable, "kurnik's volume guard cannot read on Proxmox which VM has the volume: %v", err)
	}
	if err := r.Proxmox.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &vms); err != nil {
		return nil, failed(err)
	}
	volid := volID(id)
	for i := range vms {
		v := &vms[i]
		if v.Type != "qemu" || (v.VMID >= r.Controllers.Start && v.VMID <= r.Controllers.End) ||
			(kept.Status.ProxmoxNode != "" && v.Node != kept.Status.ProxmoxNode) {
			continue
		}
		// With pending changes, and as it runs now.
		for _, q := range []url.Values{nil, {"current": {"1"}}} {
			var conf map[string]any
			path := "/nodes/" + url.PathEscape(v.Node) + "/qemu/" + strconv.Itoa(v.VMID) + "/config"
			if err := r.Proxmox.Get(ctx, path, q, &conf); err != nil {
				return nil, failed(err)
			}
			for _, val := range conf {
				if s, ok := val.(string); ok && (s == volid || strings.HasPrefix(s, volid+",")) {
					return v, nil
				}
			}
		}
	}
	return nil, nil
}

// free returns nil unless a VM other than the CSI node has the volume.
func (r *Retained) free(ctx context.Context, id string, kept *kurnikv1.RetainedVolume, node string) error {
	vm, err := r.holder(ctx, id, kept)
	if err != nil || vm == nil || vm.is(node) {
		return err
	}
	return status.Errorf(codes.Unavailable, "volume %s is still attached to VM %s (%d); the call is repeated until it is not",
		kept.Status.VolumeID, vm.Name, vm.VMID)
}
