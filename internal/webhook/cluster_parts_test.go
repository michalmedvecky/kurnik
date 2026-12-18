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

package webhook

import (
	"context"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func part(kind, group string, labels map[string]any, ann map[string]any, owners ...any) map[string]any {
	md := map[string]any{"name": "web-x1", "namespace": "tenant-a"}
	if labels != nil {
		md["labels"] = labels
	}
	if ann != nil {
		md["annotations"] = ann
	}
	if len(owners) > 0 {
		md["ownerReferences"] = owners
	}
	return map[string]any{"apiVersion": group + "/v1", "kind": kind, "metadata": md}
}

func deleteRequest(t *testing.T, p ClusterParts, obj map[string]any) admission.Response {
	t.Helper()
	kind, _ := obj["kind"].(string)
	group, _, _ := strings.Cut(obj["apiVersion"].(string), "/")
	return p.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Delete, Namespace: "tenant-a", Name: "web-x1",
		Kind:      metav1.GroupVersionKind{Group: group, Version: "v1", Kind: kind},
		OldObject: runtime.RawExtension{Raw: mustJSON(t, obj)},
	}})
}

func TestClusterParts(t *testing.T) {
	running := &unstructured.Unstructured{Object: sized("web", 1, reservation(1))}
	deleting := &unstructured.Unstructured{Object: sized("old", 1, reservation(1))}
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	deleting.SetFinalizers([]string{"cluster.cluster.x-k8s.io"})
	quota := kurnikv1.Quota{VCPUs: 100, MemoryGiB: 100, DiskGiB: 1000, Clusters: 5}
	p := ClusterParts{Reader: quotaPause(t, quota, nil, running, deleting).Reader}

	of := func(c string) map[string]any { return map[string]any{labelClusterName: c} }
	owner := map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Cluster", "name": "web", "uid": "u"}
	cases := []struct {
		name    string
		obj     map[string]any
		allowed bool
	}{
		{"ProxmoxCluster of a running cluster", part("ProxmoxCluster", "infrastructure.cluster.x-k8s.io", of("web"), nil), false},
		{"control plane", part("KubeadmControlPlane", "controlplane.cluster.x-k8s.io", of("web"), nil), false},
		{"Machine", part("Machine", "cluster.x-k8s.io", of("web"), nil), false},
		{"address claim", part("IPAddressClaim", "ipam.cluster.x-k8s.io", of("web"), nil), false},
		{"by owner reference", part("ProxmoxCluster", "infrastructure.cluster.x-k8s.io", nil, nil, owner), false},
		{"cluster being deleted", part("ProxmoxCluster", "infrastructure.cluster.x-k8s.io", of("old"), nil), true},
		{"cluster gone", part("ProxmoxCluster", "infrastructure.cluster.x-k8s.io", of("gone"), nil), true},
		{"no cluster", part("ProxmoxClusterTemplate", "infrastructure.cluster.x-k8s.io", nil, nil), true},
		{"allowed on purpose", part("Machine", "cluster.x-k8s.io", of("web"), map[string]any{AnnotationAllowPartDelete: "true"}), true},
		{"clusterctl move", part("Machine", "cluster.x-k8s.io", of("web"), map[string]any{annotationDeleteForMove: ""}), true},
		{"allow-delete not true", part("Machine", "cluster.x-k8s.io", of("web"), map[string]any{AnnotationAllowPartDelete: "yes"}), false},
		{"the Cluster itself", part("Cluster", "cluster.x-k8s.io", of("web"), nil), true},
	}
	for _, c := range cases {
		r := deleteRequest(t, p, c.obj)
		if r.Allowed != c.allowed {
			t.Errorf("%s: allowed %v, want %v (%v)", c.name, r.Allowed, c.allowed, r.Result)
			continue
		}
		if !r.Allowed {
			for _, want := range []string{"[PartOfCluster]", `is part of Cluster "web"`, `delete the Cluster "web" instead`,
				AnnotationAllowPartDelete} {
				if !strings.Contains(r.Result.Message, want) {
					t.Errorf("%s: message %q lacks %q", c.name, r.Result.Message, want)
				}
			}
		}
	}
	// Without a way to read the Cluster, a part is not deleted.
	if r := deleteRequest(t, ClusterParts{}, cases[0].obj); r.Allowed {
		t.Error("deletion allowed without a reader")
	}
	if r := deleteRequest(t, ClusterParts{Reader: failingReader{}}, cases[0].obj); r.Allowed {
		t.Error("deletion allowed when the Cluster could not be read")
	}
	// An owner named Cluster from another API group is not a Cluster.
	foreign := map[string]any{"apiVersion": "example.com/v1", "kind": "Cluster", "name": "web", "uid": "u"}
	if r := deleteRequest(t, p, part("ProxmoxCluster", "infrastructure.cluster.x-k8s.io", nil, nil, foreign)); !r.Allowed {
		t.Errorf("an owner from another group counted: %v", r.Result)
	}
	// Without the request's namespace, the object's own is used.
	r := p.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Delete, OldObject: runtime.RawExtension{Raw: mustJSON(t, cases[0].obj)},
		Kind: metav1.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: "v1", Kind: "ProxmoxCluster"},
	}})
	if r.Allowed {
		t.Error("deletion allowed without the request's namespace")
	}
}
