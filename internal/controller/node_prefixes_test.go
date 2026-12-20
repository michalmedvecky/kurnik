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
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func TestNodePrefixes(t *testing.T) {
	got, err := nodePrefixes([]string{"192.0.2.20-192.0.2.23", "192.0.2.64/30", "192.0.2.100"}, "192.0.2.21", "198.51.100.7")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.20/32", "192.0.2.22/31", "192.0.2.64/30", "192.0.2.100/32"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := nodePrefixes([]string{"192.0.2.30-192.0.2.20"}); err == nil {
		t.Error("a reversed range was taken")
	}
}

// A granted cluster's node prefixes follow the tenant's node pool and
// never include the cluster's own API endpoint or LoadBalancer addresses;
// a cluster granted before the field existed gets it.
func TestRefreshNodePrefixes(t *testing.T) {
	ctx := context.Background()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue})
	_ = unstructured.SetNestedSlice(c.Object, []any{map[string]any{"name": "kurnik", "value": map[string]any{
		"controlPlaneEndpoint":  "192.0.2.20",
		"loadBalancerAddresses": []any{"192.0.2.200"},
		"network":               map[string]any{"gateway": "192.0.2.1", "prefix": int64(24)},
	}}}, "spec", "topology", "variables")
	_ = unstructured.SetNestedMap(c.Object, map[string]any{"name": "standard-v0.2.0", "namespace": SystemNamespace},
		"spec", "topology", "classRef")
	// The same cluster on a class release without the field.
	old := c.DeepCopy()
	old.SetName("old")
	_ = unstructured.SetNestedField(old.Object, "standard-v0.1.0", "spec", "topology", "classRef", "name")
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}, Spec: kurnikv1.TenantSpec{
		Network: kurnikv1.TenantNetwork{Subnets: []kurnikv1.Subnet{{CIDR: "192.0.2.0/24", Gateway: "192.0.2.1",
			Addresses: []string{"192.0.2.20-192.0.2.23"}}}}}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(c, old, tenant, testClass("standard-v0.2.0", true), testClass("standard-v0.1.0", false)).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl}
	prefixes := func() []any {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(gvkCluster)
		if err := cl.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
			t.Fatal(err)
		}
		vars, _, _ := unstructured.NestedSlice(got.Object, "spec", "topology", "variables")
		var v map[string]any
		variable(vars, "kurnik", &v)
		p, _ := v["network"].(map[string]any)["nodePrefixes"].([]any)
		return p
	}
	refresh := func() {
		t.Helper()
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(gvkCluster)
		_ = cl.Get(ctx, client.ObjectKeyFromObject(c), got)
		if err := r.refreshNodePrefixes(ctx, got, "team-a"); err != nil {
			t.Fatal(err)
		}
	}

	refresh()
	if got := prefixes(); !reflect.DeepEqual(got, []any{"192.0.2.21/32", "192.0.2.22/31"}) {
		t.Fatalf("prefixes %v, want the pool without the endpoint", got)
	}
	// The pool grows (and now also holds the LoadBalancer address).
	tenant.Spec.Network.Subnets[0].Addresses = []string{"192.0.2.20-192.0.2.23", "192.0.2.200-192.0.2.201"}
	if err := cl.Update(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	refresh()
	if got := prefixes(); !reflect.DeepEqual(got, []any{"192.0.2.21/32", "192.0.2.22/31", "192.0.2.201/32"}) {
		t.Fatalf("prefixes %v after the pool grew", got)
	}
	// Nothing to change: no write.
	before := &unstructured.Unstructured{}
	before.SetGroupVersionKind(gvkCluster)
	_ = cl.Get(ctx, client.ObjectKeyFromObject(c), before)
	refresh()
	after := &unstructured.Unstructured{}
	after.SetGroupVersionKind(gvkCluster)
	_ = cl.Get(ctx, client.ObjectKeyFromObject(c), after)
	if before.GetResourceVersion() != after.GetResourceVersion() {
		t.Error("the cluster was written although nothing changed")
	}
	// A class that does not declare the field: Cluster API would refuse it.
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gvkCluster)
	_ = cl.Get(ctx, client.ObjectKeyFromObject(old), got)
	rv := got.GetResourceVersion()
	if err := r.refreshNodePrefixes(ctx, got, "team-a"); err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(ctx, client.ObjectKeyFromObject(old), got)
	if got.GetResourceVersion() != rv {
		t.Error("a cluster of a class without nodePrefixes was given them")
	}
	// An earlier build gave it the field anyway: Cluster API would refuse
	// every update of the cluster, its deletion included, so it goes.
	vars, _, _ := unstructured.NestedSlice(got.Object, "spec", "topology", "variables")
	var v map[string]any
	variable(vars, "kurnik", &v)
	v["network"].(map[string]any)["nodePrefixes"] = []any{"192.0.2.21/32"}
	if err := setVariable(got, "kurnik", v); err != nil {
		t.Fatal(err)
	}
	if err := cl.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := r.refreshNodePrefixes(ctx, got, "team-a"); err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(ctx, client.ObjectKeyFromObject(old), got)
	vars, _, _ = unstructured.NestedSlice(got.Object, "spec", "topology", "variables")
	v = nil
	variable(vars, "kurnik", &v)
	if _, ok := v["network"].(map[string]any)["nodePrefixes"]; ok {
		t.Error("nodePrefixes kept on a cluster whose class does not declare them")
	}
	if v["controlPlaneEndpoint"] != "192.0.2.20" {
		t.Errorf("the rest of the variable changed: %v", v)
	}
	if dropUndeclaredNodePrefixes(got) {
		t.Error("dropped nodePrefixes from a cluster that has none")
	}
}

// testClass is a ClusterClass in kurnik-system whose variable kurnik
// declares network.nodePrefixes or not.
func testClass(name string, nodePrefixes bool) *unstructured.Unstructured {
	network := map[string]any{"gateway": map[string]any{"type": "string"}}
	if nodePrefixes {
		network["nodePrefixes"] = map[string]any{"type": "array"}
	}
	cc := &unstructured.Unstructured{}
	cc.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: "ClusterClass"})
	cc.SetNamespace(SystemNamespace)
	cc.SetName(name)
	_ = unstructured.SetNestedSlice(cc.Object, []any{map[string]any{"name": "kurnik", "schema": map[string]any{
		"openAPIV3Schema": map[string]any{"properties": map[string]any{
			"network": map[string]any{"properties": network}}}}}}, "spec", "variables")
	return cc
}
