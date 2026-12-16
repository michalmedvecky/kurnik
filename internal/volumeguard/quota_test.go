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
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// storageFake answers storage content listings by path.
type storageFake map[string][]storageEntry

func (f storageFake) Get(_ context.Context, path string, _ url.Values, out any) error {
	c, ok := f[path]
	if !ok {
		return errors.New("unreachable")
	}
	*(out.(*[]storageEntry)) = c
	return nil
}

func quotaFor(t *testing.T, px Lister) *Quota {
	t.Helper()
	s := runtime.NewScheme()
	if err := kurnikv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"},
		Spec:   kurnikv1.TenantSpec{Quota: kurnikv1.Quota{DiskGiB: 100}},
		Status: kurnikv1.TenantStatus{Usage: &kurnikv1.TenantUsage{Reserved: kurnikv1.Quota{DiskGiB: 80}}}}
	return &Quota{Tenant: "a", Controllers: kurnikv1.Range{Start: 7150, End: 7159}, Nodes: []string{"pve1", "pve2"},
		Storages: []string{"san", "local"}, K8s: fake.NewClientBuilder().WithScheme(s).WithObjects(tenant).Build(), Proxmox: px}
}

// The tenant has 100 GiB, its clusters reserve 80, and its volumes take 10
// (6 on the shared storage, 2 on each node's local one): 10 GiB are left.
var lab = storageFake{
	"/nodes/pve1/storage/san/content": {{"san:vm-7150-pvc-a", 7150, 6 * gib}, {"san:vm-7300-pvc-x", 7300, 50 * gib},
		{"san:vm-7150-disk-0", 7001, 40 * gib}},
	"/nodes/pve2/storage/san/content":   {{"san:vm-7150-pvc-a", 7150, 6 * gib}, {"san:vm-7300-pvc-x", 7300, 50 * gib}},
	"/nodes/pve1/storage/local/content": {{"local:vm-7151-pvc-b", 7151, 2 * gib}},
	"/nodes/pve2/storage/local/content": {{"local:vm-7151-pvc-c", 7151, 2 * gib}},
}

func TestQuota(t *testing.T) {
	ctx := context.Background()
	q := quotaFor(t, lab)
	cases := []struct {
		name string
		id   string
		size int64
		code codes.Code
	}{
		{"new volume that fits", "", 10 * gib, codes.OK},
		{"new volume too large", "", 10*gib + 1, codes.ResourceExhausted},
		{"expand by what is left", "lab//san/vm-7150-pvc-a", 16 * gib, codes.OK},
		{"expand past it", "lab//san/vm-7150-pvc-a", 17 * gib, codes.ResourceExhausted},
		{"shrink or same size", "lab//san/vm-7150-pvc-a", 1 * gib, codes.OK},
	}
	for _, c := range cases {
		err := q.Check(ctx, c.id, c.size)
		if status.Code(err) != c.code {
			t.Errorf("%s: %v, want %v", c.name, err, c.code)
		}
		if c.code == codes.ResourceExhausted && !strings.Contains(err.Error(), "diskGiB") {
			t.Errorf("%s: the refusal does not say what to do: %v", c.name, err)
		}
	}
	// A storage no node can list fails closed.
	broken := storageFake{"/nodes/pve1/storage/san/content": lab["/nodes/pve1/storage/san/content"]}
	if err := quotaFor(t, broken).Check(ctx, "", gib); status.Code(err) != codes.Unavailable {
		t.Errorf("unreadable storage: %v, want Unavailable", err)
	}
}

// The guard checks the quota on create, expand and an attach that resizes.
func TestControllerQuota(t *testing.T) {
	ctx := context.Background()
	c := &Controller{Policy: Policy{VMID: 7150, Storages: []string{"san", "local"}}, Quota: quotaFor(t, lab), Next: &next{}}
	big := &csi.CapacityRange{RequiredBytes: 11 * gib}
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{CapacityRange: big,
		Parameters: map[string]string{"storage": "san"}}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("create past the quota: %v", err)
	}
	if _, err := c.ControllerExpandVolume(ctx, &csi.ControllerExpandVolumeRequest{VolumeId: "lab//san/vm-7150-pvc-a",
		CapacityRange: &csi.CapacityRange{RequiredBytes: 100 * gib}}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("expand past the quota: %v", err)
	}
	if _, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{VolumeId: "lab//san/vm-7150-pvc-a",
		VolumeContext: map[string]string{ParamResizeSizeBytes: "1099511627776"}}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("attach that grows past the quota: %v", err)
	}
	if _, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{VolumeId: "lab//san/vm-7150-pvc-a",
		VolumeContext: map[string]string{ParamResizeSizeBytes: "x"}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("attach with a bad size: %v", err)
	}
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Parameters: map[string]string{"storage": "san"}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("create without a size: %v", err)
	}
}
