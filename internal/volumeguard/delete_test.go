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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestDiskOwner(t *testing.T) {
	for id, want := range map[string]int{
		"lab//san/vm-7150-pvc-1":              7150,
		"lab/pve1/nfs/7150/vm-7150-pvc-1.raw": 7150,
		"lab//san/base-9000-disk-0":           0,
		"lab//san/vm-7150-pvc-1/../vm-7200-x": 0,
		"not-an-id":                           0,
	} {
		if got := DiskOwner(id); got != want {
			t.Errorf("DiskOwner(%q) = %d, want %d", id, got, want)
		}
	}
}

func TestDeletions(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	id := "lab//san/vm-7150-pvc-1"
	key := client.ObjectKey{Namespace: "tenant-a", Name: DeletionName(id)}
	exists := true
	cl := fake.NewClientBuilder().WithScheme(s).Build()
	d := &Deletions{K8s: cl, Namespace: "tenant-a", Cluster: "web", ClusterUID: "uid-web", Nodes: []string{"pve1"},
		Exists: func(context.Context, string) (bool, error) { return exists, nil }}

	// A volume that is there: the guard asks and the provisioner retries.
	if err := d.Delete(ctx, id); status.Code(err) != codes.Unavailable {
		t.Fatalf("Delete of an existing volume = %v, want Unavailable", err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, key, &cm); err != nil {
		t.Fatalf("no request: %v", err)
	}
	if cm.Data[KeyVolumeID] != id || cm.Labels[LabelVolumeDelete] != "web" || cm.Data[KeyClusterUID] != "uid-web" {
		t.Errorf("request = %+v", cm)
	}
	// Asking again keeps the one request.
	if err := d.Delete(ctx, id); status.Code(err) != codes.Unavailable {
		t.Fatalf("second Delete = %v, want Unavailable", err)
	}
	// The operator refuses: the provisioner is told why.
	cm.Annotations = map[string]string{AnnotationRefused: "some reason"}
	if err := cl.Update(ctx, &cm); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(ctx, id); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Delete after a refusal = %v, want FailedPrecondition", err)
	}
	// The same volume under another region or zone is the same request.
	if DeletionName("other/pve1/san/vm-7150-pvc-1") != key.Name {
		t.Error("a region or zone makes another request for the same volume")
	}
	if err := d.Delete(ctx, "not-an-id"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Delete of a malformed ID = %v, want InvalidArgument", err)
	}
	// A zone that is no node is refused, and asks for nothing.
	if err := d.Delete(ctx, "lab/nowhere/san/vm-7150-pvc-2"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Delete with a foreign zone = %v, want InvalidArgument", err)
	}
	var all corev1.ConfigMapList
	if err := cl.List(ctx, &all); err != nil || len(all.Items) != 1 {
		t.Fatalf("requests = %d, %v; want 1", len(all.Items), err)
	}
	// The volume is gone: done.
	exists = false
	if err := d.Delete(ctx, id); err != nil {
		t.Fatalf("Delete of a gone volume = %v", err)
	}
}

type recordingDeleter struct{ ids []string }

func (r *recordingDeleter) Delete(_ context.Context, id string) error {
	r.ids = append(r.ids, id)
	return nil
}

func TestDeleteVolumeGoesToKurnik(t *testing.T) {
	ctx := context.Background()
	del := &recordingDeleter{}
	// Next is nil: a call to the CSI controller would panic.
	c := &Controller{Policy: Policy{VMID: 7150, Storages: []string{"san"}}, Deleter: del}
	if _, err := c.DeleteVolume(ctx, &csi.DeleteVolumeRequest{VolumeId: "lab//san/vm-7150-pvc-1"}); err != nil {
		t.Fatalf("delete own: %v", err)
	}
	if _, err := c.DeleteVolume(ctx, &csi.DeleteVolumeRequest{VolumeId: "lab//san/vm-7200-pvc-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("delete foreign = %v, want PermissionDenied", err)
	}
	if len(del.ids) != 1 || del.ids[0] != "lab//san/vm-7150-pvc-1" {
		t.Errorf("asked to delete %v", del.ids)
	}
}
