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
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func machineDeployment(owned bool, cluster, pool string, replicas int64) map[string]any {
	l := map[string]any{labelClusterName: cluster, labelDeploymentName: pool}
	if owned {
		l[labelTopologyOwned] = ""
	}
	return map[string]any{
		"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "MachineDeployment",
		"metadata": map[string]any{"name": cluster + "-" + pool + "-x", "namespace": "tenant-a", "labels": l},
		"spec":     map[string]any{"replicas": replicas},
	}
}

func TestMachineQuota(t *testing.T) {
	web := sized("web", 2, reservation(2))
	pools := web["spec"].(map[string]any)["topology"].(map[string]any)["workers"].(map[string]any)
	pools["machineDeployments"] = append(pools["machineDeployments"].([]any), map[string]any{
		"name": "auto", "class": "worker", "replicas": int64(1),
		"metadata": map[string]any{"annotations": map[string]any{annotationMaxSize: "5"}},
	})
	big := kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}
	md := &unstructured.Unstructured{Object: machineDeployment(true, "web", "pool-1", 2)}
	reader := quotaPause(t, big, nil, &unstructured.Unstructured{Object: web}, md).Reader
	m := MachineQuota{Reader: reader}
	pool := map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "MachinePool",
		"metadata": map[string]any{"name": "mp", "namespace": "tenant-a"}, "spec": map[string]any{"replicas": int64(1)}}
	unowned := machineDeployment(false, "web", "pool-1", 1)
	copyOf := machineDeployment(true, "web", "pool-1", 1)
	copyOf["metadata"].(map[string]any)["name"] = "copy"
	moved := machineDeployment(true, "web", "pool-1", 1)
	moved["metadata"].(map[string]any)["name"] = "web-auto-x"

	cases := []struct {
		name     string
		op       admissionv1.Operation
		old, new map[string]any
		reason   string
	}{
		{"topology creates a pool", admissionv1.Create, nil, machineDeployment(true, "web", "pool-1", 2), ""},
		{"replicas over the pool", admissionv1.Update, machineDeployment(true, "web", "pool-1", 2),
			machineDeployment(true, "web", "pool-1", 3), reasonOverPoolMaximum},
		{"autoscaler within its maximum", admissionv1.Update, machineDeployment(true, "web", "auto", 1),
			machineDeployment(true, "web", "auto", 5), ""},
		{"autoscaler past its maximum", admissionv1.Update, machineDeployment(true, "web", "auto", 5),
			machineDeployment(true, "web", "auto", 6), reasonOverPoolMaximum},
		{"shrink", admissionv1.Update, machineDeployment(true, "web", "pool-1", 2),
			machineDeployment(true, "web", "pool-1", 1), ""},
		{"standalone", admissionv1.Create, nil, unowned, reasonManagedTopologyOnly},
		{"old standalone, no growth", admissionv1.Update, unowned, unowned, ""},
		{"label removed", admissionv1.Update, machineDeployment(true, "web", "pool-1", 2),
			machineDeployment(false, "web", "pool-1", 2), reasonManagedTopologyOnly},
		{"unknown pool", admissionv1.Create, nil, machineDeployment(true, "web", "nope", 1), reasonManagedTopologyOnly},
		{"unknown cluster", admissionv1.Create, nil, machineDeployment(true, "gone", "pool-1", 1), reasonManagedTopologyOnly},
		{"machine pool", admissionv1.Create, nil, pool, reasonManagedTopologyOnly},
		{"copy of a pool's labels", admissionv1.Create, nil, copyOf, reasonOverPoolMaximum},
		{"moved to another pool", admissionv1.Update, machineDeployment(true, "web", "pool-1", 1),
			machineDeployment(true, "web", "auto", 1), ""},
		{"moved to a pool it overfills", admissionv1.Update, machineDeployment(true, "web", "auto", 1),
			moved, reasonOverPoolMaximum},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := admissionv1.AdmissionRequest{Operation: c.op, Namespace: "tenant-a"}
			if c.old != nil {
				b, _ := json.Marshal(c.old)
				req.OldObject = runtime.RawExtension{Raw: b}
			}
			b, _ := json.Marshal(c.new)
			req.Object = runtime.RawExtension{Raw: b}
			r := m.Handle(context.Background(), admission.Request{AdmissionRequest: req})
			if c.reason == "" {
				if !r.Allowed {
					t.Fatalf("refused: %s", r.Result.Message)
				}
				return
			}
			if r.Allowed || !strings.HasPrefix(r.Result.Message, c.reason) {
				t.Fatalf("want %s, got allowed=%v %v", c.reason, r.Allowed, r.Result)
			}
		})
	}
}

func TestMachineQuotaScale(t *testing.T) {
	web := sized("web", 2, reservation(2))
	big := kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}
	md := &unstructured.Unstructured{Object: machineDeployment(true, "web", "pool-1", 2)}
	m := MachineQuota{Reader: quotaPause(t, big, nil, &unstructured.Unstructured{Object: web}, md).Reader}
	scale := func(n int64) []byte {
		b, _ := json.Marshal(map[string]any{"apiVersion": "autoscaling/v1", "kind": "Scale",
			"metadata": map[string]any{"name": md.GetName(), "namespace": "tenant-a"}, "spec": map[string]any{"replicas": n}})
		return b
	}
	for _, c := range []struct {
		to      int64
		allowed bool
	}{{2, true}, {1, true}, {3, false}} {
		r := m.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update, Namespace: "tenant-a", Name: md.GetName(), SubResource: "scale",
			Resource:  metav1.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "machinedeployments"},
			OldObject: runtime.RawExtension{Raw: scale(2)}, Object: runtime.RawExtension{Raw: scale(c.to)},
		}})
		if r.Allowed != c.allowed {
			t.Fatalf("scale to %d: allowed=%v %v", c.to, r.Allowed, r.Result)
		}
	}
}
