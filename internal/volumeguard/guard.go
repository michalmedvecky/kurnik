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

// Package volumeguard is the volume guard of decision 0011: a CSI proxy in
// front of a workload cluster's CSI controller, in the management cluster.
// The CSI token reaches every volume on a shared storage, and the tenant
// writes the PersistentVolumes and StorageClasses of its cluster, so the
// guard lets a cluster name only the storages of its tenant and only the
// volumes and snapshots it created: those named after its controller VMID.
//
// The guard is in the provisioning path only. A call it does not know is
// refused, so a new CSI method cannot slip past it.
package volumeguard

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// ParamStorage is the StorageClass parameter that names the Proxmox storage.
const ParamStorage = "storage"

// reDisk is a disk the CSI plugin created: vm-<vmid>-<name>, on file
// storages <vmid>/vm-<vmid>-<name>.<format>.
var reDisk = regexp.MustCompile(`^(?:([1-9][0-9]*)/)?vm-([1-9][0-9]*)-[A-Za-z0-9][A-Za-z0-9._-]*$`)

// reName is a name of a volume, a snapshot or a Proxmox node. The plugin puts
// them into the paths of Proxmox's API as they are.
var reName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func named(what, name string) error {
	if !reName.MatchString(name) || strings.Contains(name, "..") {
		return status.Errorf(codes.InvalidArgument, "%s %q is refused by kurnik's volume guard: it may hold only "+
			"letters, digits, dots, dashes and underscores", what, name)
	}
	return nil
}

// zones checks the names of the Proxmox nodes that a request asks for. The
// plugin reads them from more than one key.
func zones(topologies ...*csi.Topology) error {
	for _, t := range topologies {
		for key, name := range t.GetSegments() {
			if name == "" {
				continue
			}
			if err := named("the topology "+key, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Policy is what one cluster may use.
type Policy struct {
	// VMID is the cluster's controller VMID; its volumes are named after it.
	VMID int
	// Storages are the Proxmox storages of the cluster's tenant.
	Storages []string
}

// Owns returns nil when the volume or snapshot ID, region/zone/storage/disk,
// names a disk of the cluster on one of its storages.
func (p Policy) Owns(id string) error {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) != 4 {
		return status.Errorf(codes.InvalidArgument, "%q is not a volume ID of the form region/zone/storage/disk", id)
	}
	if err := p.storage(parts[2]); err != nil {
		return err
	}
	disk := parts[3]
	m := reDisk.FindStringSubmatch(disk)
	own := strconv.Itoa(p.VMID)
	if m == nil || strings.Contains(disk, "..") || m[2] != own || (m[1] != "" && m[1] != own) {
		return status.Errorf(codes.PermissionDenied, "volume %s does not belong to this cluster: a cluster may use "+
			"only the volumes it created, named vm-%d-..., and those of other clusters are refused by kurnik's volume guard. "+
			"To move data between clusters, copy it through a workload. A volume whose cluster was deleted is a RetainedVolume "+
			"in the management cluster; its spec.clusterName gives it to a cluster", id, p.VMID)
	}
	return nil
}

func (p Policy) storage(name string) error {
	if !slices.Contains(p.Storages, name) {
		return status.Errorf(codes.PermissionDenied, "storage %q is not one of this tenant's storages %v; "+
			"set the StorageClass parameter %s to one of them, or ask an admin to add the storage to the Tenant",
			name, p.Storages, ParamStorage)
	}
	return nil
}

// refusedParams are StorageClass parameters a tenant may not set:
// replication makes the plugin create disks named after other VMIDs, and the
// resize keys are the plugin's own, set on a restore, which grow a volume
// when it is attached.
var refusedParams = []string{"replicate", "replicateSchedule", "replicateZones", "resizeRequired", "resizeSizeBytes"}

// Refused tells whether the guard refuses a volume with this attribute.
func Refused(attribute, value string) bool {
	return slices.Contains(refusedParams, attribute) || strings.ContainsAny(value, separators)
}

// separators are the characters that separate Proxmox options.
const separators = ",=;\n"

// params checks the storage a StorageClass names, if it names one, and
// refuses what would reach past it. A VolumeAttributesClass has the same
// parameters, as far as a volume can change.
func (p Policy) params(params map[string]string) error {
	for k := range params {
		if slices.Contains(refusedParams, k) {
			return status.Errorf(codes.InvalidArgument, "the parameter %s is not allowed by kurnik's volume guard; "+
				"remove it from the StorageClass or VolumeAttributesClass", k)
		}
	}
	if err := plain(params); err != nil {
		return err
	}
	// A snapshot may name the node of its copy.
	if zone := params["zone"]; zone != "" {
		if err := named("the zone", zone); err != nil {
			return err
		}
	}
	if s, ok := params[ParamStorage]; ok {
		return p.storage(s)
	}
	return nil
}

// plain refuses values with a separator: the plugin copies some of them as they
// are into a Proxmox option string, where they would add options of their own.
func plain(options map[string]string) error {
	for k, v := range options {
		if strings.ContainsAny(v, separators) {
			return status.Errorf(codes.InvalidArgument, "%s=%q of a StorageClass, VolumeAttributesClass or PersistentVolume holds "+
				"a separator (, = ;) and is refused by kurnik's volume guard", k, v)
		}
	}
	return nil
}

// Controller checks each call and passes it to the CSI controller.
type Controller struct {
	csi.UnimplementedControllerServer
	Policy Policy
	// Quota bounds the disk; nil only in tests of the ownership checks.
	Quota interface {
		Check(ctx context.Context, a Ask) (release func(), err error)
	}
	// Deleter deletes volumes in place of the CSI controller, whose token
	// may not; nil only in tests of the ownership checks.
	Deleter interface {
		Delete(ctx context.Context, id string) error
	}
	// Retained knows the volumes that outlived their cluster; nil only in
	// tests of the ownership checks.
	Retained *Retained
	Next     csi.ControllerClient
}

// may returns nil when the cluster may use the volume now: one that it
// created, or a retained one that it was given.
func (c *Controller) may(ctx context.Context, id string) error {
	kept, err := c.Retained.of(ctx, id)
	if err != nil {
		return err
	}
	if len(kept) == 0 {
		return c.Policy.Owns(id)
	}
	return c.given(id, kept)
}

// given checks a volume that has RetainedVolumes: these alone say whose it is.
func (c *Controller) given(id string, kept []kurnikv1.RetainedVolume) error {
	for i := range kept {
		if err := c.Retained.given(&kept[i]); err != nil {
			return err
		}
	}
	return Policy{VMID: DiskOwner(id), Storages: c.Policy.Storages}.Owns(id)
}

// created returns nil when the cluster created the volume, or the snapshot,
// itself and still has it. The plugin names copies after the cluster's own
// VMID, which was not tried for a volume with another.
func (c *Controller) created(ctx context.Context, id string) error {
	if err := c.may(ctx, id); err != nil {
		return err
	}
	return c.Policy.Owns(id)
}

// ParamResizeSizeBytes is the volume context key the plugin grows a volume
// to when it attaches it (after a restore from a smaller snapshot).
const ParamResizeSizeBytes = "resizeSizeBytes"

// paramIOThread is the volume context key for an I/O thread of the disk's own.
const paramIOThread = "iothread"

// checkQuota holds the ask until release, which the caller defers.
func (c *Controller) checkQuota(ctx context.Context, a Ask) (release func(), err error) {
	if c.Quota == nil {
		return func() {}, nil
	}
	return c.Quota.Check(ctx, a)
}

// target is the disk a create or snapshot called name makes: the plugin
// names it after the controller VMID.
func (c *Controller) target(name string) string {
	return fmt.Sprintf("vm-%d-%s", c.Policy.VMID, name)
}

// diskOfID is the disk part of a CSI volume ID.
func diskOfID(id string) string {
	return diskOf(volID(id))
}

// requested is the size a capacity range asks for.
func requested(r *csi.CapacityRange) (int64, error) {
	if n := r.GetRequiredBytes(); n > 0 {
		return n, nil
	}
	if n := r.GetLimitBytes(); n > 0 {
		return n, nil
	}
	return 0, status.Error(codes.InvalidArgument, "kurnik's volume guard needs a volume size, and the request has none")
}

// CreateVolume checks the storage and the source of the new volume.
func (c *Controller) CreateVolume(ctx context.Context, r *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	for _, params := range []map[string]string{r.GetParameters(), r.GetMutableParameters()} {
		if err := c.Policy.params(params); err != nil {
			return nil, err
		}
	}
	if err := zones(slices.Concat(r.GetAccessibilityRequirements().GetRequisite(), r.GetAccessibilityRequirements().GetPreferred())...); err != nil {
		return nil, err
	}
	if err := named("the volume name", r.GetName()); err != nil {
		return nil, err
	}
	var source string
	if src := r.GetVolumeContentSource(); src != nil {
		var id string
		switch {
		case src.GetSnapshot() != nil:
			id = src.GetSnapshot().GetSnapshotId()
		case src.GetVolume() != nil:
			id = src.GetVolume().GetVolumeId()
		default:
			return nil, status.Error(codes.InvalidArgument, "unknown volume content source")
		}
		if err := c.created(ctx, id); err != nil {
			return nil, err
		}
		source = id
	}
	size, err := requested(r.GetCapacityRange())
	if err != nil {
		return nil, err
	}
	if r.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "a volume needs a name")
	}
	release, err := c.checkQuota(ctx, Ask{Target: c.target(r.GetName()), Size: size, Source: source})
	if err != nil {
		return nil, err
	}
	defer release()
	return c.Next.CreateVolume(ctx, r)
}

// gone tells whether id is a volume of the tenant that is no longer on
// Proxmox: its RetainedVolume may go sooner than its PersistentVolume. Of a
// storage that the tenant does not have the guard sees nothing.
func (c *Controller) gone(ctx context.Context, id string) bool {
	parts := strings.SplitN(id, "/", 4)
	return len(parts) == 4 && c.Policy.storage(parts[2]) == nil && c.Retained.gone(ctx, id)
}

// DeleteVolume checks the volume and has kurnik delete it.
func (c *Controller) DeleteVolume(ctx context.Context, r *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	if err := c.may(ctx, r.GetVolumeId()); err != nil {
		if c.gone(ctx, r.GetVolumeId()) {
			return &csi.DeleteVolumeResponse{}, nil
		}
		return nil, err
	}
	if c.Deleter == nil {
		return c.Next.DeleteVolume(ctx, r)
	}
	if err := c.Deleter.Delete(ctx, r.GetVolumeId()); err != nil {
		return nil, err
	}
	return &csi.DeleteVolumeResponse{}, nil
}

// ControllerPublishVolume checks the volume. Which VM it is attached to is
// left to the CSI token, which reaches only the tenant's VMs. It attaches every
// volume without an I/O thread.
func (c *Controller) ControllerPublishVolume(ctx context.Context, r *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	id := r.GetVolumeId()
	kept, err := c.Retained.of(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(kept) == 0 {
		err = c.Policy.Owns(id)
	} else if err = c.given(id, kept); err == nil {
		// The status may be older than the truth, after a restore of the
		// management cluster: another VM may still have the volume.
		err = c.Retained.free(ctx, id, &kept[0], r.GetNodeId())
	}
	if err != nil {
		return nil, err
	}
	if err := plain(r.GetVolumeContext()); err != nil {
		return nil, err
	}
	// Turned on, the plugin would move the VM that owns the volume. The plugin
	// writes "0" on every volume it makes and reads what is no bool as off.
	if on, _ := strconv.ParseBool(r.GetVolumeContext()["replicate"]); on {
		return nil, status.Error(codes.InvalidArgument, "replication, the volume attribute replicate, is not allowed by kurnik's volume guard; "+
			"remove it from the PersistentVolume")
	}
	// The volume context is the PersistentVolume's, which the tenant
	// writes: a resize there is checked like an expansion.
	if v, ok := r.GetVolumeContext()[ParamResizeSizeBytes]; ok {
		size, err := strconv.ParseInt(v, 10, 64)
		if err != nil || size < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "volume attribute %s=%q is not a size", ParamResizeSizeBytes, v)
		}
		release, err := c.checkQuota(ctx, Ask{Target: diskOfID(r.GetVolumeId()), Size: size})
		if err != nil {
			return nil, err
		}
		defer release()
	}
	// QEMU tells the guest of a new disk before it answers for it. With an I/O
	// thread the guest may ask in between, is told that there is no such disk,
	// and does not ask again (decision 0046). The plugin's default is on.
	if r.VolumeContext == nil {
		r.VolumeContext = map[string]string{}
	}
	r.VolumeContext[paramIOThread] = "0"
	return c.Next.ControllerPublishVolume(ctx, r)
}

// ControllerUnpublishVolume detaches the cluster's volumes, also a retained one
// that is being taken from it, whatever storages the tenant has by then. If
// another retained volume is on the VM that the call names, the cluster had it
// once. Any other volume was never attached by this cluster, as the guard
// refused that, so it answers the detach itself: the refused attachment and
// its PersistentVolume can then go, and the plugin never sees the foreign ID.
func (c *Controller) ControllerUnpublishVolume(ctx context.Context, r *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	id := r.GetVolumeId()
	kept, err := c.Retained.of(ctx, id)
	if err != nil {
		// Not "detached": the volume could end up on two VMs.
		return nil, err
	}
	var why error
	switch {
	case len(kept) == 0:
		why = c.Policy.Owns(id)
	case !c.Retained.has(kept):
		vm, err := c.Retained.holder(ctx, id, &kept[0])
		if err != nil {
			return nil, err
		}
		if vm == nil || !vm.is(r.GetNodeId()) {
			why = c.Retained.given(&kept[0])
		}
	}
	if why != nil {
		slog.Info("detach of a volume that is not this cluster's answered without the plugin",
			"volume", id, "node", r.GetNodeId(), "reason", why)
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}
	return c.Next.ControllerUnpublishVolume(ctx, r)
}

// ValidateVolumeCapabilities checks the volume.
func (c *Controller) ValidateVolumeCapabilities(ctx context.Context, r *csi.ValidateVolumeCapabilitiesRequest) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	if err := c.may(ctx, r.GetVolumeId()); err != nil {
		return nil, err
	}
	return c.Next.ValidateVolumeCapabilities(ctx, r)
}

// GetCapacity checks the storage it asks about.
func (c *Controller) GetCapacity(ctx context.Context, r *csi.GetCapacityRequest) (*csi.GetCapacityResponse, error) {
	if err := c.Policy.params(r.GetParameters()); err != nil {
		return nil, err
	}
	if err := zones(r.GetAccessibleTopology()); err != nil {
		return nil, err
	}
	return c.Next.GetCapacity(ctx, r)
}

// ControllerGetCapabilities passes through.
func (c *Controller) ControllerGetCapabilities(ctx context.Context, r *csi.ControllerGetCapabilitiesRequest) (*csi.ControllerGetCapabilitiesResponse, error) {
	return c.Next.ControllerGetCapabilities(ctx, r)
}

// CreateSnapshot checks the volume it copies.
func (c *Controller) CreateSnapshot(ctx context.Context, r *csi.CreateSnapshotRequest) (*csi.CreateSnapshotResponse, error) {
	if err := c.created(ctx, r.GetSourceVolumeId()); err != nil {
		return nil, err
	}
	if err := c.Policy.params(r.GetParameters()); err != nil {
		return nil, err
	}
	if err := named("the snapshot name", r.GetName()); err != nil {
		return nil, err
	}
	// The plugin copies the whole volume, so a snapshot takes its size.
	release, err := c.checkQuota(ctx, Ask{Target: c.target(r.GetName()), Source: r.GetSourceVolumeId()})
	if err != nil {
		return nil, err
	}
	defer release()
	return c.Next.CreateSnapshot(ctx, r)
}

// DeleteSnapshot checks the snapshot.
func (c *Controller) DeleteSnapshot(ctx context.Context, r *csi.DeleteSnapshotRequest) (*csi.DeleteSnapshotResponse, error) {
	if err := c.Policy.Owns(r.GetSnapshotId()); err != nil {
		return nil, err
	}
	return c.Next.DeleteSnapshot(ctx, r)
}

// ControllerExpandVolume checks the volume.
func (c *Controller) ControllerExpandVolume(ctx context.Context, r *csi.ControllerExpandVolumeRequest) (*csi.ControllerExpandVolumeResponse, error) {
	if err := c.may(ctx, r.GetVolumeId()); err != nil {
		return nil, err
	}
	size, err := requested(r.GetCapacityRange())
	if err != nil {
		return nil, err
	}
	release, err := c.checkQuota(ctx, Ask{Target: diskOfID(r.GetVolumeId()), Size: size})
	if err != nil {
		return nil, err
	}
	defer release()
	return c.Next.ControllerExpandVolume(ctx, r)
}

// ControllerGetVolume checks the volume.
func (c *Controller) ControllerGetVolume(ctx context.Context, r *csi.ControllerGetVolumeRequest) (*csi.ControllerGetVolumeResponse, error) {
	if err := c.may(ctx, r.GetVolumeId()); err != nil {
		return nil, err
	}
	return c.Next.ControllerGetVolume(ctx, r)
}

// ControllerModifyVolume checks the volume.
func (c *Controller) ControllerModifyVolume(ctx context.Context, r *csi.ControllerModifyVolumeRequest) (*csi.ControllerModifyVolumeResponse, error) {
	if err := c.may(ctx, r.GetVolumeId()); err != nil {
		return nil, err
	}
	if err := c.Policy.params(r.GetMutableParameters()); err != nil {
		return nil, err
	}
	return c.Next.ControllerModifyVolume(ctx, r)
}

// Identity passes every call through: it names the plugin and says whether
// it is ready.
type Identity struct {
	csi.UnimplementedIdentityServer
	Next csi.IdentityClient
}

// GetPluginInfo passes through.
func (i *Identity) GetPluginInfo(ctx context.Context, r *csi.GetPluginInfoRequest) (*csi.GetPluginInfoResponse, error) {
	return i.Next.GetPluginInfo(ctx, r)
}

// GetPluginCapabilities passes through.
func (i *Identity) GetPluginCapabilities(ctx context.Context, r *csi.GetPluginCapabilitiesRequest) (*csi.GetPluginCapabilitiesResponse, error) {
	return i.Next.GetPluginCapabilities(ctx, r)
}

// Probe passes through.
func (i *Identity) Probe(ctx context.Context, r *csi.ProbeRequest) (*csi.ProbeResponse, error) {
	return i.Next.Probe(ctx, r)
}

// Validate checks a policy before the guard starts.
func (p Policy) Validate() error {
	if p.VMID <= 0 {
		return fmt.Errorf("the controller VMID must be set")
	}
	if len(p.Storages) == 0 {
		return fmt.Errorf("at least one storage must be set")
	}
	return nil
}
