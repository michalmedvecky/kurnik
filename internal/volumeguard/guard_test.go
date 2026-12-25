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
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var oneGiB = &csi.CapacityRange{RequiredBytes: 1 << 30}

var policy = Policy{VMID: 7150, Storages: []string{"san", "nfs"}}

func TestOwns(t *testing.T) {
	cases := []struct {
		id   string
		code codes.Code
	}{
		{"lab/pve1/san/vm-7150-pvc-0b6c", codes.OK},
		{"lab//san/vm-7150-pvc-0b6c", codes.OK},
		{"lab/pve1/nfs/7150/vm-7150-pvc-0b6c.raw", codes.OK},
		{"lab/pve1/san/vm-7151-pvc-0b6c", codes.PermissionDenied},
		{"lab/pve1/san/vm-71500-pvc-0b6c", codes.PermissionDenied},
		{"lab/pve1/san/vm-715-pvc-0b6c", codes.PermissionDenied},
		{"lab/pve1/nfs/7151/vm-7150-pvc-0b6c.raw", codes.PermissionDenied},
		{"lab/pve1/nfs/7150/vm-7150-x/../7151/vm-7151-pvc.raw", codes.PermissionDenied},
		{"lab/pve1/san/vm-7150-pvc..x", codes.PermissionDenied},
		{"lab/pve1/san/base-7150-disk-0", codes.PermissionDenied},
		{"lab/pve1/san/vm-7150-", codes.PermissionDenied},
		{"lab/pve1/local/vm-7150-pvc-0b6c", codes.PermissionDenied},
		{"lab/pve1/san:x/vm-7150-pvc-0b6c", codes.PermissionDenied},
		{"vm-7150-pvc-0b6c", codes.InvalidArgument},
	}
	for _, c := range cases {
		if got := status.Code(policy.Owns(c.id)); got != c.code {
			t.Errorf("%s: %v, want %v", c.id, got, c.code)
		}
	}
}

// next records what reached the CSI controller.
type next struct {
	csi.ControllerClient
	calls    []string
	attached map[string]string // the attributes of the last volume attached
}

func (n *next) CreateVolume(context.Context, *csi.CreateVolumeRequest, ...grpc.CallOption) (*csi.CreateVolumeResponse, error) {
	n.calls = append(n.calls, "CreateVolume")
	return &csi.CreateVolumeResponse{}, nil
}

func (n *next) DeleteVolume(context.Context, *csi.DeleteVolumeRequest, ...grpc.CallOption) (*csi.DeleteVolumeResponse, error) {
	n.calls = append(n.calls, "DeleteVolume")
	return &csi.DeleteVolumeResponse{}, nil
}

func (n *next) ControllerPublishVolume(_ context.Context, r *csi.ControllerPublishVolumeRequest, _ ...grpc.CallOption) (*csi.ControllerPublishVolumeResponse, error) {
	n.calls = append(n.calls, "ControllerPublishVolume")
	n.attached = r.GetVolumeContext()
	return &csi.ControllerPublishVolumeResponse{}, nil
}

func (n *next) ControllerUnpublishVolume(context.Context, *csi.ControllerUnpublishVolumeRequest, ...grpc.CallOption) (*csi.ControllerUnpublishVolumeResponse, error) {
	n.calls = append(n.calls, "ControllerUnpublishVolume")
	return &csi.ControllerUnpublishVolumeResponse{}, nil
}

func (n *next) CreateSnapshot(context.Context, *csi.CreateSnapshotRequest, ...grpc.CallOption) (*csi.CreateSnapshotResponse, error) {
	n.calls = append(n.calls, "CreateSnapshot")
	return &csi.CreateSnapshotResponse{}, nil
}

func (n *next) GetCapacity(context.Context, *csi.GetCapacityRequest, ...grpc.CallOption) (*csi.GetCapacityResponse, error) {
	n.calls = append(n.calls, "GetCapacity")
	return &csi.GetCapacityResponse{}, nil
}

func (n *next) ControllerExpandVolume(context.Context, *csi.ControllerExpandVolumeRequest, ...grpc.CallOption) (*csi.ControllerExpandVolumeResponse, error) {
	n.calls = append(n.calls, "ControllerExpandVolume")
	return &csi.ControllerExpandVolumeResponse{}, nil
}

func (n *next) ControllerModifyVolume(context.Context, *csi.ControllerModifyVolumeRequest, ...grpc.CallOption) (*csi.ControllerModifyVolumeResponse, error) {
	n.calls = append(n.calls, "ControllerModifyVolume")
	return &csi.ControllerModifyVolumeResponse{}, nil
}

func (n *next) ControllerGetVolume(context.Context, *csi.ControllerGetVolumeRequest, ...grpc.CallOption) (*csi.ControllerGetVolumeResponse, error) {
	n.calls = append(n.calls, "ControllerGetVolume")
	return &csi.ControllerGetVolumeResponse{}, nil
}

func (n *next) ValidateVolumeCapabilities(context.Context, *csi.ValidateVolumeCapabilitiesRequest, ...grpc.CallOption) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	n.calls = append(n.calls, "ValidateVolumeCapabilities")
	return &csi.ValidateVolumeCapabilitiesResponse{}, nil
}

func (n *next) DeleteSnapshot(context.Context, *csi.DeleteSnapshotRequest, ...grpc.CallOption) (*csi.DeleteSnapshotResponse, error) {
	n.calls = append(n.calls, "DeleteSnapshot")
	return &csi.DeleteSnapshotResponse{}, nil
}

func TestController(t *testing.T) {
	ctx := context.Background()
	own, foreign := "lab//san/vm-7150-pvc-1", "lab//san/vm-7200-pvc-1"
	snap := func(id string) *csi.VolumeContentSource {
		return &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{
			Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: id}}}
	}
	clone := func(id string) *csi.VolumeContentSource {
		return &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Volume{
			Volume: &csi.VolumeContentSource_VolumeSource{VolumeId: id}}}
	}
	cases := []struct {
		name   string
		call   func(c *Controller) error
		passed bool
	}{
		{"create on own storage", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"}})
			return err
		}, true},
		{"create on another storage", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "local-lvm"}})
			return err
		}, false},
		{"create from own snapshot", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				VolumeContentSource: snap(own)})
			return err
		}, true},
		{"create from foreign snapshot", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				VolumeContentSource: snap(foreign)})
			return err
		}, false},
		{"clone of foreign volume", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				VolumeContentSource: clone(foreign)})
			return err
		}, false},
		{"delete own", func(c *Controller) error {
			_, err := c.DeleteVolume(ctx, &csi.DeleteVolumeRequest{VolumeId: own})
			return err
		}, true},
		{"delete foreign", func(c *Controller) error {
			_, err := c.DeleteVolume(ctx, &csi.DeleteVolumeRequest{VolumeId: foreign})
			return err
		}, false},
		{"attach foreign", func(c *Controller) error {
			_, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{VolumeId: foreign, NodeId: "n"})
			return err
		}, false},
		{"attach own", func(c *Controller) error {
			_, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{VolumeId: own, NodeId: "n"})
			return err
		}, true},
		{"detach own", func(c *Controller) error {
			_, err := c.ControllerUnpublishVolume(ctx, &csi.ControllerUnpublishVolumeRequest{VolumeId: own, NodeId: "n"})
			return err
		}, true},
		{"snapshot of foreign", func(c *Controller) error {
			_, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap", SourceVolumeId: foreign})
			return err
		}, false},
		{"capacity of another storage", func(c *Controller) error {
			_, err := c.GetCapacity(ctx, &csi.GetCapacityRequest{Parameters: map[string]string{"storage": "local-lvm"}})
			return err
		}, false},
		{"create without a storage (the plugin refuses it)", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB})
			return err
		}, true},
		{"create with replication", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san", "replicate": "true"}})
			return err
		}, false},
		{"create with a resize", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san", "resizeSizeBytes": "1"}})
			return err
		}, false},
		{"create with a separator in a value", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san", "cache": "none,file=x"}})
			return err
		}, false},
		{"create with a separator in a mutable value", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				MutableParameters: map[string]string{"discard": "on,file=x"}})
			return err
		}, false},
		{"create in a zone that is a path", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				AccessibilityRequirements: &csi.TopologyRequirement{Preferred: []*csi.Topology{{Segments: map[string]string{"topology.kubernetes.io/zone": "pve1/qemu/100?"}}}}})
			return err
		}, false},
		{"create on a node that is a path", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				AccessibilityRequirements: &csi.TopologyRequirement{Requisite: []*csi.Topology{{Segments: map[string]string{"topology.proxmox.sinextra.dev/node": "pve1/qemu/100?"}}}}})
			return err
		}, false},
		{"capacity of a node that is a path", func(c *Controller) error {
			_, err := c.GetCapacity(ctx, &csi.GetCapacityRequest{Parameters: map[string]string{"storage": "san"},
				AccessibleTopology: &csi.Topology{Segments: map[string]string{"topology.proxmox.sinextra.dev/node": "../x"}}})
			return err
		}, false},
		{"capacity without a zone", func(c *Controller) error {
			_, err := c.GetCapacity(ctx, &csi.GetCapacityRequest{Parameters: map[string]string{"storage": "san"},
				AccessibleTopology: &csi.Topology{Segments: map[string]string{"topology.kubernetes.io/zone": ""}}})
			return err
		}, true},
		{"snapshot with a name that is a path", func(c *Controller) error {
			_, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "../snap", SourceVolumeId: own})
			return err
		}, false},
		{"create in a zone", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"},
				AccessibilityRequirements: &csi.TopologyRequirement{Requisite: []*csi.Topology{{Segments: map[string]string{"topology.kubernetes.io/region": "lab", "topology.kubernetes.io/zone": "pve-1"}}}}})
			return err
		}, true},
		{"create with a name that is a path", func(c *Controller) error {
			_, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc/n", CapacityRange: oneGiB, Parameters: map[string]string{"storage": "san"}})
			return err
		}, false},
		{"capacity of a zone that is a path", func(c *Controller) error {
			_, err := c.GetCapacity(ctx, &csi.GetCapacityRequest{Parameters: map[string]string{"storage": "san"},
				AccessibleTopology: &csi.Topology{Segments: map[string]string{"topology.kubernetes.io/zone": "../x"}}})
			return err
		}, false},
		{"snapshot into a zone that is a path", func(c *Controller) error {
			_, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap", SourceVolumeId: own, Parameters: map[string]string{"zone": "pve1#"}})
			return err
		}, false},
		{"modify onto another storage", func(c *Controller) error {
			_, err := c.ControllerModifyVolume(ctx, &csi.ControllerModifyVolumeRequest{VolumeId: own, MutableParameters: map[string]string{"storage": "local-lvm"}})
			return err
		}, false},
		{"modify with a separator in a value", func(c *Controller) error {
			_, err := c.ControllerModifyVolume(ctx, &csi.ControllerModifyVolumeRequest{VolumeId: own, MutableParameters: map[string]string{"discard": "on,file=x"}})
			return err
		}, false},
		{"modify with plain values", func(c *Controller) error {
			_, err := c.ControllerModifyVolume(ctx, &csi.ControllerModifyVolumeRequest{VolumeId: own, MutableParameters: map[string]string{"backup": "true", "diskIOPS": "500"}})
			return err
		}, true},
		{"attach with a separator in an attribute", func(c *Controller) error {
			_, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{VolumeId: own, VolumeContext: map[string]string{"cache": "none,file=x"}})
			return err
		}, false},
		{"snapshot onto another storage", func(c *Controller) error {
			_, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap", SourceVolumeId: own, Parameters: map[string]string{"storage": "local-lvm"}})
			return err
		}, false},
		{"expand own", func(c *Controller) error {
			_, err := c.ControllerExpandVolume(ctx, &csi.ControllerExpandVolumeRequest{CapacityRange: oneGiB, VolumeId: own})
			return err
		}, true},
		{"expand foreign", func(c *Controller) error {
			_, err := c.ControllerExpandVolume(ctx, &csi.ControllerExpandVolumeRequest{CapacityRange: oneGiB, VolumeId: foreign})
			return err
		}, false},
		{"modify foreign", func(c *Controller) error {
			_, err := c.ControllerModifyVolume(ctx, &csi.ControllerModifyVolumeRequest{VolumeId: foreign})
			return err
		}, false},
		{"modify own", func(c *Controller) error {
			_, err := c.ControllerModifyVolume(ctx, &csi.ControllerModifyVolumeRequest{VolumeId: own})
			return err
		}, true},
		{"get foreign", func(c *Controller) error {
			_, err := c.ControllerGetVolume(ctx, &csi.ControllerGetVolumeRequest{VolumeId: foreign})
			return err
		}, false},
		{"validate foreign", func(c *Controller) error {
			_, err := c.ValidateVolumeCapabilities(ctx, &csi.ValidateVolumeCapabilitiesRequest{VolumeId: foreign})
			return err
		}, false},
		{"delete foreign snapshot", func(c *Controller) error {
			_, err := c.DeleteSnapshot(ctx, &csi.DeleteSnapshotRequest{SnapshotId: foreign})
			return err
		}, false},
		{"delete own snapshot", func(c *Controller) error {
			_, err := c.DeleteSnapshot(ctx, &csi.DeleteSnapshotRequest{SnapshotId: own})
			return err
		}, true},
		{"unknown call", func(c *Controller) error {
			_, err := c.ListVolumes(ctx, &csi.ListVolumesRequest{})
			if status.Code(err) != codes.Unimplemented {
				t.Errorf("ListVolumes: %v, want Unimplemented", err)
			}
			return err
		}, false},
	}
	// A foreign volume's detach succeeds without reaching the plugin.
	n := &next{}
	if _, err := (&Controller{Policy: policy, Next: n}).ControllerUnpublishVolume(ctx,
		&csi.ControllerUnpublishVolumeRequest{VolumeId: foreign, NodeId: "n"}); err != nil || len(n.calls) != 0 {
		t.Errorf("detach of a foreign volume: %v, calls %v", err, n.calls)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := &next{}
			err := c.call(&Controller{Policy: policy, Next: n})
			if c.passed != (err == nil) || c.passed != (len(n.calls) == 1) {
				t.Fatalf("passed=%v, err %v, calls %v", c.passed, err, n.calls)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	if (Policy{Storages: []string{"san"}}).Validate() == nil || (Policy{VMID: 1}).Validate() == nil || policy.Validate() != nil {
		t.Fatal("Validate accepts a policy without a VMID or storage, or refuses a full one")
	}
}

// With an I/O thread a node may never see the disk (decision 0046).
func TestAttachWithoutIOThread(t *testing.T) {
	for name, attributes := range map[string]map[string]string{
		"none":                {},
		"no attributes":       nil,
		"the plugin's own":    {"iothread": "1", "backup": "0", "ssd": "1"},
		"as a StorageClass's": {"iothread": "true"},
	} {
		n := &next{}
		c := &Controller{Policy: policy, Next: n}
		_, err := c.ControllerPublishVolume(t.Context(), &csi.ControllerPublishVolumeRequest{
			VolumeId: "lab/pve1/san/vm-7150-pvc-0b6c", NodeId: "n", VolumeContext: attributes})
		if err != nil || n.attached["iothread"] != "0" || n.attached["ssd"] != attributes["ssd"] {
			t.Errorf("%s: attached with %v (%v), want iothread 0 and the rest as it was", name, n.attached, err)
		}
	}
}
