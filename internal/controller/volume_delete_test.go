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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/volumeguard"
)

// fakeVolumes is Proxmox with a few VMs and their configurations.
type fakeVolumes struct {
	vms     []map[string]any
	configs map[string]map[string]any
	deleted []string // "vmid tag node volid"
	asked   func()   // called once, at the first question
}

func (f *fakeVolumes) Get(_ context.Context, path string, _ url.Values, out any) error {
	if f.asked != nil {
		f.asked()
		f.asked = nil
	}
	var v any = f.vms
	if path != "/cluster/resources" {
		v = f.configs[path]
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

func (f *fakeVolumes) DeleteThroughPlaceholder(_ context.Context, vmid int, tag, node, volid string) error {
	f.deleted = append(f.deleted, fmt.Sprintf("%d %s %s %s", vmid, tag, node, volid))
	return nil
}

func TestVolumeDeletion(t *testing.T) {
	ns := TenantNamespace("team-a")
	attached := map[string]any{"scsi1": "san:vm-7390-pvc-used,size=1G", "name": "web-cp"}
	cases := []struct {
		name    string
		id      string
		deleted string // the path deleted, or ""
		refused bool
	}{
		{"own released volume", "lab//san/vm-7390-pvc-free", "7390 kurnik-x7k2p  san:vm-7390-pvc-free", false},
		{"own volume on a node-local storage", "lab/pve2/san/vm-7390-pvc-free", "7390 kurnik-x7k2p pve2 san:vm-7390-pvc-free", false},
		{"own volume on a file storage", "lab//san/7390/vm-7390-pvc-free.raw",
			"7390 kurnik-x7k2p  san:7390/vm-7390-pvc-free.raw", false},
		{"held by its own placeholder only", "lab//san/vm-7391-pvc-left", "7391 kurnik-x7k2p  san:vm-7391-pvc-left", false},
		{"volume still attached", "lab//san/vm-7390-pvc-used", "", false},
		{"another tenant's volume", "lab//san/vm-7200-pvc-x", "", true},
		{"a node's disk", "lab//san/vm-7301-disk-0", "", true},
		{"storage not the tenant's", "lab//local-lvm/vm-7390-pvc-free", "", true},
		{"node not the environment's", "lab/elsewhere/san/vm-7390-pvc-free", "", true},
		{"not a volume ID", "san:vm-7390-pvc-free", "", true},
		{"namespace of no tenant", "lab//san/vm-7390-pvc-free", "", true},
		{"cluster being deleted", "lab//san/vm-7390-pvc-free", "", false},
		{"cluster marked while Proxmox is asked", "lab//san/vm-7390-pvc-free", "", false},
		{"cluster gone", "lab//san/vm-7390-pvc-free", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
			tenant.Spec.EnvironmentName = "lab"
			tenant.Spec.Storage = []string{"san", "local-lvm"}
			tenant.Status.Proxmox.VMIDRange = &kurnikv1.Range{Start: 7300, End: 7399}
			tenant.Status.Proxmox.ControllerVMIDs = &kurnikv1.Range{Start: 7390, End: 7399}
			env := &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "lab"}}
			env.Spec.Storage = []string{"san"}
			env.Status.Nodes = []string{"pve1", "pve2"}
			namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{LabelTenant: "team-a"}}}
			if tc.name == "namespace of no tenant" {
				namespace.Labels = nil
			}
			req := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: volumeguard.DeletionName(tc.id),
					Labels: map[string]string{volumeguard.LabelVolumeDelete: "web"}},
				Data: map[string]string{volumeguard.KeyVolumeID: tc.id},
			}
			inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
				Data: map[string]string{"id": "x7k2p"}}
			cluster := &unstructured.Unstructured{}
			cluster.SetGroupVersionKind(gvkCluster)
			cluster.SetNamespace(ns)
			cluster.SetName("web")
			cluster.SetFinalizers([]string{FinalizerVolumes})
			if tc.name == "cluster gone" {
				cluster.SetName("api")
			}
			cl := fake.NewClientBuilder().WithScheme(vmFirewallScheme(t)).
				WithObjects(tenant, env, namespace, req, inst, cluster).Build()
			mark := func() {
				if err := cl.Delete(ctx, cluster); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "cluster being deleted" {
				mark()
			}
			px := &fakeVolumes{
				vms: []map[string]any{
					{"vmid": 7301, "node": "pve1", "type": "qemu"},
					{"vmid": 7200, "node": "pve1", "type": "qemu"}, // another tenant's VM
					{"vmid": 7391, "node": "pve1", "type": "qemu"}, // a placeholder
				},
				configs: map[string]map[string]any{
					"/nodes/pve1/qemu/7301/config": attached,
					"/nodes/pve1/qemu/7200/config": {"scsi1": "san:vm-7390-pvc-free"},
					"/nodes/pve1/qemu/7391/config": {"unused0": "san:vm-7391-pvc-left"},
				},
			}
			if tc.name == "cluster marked while Proxmox is asked" {
				px.asked = mark
			}
			r := &VolumeDeletionReconciler{Client: cl, Live: cl, Recorder: record.NewFakeRecorder(10),
				Proxmox: func(context.Context, *kurnikv1.ProxmoxEnvironment) (VolumeAPI, error) { return px, nil }}
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(req)})

			var got corev1.ConfigMap
			getErr := cl.Get(ctx, client.ObjectKeyFromObject(req), &got)
			switch {
			case strings.HasPrefix(tc.name, "cluster "):
				if err != nil || len(px.deleted) != 0 {
					t.Fatalf("err = %v, deleted %v", err, px.deleted)
				}
				// The cleanup of the cluster removes the request, if there is one.
				if gone := apierrors.IsNotFound(getErr); gone != (tc.name == "cluster gone") {
					t.Errorf("request: %v", getErr)
				}
			case tc.deleted != "":
				if err != nil || len(px.deleted) != 1 || px.deleted[0] != tc.deleted {
					t.Fatalf("err = %v, deleted %v, want %s", err, px.deleted, tc.deleted)
				}
				if !apierrors.IsNotFound(getErr) {
					t.Errorf("the request stays after the deletion: %v", getErr)
				}
			case tc.refused:
				if err != nil || len(px.deleted) != 0 {
					t.Fatalf("err = %v, deleted %v", err, px.deleted)
				}
				if getErr != nil || got.Annotations[volumeguard.AnnotationRefused] == "" {
					t.Errorf("the refusal is not written: %v %+v", getErr, got.Annotations)
				}
			default: // retried
				if err == nil || len(px.deleted) != 0 || getErr != nil {
					t.Fatalf("err = %v, deleted %v, request %v", err, px.deleted, getErr)
				}
			}
		})
	}
}
