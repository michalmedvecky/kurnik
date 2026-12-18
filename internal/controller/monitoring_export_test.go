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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

type fakePusher map[string][]monitoring.Gauge

func (f fakePusher) PushGauges(_ context.Context, tenant string, _ time.Time, g []monitoring.Gauge) error {
	f[tenant] = g
	return nil
}

func TestMonitoringExporter(t *testing.T) {
	series := int64(1000)
	on := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "u-a"},
		Spec: kurnikv1.TenantSpec{Quota: kurnikv1.TenantQuota{
			Quota:   kurnikv1.Quota{VCPUs: 20, MemoryGiB: 64, DiskGiB: 500, Clusters: 3},
			Metrics: kurnikv1.MetricsQuota{ActiveSeries: &series}}},
		Status: kurnikv1.TenantStatus{
			Usage:    &kurnikv1.TenantUsage{Reserved: kurnikv1.Quota{VCPUs: 19, MemoryGiB: 40, DiskGiB: 300, Clusters: 2}},
			Clusters: []kurnikv1.TenantClusterStatus{{Name: "web", Granted: true}, {Name: "big", Reason: "OverQuota"}},
		}}
	off := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-b", UID: "u-b"}}
	md := func(name, cluster, pool string, replicas int64, maxSize string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("cluster.x-k8s.io/v1beta2")
		u.SetKind("MachineDeployment")
		u.SetNamespace(TenantNamespace("team-a"))
		if cluster == "other" {
			u.SetNamespace(TenantNamespace("team-b"))
		}
		u.SetName(name)
		u.SetLabels(map[string]string{LabelClusterName: cluster, labelDeploymentName: pool})
		if maxSize != "" {
			u.SetAnnotations(map[string]string{annotationMaxSize: maxSize})
		}
		_ = unstructured.SetNestedField(u.Object, replicas, "spec", "replicas")
		return u
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}}
	dep := func(comp string, available int32) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: TenantNamespace("team-a"),
			Name: "web-proxmox-" + comp, Labels: map[string]string{LabelClusterName: "web", LabelTenant: "team-a"}},
			Status: appsv1.DeploymentStatus{AvailableReplicas: available}}
	}
	now := time.Now()
	machine := func(name, phase string, age time.Duration, deleting time.Duration) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("cluster.x-k8s.io/v1beta2")
		u.SetKind("Machine")
		u.SetNamespace(TenantNamespace("team-a"))
		u.SetName(name)
		u.SetLabels(map[string]string{LabelClusterName: "web"})
		if phase != "" {
			_ = unstructured.SetNestedField(u.Object, phase, "status", "phase")
		}
		u.SetCreationTimestamp(metav1.NewTime(now.Add(-age)))
		if deleting > 0 {
			u.SetFinalizers([]string{"machine.cluster.x-k8s.io"})
			u.SetDeletionTimestamp(&metav1.Time{Time: now.Add(-deleting)})
		}
		return u
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(on, off, ns,
		md("web-md-0-x", "web", "md-0", 5, "5"), md("web-md-1-y", "web", "md-1", 2, ""),
		md("other-md-0-z", "other", "md-0", 9, "9"), dep("ccm", 1), dep("csi", 0),
		machine("m1", "Running", 2*time.Hour, 0), machine("m2", "Running", 2*time.Hour, 0),
		machine("m3", "Provisioning", time.Hour, 0), machine("m4", "", time.Minute, 0),
		machine("m5", "Deleting", 3*time.Hour, 2*time.Hour), machine("m6", "Deleting", 3*time.Hour, time.Minute)).Build()
	push := fakePusher{}
	(&MonitoringExporter{Client: cl, Mimir: push}).exportAll(context.Background(), now)

	if _, ok := push["team-b_u-b"]; ok || len(push) != 1 {
		t.Fatalf("pushed for %v, want team-a only (team-b has monitoring off)", keys(push))
	}
	got := make([]string, 0, len(push["team-a_u-a"]))
	for _, g := range push["team-a_u-a"] {
		got = append(got, fmt.Sprintf("%s %v=%v", g.Name, g.Labels, g.Value))
	}
	for _, want := range []string{
		"kurnik_tenant_quota map[resource:vcpus]=20",
		"kurnik_tenant_reserved map[resource:vcpus]=19",
		"kurnik_tenant_reserved map[resource:clusters]=2",
		"kurnik_cluster_refused map[cluster:big reason:OverQuota]=1",
		"kurnik_pool_replicas map[cluster:web pool:md-0]=5",
		"kurnik_pool_max_replicas map[cluster:web pool:md-0]=5",
		"kurnik_pool_replicas map[cluster:web pool:md-1]=2",
		"kurnik_cluster_controller_available map[cluster:web component:ccm]=1",
		"kurnik_cluster_controller_available map[cluster:web component:csi]=0",
		"kurnik_cluster_machines map[cluster:web phase:Running]=2",
		"kurnik_cluster_machines map[cluster:web phase:Provisioning]=1",
		"kurnik_cluster_machines map[cluster:web phase:Pending]=1",
		"kurnik_cluster_machines map[cluster:web phase:Deleting]=2",
		"kurnik_cluster_machines_stuck map[cluster:web state:starting]=1",
		"kurnik_cluster_machines_stuck map[cluster:web state:deleting]=1",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	// A granted cluster has no refusal, a pool without a maximum no
	// maximum, and another tenant's pools are not this tenant's.
	for _, g := range got {
		if strings.HasPrefix(g, "kurnik_cluster_refused map[cluster:web") || strings.Contains(g, "cluster:other") ||
			strings.HasPrefix(g, "kurnik_pool_max_replicas map[cluster:web pool:md-1]") {
			t.Errorf("unexpected %s", g)
		}
	}

	// Without managed monitoring installed nothing is written.
	if err := cl.Delete(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	none := fakePusher{}
	(&MonitoringExporter{Client: cl, Mimir: none}).exportAll(context.Background(), time.Now())
	if len(none) != 0 {
		t.Errorf("pushed without monitoring installed: %v", keys(none))
	}
}

func keys(m fakePusher) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out

}
