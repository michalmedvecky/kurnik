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
	"math"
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
			q, err := worstCase(quotaCluster(c.replicas, c.maxSize), nil)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if !c.err && q.VCPUs != c.vcpus {
				t.Fatalf("vcpus = %d, want %d", q.VCPUs, c.vcpus)
			}
		})
	}
}

func TestWorstCaseRolloutSurge(t *testing.T) {
	cases := []struct {
		name    string
		surge   any
		maxSize string
		workers int // machines of the pool reserved
		err     bool
	}{
		{"a number", int64(3), "", 5 + 3, false},
		{"a number decoded as float64", float64(3), "", 5 + 3, false},
		{"0 still counts the machine being replaced", int64(0), "", 5 + 1, false},
		{"negative counts as the least", int64(-4), "", 5 + 1, false},
		{"100%", "100%", "", 5 + 5, false},
		{"a percentage rounds up", "21%", "", 5 + 2, false},
		{"0%", "0%", "", 5 + 1, false},
		{"a percentage of the autoscaler maximum", "50%", "10", 10 + 5, false},
		{"above 100%", "300%", "", 5 + 15, false},
		{"not a percentage", "3", "", 0, true},
		{"not a number", "many%", "", 0, true},
		{"another type", true, "", 0, true},
		{"too many", int64(math.MaxInt64), "", 0, true},
		{"too many together", int64(math.MaxInt32), "", 0, true},
		{"too many as a percentage", "2147483647%", "10000", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := quotaCluster(5, c.maxSize)
			mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
			mds[0].(map[string]any)["rollout"] = map[string]any{"strategy": map[string]any{
				"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": c.surge}}}
			if err := unstructured.SetNestedSlice(u.Object, mds, "spec", "topology", "workers", "machineDeployments"); err != nil {
				t.Fatal(err)
			}
			q, err := worstCase(u, nil)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if want := 2*2 + 4*c.workers; !c.err && q.VCPUs != want {
				t.Fatalf("vcpus = %d, want %d", q.VCPUs, want)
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
	q, err := worstCase(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := 64*4 + 4*1; q.VCPUs != want {
		t.Fatalf("vcpus = %d, want %d", q.VCPUs, want)
	}
}

// A pool without replicas has as many machines as its MachineDeployment, and
// a new one starts at its min-size.
func TestWorstCaseUnsetReplicas(t *testing.T) {
	const autoscaler = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-"
	cases := []struct {
		name     string
		set      any
		min, max string
		live     map[string]int
		vcpus    int
	}{
		{"new", nil, "", "", nil, 2*2 + 4*2},
		{"live above max-size", nil, "1", "1", map[string]int{"pool-1": 10}, 2*2 + 4*11},
		{"live below max-size", nil, "1", "5", map[string]int{"pool-1": 3}, 2*2 + 4*6},
		{"live of another pool", nil, "", "", map[string]int{"pool-2": 10}, 2*2 + 4*2},
		{"replicas set", int64(2), "", "", map[string]int{"pool-1": 10}, 2*2 + 4*3},
		{"min-size above max-size", nil, "10", "1", nil, 2*2 + 4*11},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ann := map[string]any{}
			if c.min != "" {
				ann[autoscaler+"min-size"] = c.min
			}
			if c.max != "" {
				ann[autoscaler+"max-size"] = c.max
			}
			md := map[string]any{"name": "pool-1", "metadata": map[string]any{"annotations": ann}}
			if c.set != nil {
				md["replicas"] = c.set
			}
			u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"topology": map[string]any{
				"workers": map[string]any{"machineDeployments": []any{md}}}}}}
			q, err := worstCase(u, c.live)
			if err != nil || q.VCPUs != c.vcpus {
				t.Fatalf("vcpus = %d, error %v; want %d", q.VCPUs, err, c.vcpus)
			}
		})
	}
}
