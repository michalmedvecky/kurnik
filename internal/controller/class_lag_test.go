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
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func classRelease(name, family, release string) *metav1.PartialObjectMetadata {
	cc := classMetadata()
	cc.SetNamespace(SystemNamespace)
	cc.SetName(name)
	if family != "" {
		cc.SetLabels(map[string]string{LabelClassFamily: family, LabelRelease: release})
	}
	return cc
}

func clusterOfClass(tenant, name, class string) *unstructured.Unstructured {
	c := usageCluster(name, nil)
	c.SetNamespace(TenantNamespace(tenant))
	_ = unstructured.SetNestedField(c.Object, class, "spec", "topology", "classRef", "name")
	return &c
}

func TestClustersBehindTheirClass(t *testing.T) {
	ctx := context.Background()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithStatusSubresource(&kurnikv1.Tenant{}).WithObjects(tenant,
		// v0.10.0 is newer than v0.9.0, though not by its letters.
		classRelease("standard-v0.9.0", "standard", "v0.9.0"),
		classRelease("standard-v0.10.0", "standard", "v0.10.0"),
		// An administrator's copy of a release makes nobody older.
		classRelease("a-copy", "standard", "v0.10.0"),
		classRelease("hosted-v0.2.0", "hosted", "v0.2.0"),
		classRelease("own", "", ""),
		clusterOfClass("team-a", "a-old", "standard-v0.9.0"),
		clusterOfClass("team-a", "b-new", "standard-v0.10.0"),
		clusterOfClass("team-a", "c-hosted", "hosted-v0.2.0"),
		clusterOfClass("team-a", "d-own", "own"),
		clusterOfClass("team-a", "e-gone", "standard-v0.1.0"),
		clusterOfClass("team-b", "old", "standard-v0.9.0"),
	).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl}

	if err := r.writeUsage(ctx, "team-a", TenantNamespace("team-a")); err != nil {
		t.Fatal(err)
	}
	var got kurnikv1.Tenant
	if err := cl.Get(ctx, client.ObjectKey{Name: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	want := [][3]string{
		{"a-old", "standard-v0.9.0", "standard-v0.10.0"},
		{"b-new", "standard-v0.10.0", ""},
		{"c-hosted", "hosted-v0.2.0", ""},
		{"d-own", "own", ""},
		{"e-gone", "standard-v0.1.0", ""},
	}
	if len(got.Status.Clusters) != len(want) {
		t.Fatalf("clusters = %+v", got.Status.Clusters)
	}
	for i, c := range got.Status.Clusters {
		if have := [3]string{c.Name, c.Class, c.NewerClass}; have != want[i] {
			t.Errorf("cluster %d = %v, want %v", i, have, want[i])
		}
	}

	if reqs := r.oneClusterPerTenant(ctx, nil); len(reqs) != 2 || reqs[0].Namespace == reqs[1].Namespace {
		t.Errorf("a changed class wakes %v, want one cluster of each tenant", reqs)
	}

	if err := testutil.CollectAndCompare(ClassCollector{Reader: cl}, strings.NewReader(`
# HELP kurnik_clusters Clusters per cluster class; outdated is true when a newer release of the class is installed.
# TYPE kurnik_clusters gauge
kurnik_clusters{class="hosted-v0.2.0",outdated="false"} 1
kurnik_clusters{class="own",outdated="false"} 1
kurnik_clusters{class="standard-v0.1.0",outdated="false"} 1
kurnik_clusters{class="standard-v0.10.0",outdated="false"} 1
kurnik_clusters{class="standard-v0.9.0",outdated="true"} 2
`)); err != nil {
		t.Error(err)
	}
}
