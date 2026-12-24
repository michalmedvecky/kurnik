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
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// vmsOnly is Proxmox with VMs and what their configurations hold.
type vmsOnly struct {
	holds map[int]string // VMID: volume
	names map[int]string
	err   error
}

func (f vmsOnly) Get(_ context.Context, path string, q url.Values, out any) error {
	if f.err != nil {
		return f.err
	}
	vms := []map[string]any{}
	var v any
	for id, name := range f.names {
		vms = append(vms, map[string]any{"vmid": id, "name": name, "node": "pve1", "type": "qemu"})
		if path == "/nodes/pve1/qemu/"+name[len(name)-4:]+"/config" {
			// What is being unplugged shows only in the running configuration.
			conf := map[string]any{"cores": 2}
			if q != nil {
				conf["scsi1"] = f.holds[id] + ",size=1G"
			}
			v = conf
		}
	}
	if path == "/cluster/resources" {
		v = vms
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

type failingList struct{ client.Reader }

func (failingList) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("no answer")
}

func TestRetained(t *testing.T) {
	const kept, own = "lab//san/vm-7190-pvc-1", "lab//san/vm-7150-pvc-1"
	now := metav1.Now()
	object := func(uid string, releasing bool) *kurnikv1.RetainedVolume {
		v := &kurnikv1.RetainedVolume{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "vm-7190-pvc-1"},
			Status: kurnikv1.RetainedVolumeStatus{VolumeID: "san:vm-7190-pvc-1", ClusterUID: types.UID(uid)}}
		if releasing {
			v.Status.ReleasingSince = &now
		}
		return v
	}
	ownObject := object("other", false)
	ownObject.Status.VolumeID = "san:vm-7150-pvc-1"
	onNode := object("me", false)
	onNode.Status.ProxmoxNode = "pve2"

	elsewhere := object("other", false)
	elsewhere.Status.ProxmoxNode = "pve2"

	const attach, detach, expand, snapshot, clone, remove = "attach", "detach", "expand", "snapshot", "clone", "remove"
	call := func(c *Controller, what, id string, attributes map[string]string) error {
		var err error
		switch what {
		case attach:
			_, err = c.ControllerPublishVolume(t.Context(), &csi.ControllerPublishVolumeRequest{VolumeId: id, NodeId: "web-7101/7101", VolumeContext: attributes})
		case detach:
			_, err = c.ControllerUnpublishVolume(t.Context(), &csi.ControllerUnpublishVolumeRequest{VolumeId: id, NodeId: "web-7101"})
		case expand:
			_, err = c.ControllerExpandVolume(t.Context(), &csi.ControllerExpandVolumeRequest{VolumeId: id, CapacityRange: oneGiB})
		case snapshot:
			_, err = c.CreateSnapshot(t.Context(), &csi.CreateSnapshotRequest{Name: "s", SourceVolumeId: id})
		case clone:
			_, err = c.CreateVolume(t.Context(), &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: oneGiB, VolumeContentSource: &csi.VolumeContentSource{
				Type: &csi.VolumeContentSource_Volume{Volume: &csi.VolumeContentSource_VolumeSource{VolumeId: id}}}})
		case remove:
			_, err = c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: id})
		}
		return err
	}
	all := []string{attach, detach, expand, snapshot, clone, remove}
	for name, tc := range map[string]struct {
		object     *kurnikv1.RetainedVolume
		id         string
		holder     int // the VM that has the volume
		unread     bool
		proxmox    error
		storages   []string
		gone       bool
		attributes map[string]string
		passed     []string // what reaches the plugin
		answered   []string // what the guard answers itself
	}{
		"no object, own volume":        {id: own, passed: all},
		"no object, another cluster's": {id: kept, answered: []string{detach}},
		"mine":                         {object: object("me", false), id: kept, passed: []string{attach, detach, expand, remove}},
		"mine, on this node already":   {object: object("me", false), id: kept, holder: 7101, passed: []string{attach, detach, expand, remove}},
		"mine, but another VM has it":  {object: object("me", false), id: kept, holder: 7102, passed: []string{detach, expand, remove}},
		"mine, Proxmox does not say":   {object: object("me", false), id: kept, proxmox: errors.New("no"), passed: []string{detach, expand, remove}},
		// What plugin v0.23.0 writes on a volume of a class without options.
		"own volume, the plugin's attributes": {id: own, attributes: map[string]string{"storage": "san", "backup": "0", "iothread": "1", "replicate": "0", "ssd": "1", "discard": "on",
			"storage.kubernetes.io/csiProvisionerIdentity": "1798103101052-8081-csi.proxmox.sinextra.dev"}, passed: all},
		"own volume, replicated":            {id: own, attributes: map[string]string{"replicate": "1"}, passed: []string{detach, expand, snapshot, clone, remove}},
		"mine, replicated":                  {object: object("me", false), id: kept, attributes: map[string]string{"replicate": "true"}, passed: []string{detach, expand, remove}},
		"mine, on a storage no longer ours": {object: object("me", false), id: kept, storages: []string{"nfs"}, passed: []string{detach}},
		"leaving me":                        {object: object("me", true), id: kept, holder: 7101, passed: []string{detach}},
		"leaving me, deleted since":         {object: object("me", true), id: kept, gone: true, passed: []string{detach}, answered: []string{remove}},
		// The guard sees nothing on such a storage, which does not mean gone.
		"on a storage no longer ours": {object: object("me", true), id: kept, storages: []string{"nfs"}, gone: true, passed: []string{detach}},
		"no VMID of the tenant":       {id: "lab//san/vm-8190-pvc-1", gone: true, answered: []string{detach}},
		"nobody's":                    {object: object("", false), id: kept, answered: []string{detach}},
		"another cluster's":           {object: object("other", false), id: kept, holder: 7102, answered: []string{detach}},
		// After a restore of the management cluster the status is of an
		// earlier time, but the VM has the volume.
		"another cluster's, but on my VM":                       {object: object("other", false), id: kept, holder: 7101, passed: []string{detach}},
		"another's, Proxmox does not say":                       {object: object("other", false), id: kept, proxmox: errors.New("no")},
		"my own name, but given away":                           {object: ownObject, id: own, answered: []string{detach}},
		"mine, on another Proxmox node":                         {object: onNode, id: "lab/pve1/san/vm-7190-pvc-1", answered: []string{detach}},
		"mine, the ID names the right one":                      {object: onNode, id: "lab/pve2/san/vm-7190-pvc-1", passed: []string{attach, detach, expand, remove}},
		"another's, my VM has one of that name on another node": {object: elsewhere, id: "lab/pve2/san/vm-7190-pvc-1", holder: 7101, answered: []string{detach}},
		"objects cannot be read":                                {object: object("me", false), id: kept, unread: true},
		"objects cannot be read, own":                           {id: own, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := runtime.NewScheme()
			if err := kurnikv1.AddToScheme(s); err != nil {
				t.Fatal(err)
			}
			b := fake.NewClientBuilder().WithScheme(s)
			if tc.object != nil {
				b = b.WithObjects(tc.object.DeepCopy())
			}
			var k8s client.Reader = b.Build()
			if tc.unread {
				k8s = failingList{}
			}
			px := vmsOnly{err: tc.proxmox, holds: map[int]string{tc.holder: "san:vm-7190-pvc-1", 7190: "san:vm-7190-pvc-1"},
				names: map[int]string{7101: "web-7101", 7102: "api-7102", 7190: "volumes-7190"}}
			p := policy
			if tc.storages != nil {
				p.Storages = tc.storages
			}
			for _, what := range all {
				n := &next{}
				c := &Controller{Policy: p, Next: n, Retained: &Retained{K8s: k8s, Namespace: "tenant-a", ClusterUID: "me",
					Controllers: kurnikv1.Range{Start: 7150, End: 7199}, Proxmox: px,
					Exists: func(context.Context, string) (bool, error) { return !tc.gone, nil }}}
				err := call(c, what, tc.id, tc.attributes)
				passed, answered := slices.Contains(tc.passed, what), slices.Contains(tc.answered, what)
				if (len(n.calls) == 1) != passed || (err == nil) != (passed || answered) {
					t.Errorf("%s: %v, reached the plugin: %v", what, err, n.calls)
				}
				if tc.unread && status.Code(err) != codes.Unavailable {
					t.Errorf("%s: %v, want Unavailable", what, err)
				}
			}
		})
	}
}
