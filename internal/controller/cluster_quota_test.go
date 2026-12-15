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
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func quotaCluster(replicas int64, maxSize string) *unstructured.Unstructured {
	md := map[string]any{"name": "pool-1", "class": "worker", "replicas": replicas}
	if maxSize != "" {
		md["metadata"] = map[string]any{"annotations": map[string]any{
			"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": maxSize,
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"topology": map[string]any{
		"controlPlane": map[string]any{"replicas": int64(1)},
		"workers":      map[string]any{"machineDeployments": []any{md}},
	}}}}
}

func TestWorstCase(t *testing.T) {
	// Defaults: control plane 2 vCPU, worker 4 vCPU; one surge machine each.
	cases := []struct {
		name     string
		replicas int64
		maxSize  string
		vcpus    int
		err      bool
	}{
		{"replicas only", 2, "", 2*2 + 4*3, false},
		{"max-size above replicas", 2, "5", 2*2 + 4*6, false},
		{"max-size below replicas does not lower the reservation", 20, "0", 2*2 + 4*21, false},
		{"negative max-size", 20, "-50", 0, true},
		{"max-size not a number", 2, "lots", 0, true},
		{"negative replicas", -5, "", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, err := worstCase(quotaCluster(c.replicas, c.maxSize))
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if !c.err && q.VCPUs != c.vcpus {
				t.Fatalf("vcpus = %d, want %d", q.VCPUs, c.vcpus)
			}
		})
	}
}

func TestWorstCaseControlPlaneOverride(t *testing.T) {
	c := quotaCluster(0, "")
	cp := c.Object["spec"].(map[string]any)["topology"].(map[string]any)["controlPlane"].(map[string]any)
	cp["replicas"] = int64(3)
	cp["variables"] = map[string]any{"overrides": []any{map[string]any{
		"name": "controlPlaneSize", "value": map[string]any{"vcpus": int64(64), "memoryGiB": int64(512), "diskGiB": int64(40)},
	}}}
	q, err := worstCase(c)
	if err != nil {
		t.Fatal(err)
	}
	if want := 64*4 + 4*1; q.VCPUs != want {
		t.Fatalf("vcpus = %d, want %d", q.VCPUs, want)
	}
}
