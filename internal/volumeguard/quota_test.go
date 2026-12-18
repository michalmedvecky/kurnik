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
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	if path == "/cluster/resources" {
		type res struct {
			Storage string `json:"storage"`
			Node    string `json:"node"`
			Shared  int    `json:"shared"`
		}
		b, _ := json.Marshal([]res{{"san", "pve1", 1}, {"san", "pve2", 1}, {"local", "pve1", 0}, {"local", "pve2", 0}})
		return json.Unmarshal(b, out)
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
		Spec:   kurnikv1.TenantSpec{Quota: kurnikv1.TenantQuota{Quota: kurnikv1.Quota{DiskGiB: 100}}},
		Status: kurnikv1.TenantStatus{Usage: &kurnikv1.TenantUsage{Reserved: kurnikv1.Quota{DiskGiB: 80}}}}
	return &Quota{Tenant: "a", Controllers: kurnikv1.Range{Start: 7150, End: 7159}, Nodes: []string{"pve1", "pve2"},
		Storages: []string{"san", "local"}, K8s: fake.NewClientBuilder().WithScheme(s).WithObjects(tenant).Build(), Proxmox: px}
}

// The tenant has 100 GiB, its clusters reserve 80, and its volumes take 10
// (6 on the shared storage, 2 on each node's local one): 10 GiB are left.
var lab = storageFake{
	"/cluster/resources": {},
	"/nodes/pve1/storage/san/content": {{"san:vm-7150-pvc-a", 7150, 6 * gib}, {"san:vm-7300-pvc-x", 7300, 50 * gib},
		{"san:vm-7010-disk-0", 7010, 40 * gib}},
	"/nodes/pve2/storage/san/content":   {{"san:vm-7150-pvc-a", 7150, 6 * gib}, {"san:vm-7300-pvc-x", 7300, 50 * gib}},
	"/nodes/pve1/storage/local/content": {{"local:7151/vm-7151-pvc-b.raw", 7151, 2 * gib}},
	"/nodes/pve2/storage/local/content": {{"local:vm-7151-pvc-c", 7151, 2 * gib}},
}

func TestQuota(t *testing.T) {
	ctx := context.Background()
	q := quotaFor(t, lab)
	cases := []struct {
		name string
		ask  Ask
		code codes.Code
	}{
		{"new volume that fits", Ask{Target: "vm-7150-pvc-n", Size: 10 * gib}, codes.OK},
		{"new volume too large", Ask{Target: "vm-7150-pvc-n", Size: 10*gib + 1}, codes.ResourceExhausted},
		{"expand by what is left", Ask{Target: "vm-7150-pvc-a", Size: 16 * gib}, codes.OK},
		{"expand past it", Ask{Target: "vm-7150-pvc-a", Size: 17 * gib}, codes.ResourceExhausted},
		{"shrink or same size", Ask{Target: "vm-7150-pvc-a", Size: gib}, codes.OK},
		{"retried create of a volume that exists", Ask{Target: "vm-7151-pvc-b", Size: 12 * gib}, codes.OK},
		{"copy of a source larger than asked", Ask{Target: "vm-7150-pvc-n", Size: gib,
			Source: "lab//san/vm-7150-pvc-a"}, codes.OK},
	}
	for _, c := range cases {
		release, err := q.Check(ctx, c.ask)
		if status.Code(err) != c.code {
			t.Errorf("%s: %v, want %v", c.name, err, c.code)
		}
		if err == nil {
			release()
		}
		if c.code == codes.ResourceExhausted && !strings.Contains(err.Error(), "diskGiB") {
			t.Errorf("%s: the refusal does not say what to do: %v", c.name, err)
		}
	}
}

func TestQuotaCopyAndRounding(t *testing.T) {
	ctx := context.Background()
	big := storageFake{}
	maps.Copy(big, lab)
	big["/nodes/pve1/storage/san/content"] = append(slices.Clone(lab["/nodes/pve1/storage/san/content"]),
		storageEntry{"san:vm-7150-pvc-big", 7150, 4 * gib})
	q := quotaFor(t, big)
	// 6 GiB are left: a copy of the 6 GiB volume fits, of it and one more byte not.
	if _, err := q.Check(ctx, Ask{Target: "vm-7150-snap-1", Source: "lab//san/vm-7150-pvc-a"}); err != nil {
		t.Errorf("copy that fits: %v", err)
	}
	q = quotaFor(t, big)
	if _, err := q.Check(ctx, Ask{Target: "vm-7150-pvc-n", Size: 6*gib + 1}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("one byte over, rounded up to the plugin's 512 MiB: %v", err)
	}
}

// What the guard has let through counts until the call returns.
func TestQuotaInFlight(t *testing.T) {
	ctx := context.Background()
	q := quotaFor(t, lab)
	release, err := q.Check(ctx, Ask{Target: "vm-7150-pvc-1", Size: 8 * gib})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Check(ctx, Ask{Target: "vm-7150-pvc-2", Size: 8 * gib}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a second create while the first runs: %v", err)
	}
	if r2, err := q.Check(ctx, Ask{Target: "vm-7150-pvc-1", Size: 8 * gib}); err != nil {
		t.Errorf("a retry of the same create: %v", err)
	} else {
		r2()
	}
	release()
	if _, err := q.Check(ctx, Ask{Target: "vm-7150-pvc-2", Size: 8 * gib}); err != nil {
		t.Errorf("after the first returned: %v", err)
	}
	var wg sync.WaitGroup
	var passed atomic.Int32
	q = quotaFor(t, lab)
	for i := range 20 {
		wg.Go(func() {
			if _, err := q.Check(ctx, Ask{Target: fmt.Sprintf("vm-7150-pvc-c%d", i), Size: 4 * gib}); err == nil {
				passed.Add(1)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 2 {
		t.Errorf("%d of 20 concurrent 4 GiB creates passed with 10 GiB left, want 2", passed.Load())
	}
}

func TestQuotaFailsClosed(t *testing.T) {
	ctx := context.Background()
	// A node-local storage on a node that cannot be read.
	local := storageFake{}
	maps.Copy(local, lab)
	delete(local, "/nodes/pve2/storage/local/content")
	if _, err := quotaFor(t, local).Check(ctx, Ask{Target: "vm-7150-pvc-n", Size: gib}); status.Code(err) != codes.Unavailable {
		t.Errorf("unreadable node-local storage: %v, want Unavailable", err)
	}
	// A shared storage is read on any node.
	shared := storageFake{}
	maps.Copy(shared, lab)
	delete(shared, "/nodes/pve1/storage/san/content")
	if _, err := quotaFor(t, shared).Check(ctx, Ask{Target: "vm-7150-pvc-n", Size: gib}); err != nil {
		t.Errorf("shared storage readable on one node: %v", err)
	}
}

// The guard checks the quota on create, expand, snapshot and an attach that
// resizes.
func TestControllerQuota(t *testing.T) {
	ctx := context.Background()
	c := &Controller{Policy: Policy{VMID: 7150, Storages: []string{"san", "local"}}, Quota: quotaFor(t, lab), Next: &next{}}
	big := &csi.CapacityRange{RequiredBytes: 11 * gib}
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n", CapacityRange: big,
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
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{Name: "pvc-n",
		Parameters: map[string]string{"storage": "san"}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("create without a size: %v", err)
	}
	// Two snapshots of the 6 GiB volume: the first fits in the 10 GiB left.
	c.Quota = quotaFor(t, lab)
	if _, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap-1",
		SourceVolumeId: "lab//san/vm-7150-pvc-a"}); err != nil {
		t.Errorf("snapshot that fits: %v", err)
	}
	if _, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap-2",
		SourceVolumeId: "lab//san/vm-7150-pvc-a"}); err != nil {
		t.Errorf("a second snapshot once the first returned (the fake lists no copy): %v", err)
	}
	q := quotaFor(t, lab)
	hold, _ := q.Check(ctx, Ask{Target: "vm-7150-other", Size: 5 * gib})
	c.Quota = q
	if _, err := c.CreateSnapshot(ctx, &csi.CreateSnapshotRequest{Name: "snap-3",
		SourceVolumeId: "lab//san/vm-7150-pvc-a"}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("snapshot past the quota: %v", err)
	}
	hold()
}
