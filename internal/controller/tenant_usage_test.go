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

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func usageCluster(name string, ann map[string]string) unstructured.Unstructured {
	c := unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName(name)
	c.SetAnnotations(ann)
	return c
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := kurnikv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTenantClusters(t *testing.T) {
	items := []unstructured.Unstructured{
		usageCluster("web", map[string]string{
			AnnotationGranted:        valueTrue,
			AnnotationReserved:       `{"vcpus":14,"memoryGiB":28,"diskGiB":220,"clusters":1}`,
			AnnotationControllerVMID: "7390",
		}),
		usageCluster("big", map[string]string{
			AnnotationRefused: "OverQuota: over the quota of tenant team-a (vcpus: 14 granted + 40 asked > 24); lower replicas",
		}),
		// A granted cluster can carry a refusal (contract C2).
		usageCluster("api", map[string]string{
			AnnotationGranted:  valueTrue,
			AnnotationReserved: `{"vcpus":6,"memoryGiB":12,"diskGiB":100,"clusters":1}`,
			AnnotationRefused:  "OverQuota: growth refused",
		}),
	}
	got, reserved := tenantClusters(items, nil)
	if want := (kurnikv1.Quota{VCPUs: 20, MemoryGiB: 40, DiskGiB: 320, Clusters: 2}); reserved != want {
		t.Fatalf("reserved = %+v, want %+v", reserved, want)
	}
	if len(got) != 3 || got[0].Name != "api" || got[1].Name != "big" || got[2].Name != "web" {
		t.Fatalf("clusters not sorted by name: %+v", got)
	}
	if got[0].Reason != "OverQuota" || got[0].Message != "growth refused" || !got[0].Granted {
		t.Errorf("api = %+v", got[0])
	}
	if got[1].Granted || got[1].Reserved != nil || got[1].Reason != "OverQuota" ||
		!strings.HasPrefix(got[1].Message, "over the quota of tenant team-a") {
		t.Errorf("big = %+v", got[1])
	}
	if !got[2].Granted || got[2].Reserved == nil || got[2].Reserved.VCPUs != 14 ||
		got[2].ControllerVMID != 7390 || got[2].Reason != "" {
		t.Errorf("web = %+v", got[2])
	}
}

func TestWithinQuota(t *testing.T) {
	quota := kurnikv1.Quota{VCPUs: 24, MemoryGiB: 48, DiskGiB: 400, Clusters: 2}
	if ok, msg := withinQuota("team-a", kurnikv1.Quota{VCPUs: 24, MemoryGiB: 48, DiskGiB: 400, Clusters: 2}, quota); !ok || msg != "" {
		t.Fatalf("at the quota: %v %q, want within", ok, msg)
	}
	ok, msg := withinQuota("team-a", kurnikv1.Quota{VCPUs: 30, MemoryGiB: 48, DiskGiB: 401, Clusters: 2}, quota)
	if ok {
		t.Fatal("over the quota reported as within")
	}
	for _, want := range []string{`Tenant "team-a"`, "30 vCPUs of 24", "401 GiB of disk of 400", "raise the quota"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "memory") {
		t.Errorf("message %q names memory, which is within the quota", msg)
	}
}

func TestWriteUsage(t *testing.T) {
	s := testScheme(t)
	tenant := &kurnikv1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a", Generation: 3},
		Spec:       kurnikv1.TenantSpec{Quota: kurnikv1.TenantQuota{Quota: kurnikv1.Quota{VCPUs: 10, MemoryGiB: 100, DiskGiB: 1000, Clusters: 5}}},
		Status: kurnikv1.TenantStatus{Conditions: []metav1.Condition{
			{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()},
		}},
	}
	web := usageCluster("web", map[string]string{
		AnnotationGranted:  valueTrue,
		AnnotationReserved: `{"vcpus":14,"memoryGiB":28,"diskGiB":220,"clusters":1}`,
	})
	other := usageCluster("elsewhere", map[string]string{AnnotationGranted: valueTrue, AnnotationReserved: `{"vcpus":99}`})
	other.SetNamespace(TenantNamespace("team-b"))
	cl := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&kurnikv1.Tenant{}).
		WithObjects(tenant, &web, &other).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl}

	if err := r.writeUsage(context.Background(), "team-a", TenantNamespace("team-a")); err != nil {
		t.Fatal(err)
	}
	var got kurnikv1.Tenant
	if err := cl.Get(context.Background(), client.ObjectKey{Name: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Usage == nil || got.Status.Usage.Reserved.VCPUs != 14 || got.Status.Usage.Reserved.Clusters != 1 {
		t.Fatalf("usage = %+v, want 14 vCPUs and 1 cluster of team-a only", got.Status.Usage)
	}
	if len(got.Status.Clusters) != 1 || got.Status.Clusters[0].Name != "web" {
		t.Fatalf("clusters = %+v", got.Status.Clusters)
	}
	if !meta.IsStatusConditionTrue(got.Status.Conditions, "Ready") {
		t.Error("the tenant controller's Ready condition was lost")
	}
	wq := meta.FindStatusCondition(got.Status.Conditions, ConditionWithinQuota)
	if wq == nil || wq.Status != metav1.ConditionFalse || wq.Reason != "OverQuota" || wq.ObservedGeneration != 3 {
		t.Fatalf("WithinQuota = %+v, want False/OverQuota at generation 3", wq)
	}

	// The last cluster goes: nothing reserved, within the quota again.
	if err := cl.Delete(context.Background(), &web); err != nil {
		t.Fatal(err)
	}
	if err := r.writeUsage(context.Background(), "team-a", TenantNamespace("team-a")); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(context.Background(), client.ObjectKey{Name: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Usage.Reserved != (kurnikv1.Quota{}) || len(got.Status.Clusters) != 0 ||
		!meta.IsStatusConditionTrue(got.Status.Conditions, ConditionWithinQuota) {
		t.Fatalf("after the last cluster: usage %+v, clusters %+v, conditions %+v",
			got.Status.Usage, got.Status.Clusters, got.Status.Conditions)
	}

	// A tenant that is gone is not an error.
	if err := r.writeUsage(context.Background(), "gone", TenantNamespace("gone")); err != nil {
		t.Fatalf("missing tenant: %v", err)
	}
}

func TestOwnerReadAccess(t *testing.T) {
	s := testScheme(t)
	tenant := &kurnikv1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "u1"},
		Spec:       kurnikv1.TenantSpec{Owners: []string{"group:team-a-admins", "user:dana", "robot:x", "group:"}},
	}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(tenant).Build()
	r := &TenantReconciler{Client: cl}
	ctx := context.Background()
	if err := r.ensureOwnerRBAC(ctx, tenant, TenantNamespace("team-a"), Installation{}); err != nil {
		t.Fatal(err)
	}

	var cr rbacv1.ClusterRole
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:tenant-reader:team-a"}, &cr); err != nil {
		t.Fatal(err)
	}
	if len(cr.Rules) != 1 || len(cr.Rules[0].ResourceNames) != 1 || cr.Rules[0].ResourceNames[0] != "team-a" ||
		cr.Rules[0].Resources[0] != "tenants" || strings.Join(cr.Rules[0].Verbs, ",") != "get,list,watch" {
		t.Fatalf("tenant reader rules = %+v, want read on tenant team-a only", cr.Rules)
	}
	var crb rbacv1.ClusterRoleBinding
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:tenant-reader:team-a"}, &crb); err != nil {
		t.Fatal(err)
	}
	if len(crb.Subjects) != 2 || crb.Subjects[0].Kind != "Group" || crb.Subjects[1].Kind != "User" {
		t.Fatalf("subjects = %+v, want the group and the user only", crb.Subjects)
	}
	var gb rbacv1.ClusterRoleBinding
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:volume-guard:team-a"}, &gb); err != nil {
		t.Fatal(err)
	}
	if len(gb.Subjects) != 1 || gb.Subjects[0] != (rbacv1.Subject{Kind: "ServiceAccount", Namespace: "tenant-team-a",
		Name: VolumeGuardServiceAccount}) || gb.RoleRef.Name != "kurnik:tenant-reader:team-a" {
		t.Fatalf("volume guard binding = %+v", gb)
	}
	if len(crb.OwnerReferences) != 1 || crb.OwnerReferences[0].UID != "u1" {
		t.Errorf("binding owner = %+v, want the Tenant", crb.OwnerReferences)
	}
	var classes rbacv1.Role
	if err := cl.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: classReaderName}, &classes); err != nil {
		t.Fatal(err)
	}
	if len(classes.Rules) != 1 || classes.Rules[0].Resources[0] != "clusterclasses" ||
		strings.Join(classes.Rules[0].Verbs, ",") != "get,list,watch" {
		t.Fatalf("class reader rules = %+v", classes.Rules)
	}
	var rb rbacv1.RoleBinding
	if err := cl.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: "kurnik:tenant-reader:team-a"}, &rb); err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Name != classReaderName || len(rb.Subjects) != 2 {
		t.Fatalf("class binding = %+v", rb)
	}

	// Removing every owner removes their access.
	tenant.Spec.Owners = nil
	if err := r.ensureOwnerRBAC(ctx, tenant, TenantNamespace("team-a"), Installation{}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Name: "kurnik:tenant-reader:team-a"}, &crb); err != nil {
		t.Fatal(err)
	}
	if len(crb.Subjects) != 0 {
		t.Fatalf("subjects after removing the owners = %+v", crb.Subjects)
	}
}

func TestLowerReservationAfterShrink(t *testing.T) {
	s := testScheme(t)
	c := quotaCluster(2, "") // worst case 2*2 + 4*3 = 16 vCPUs
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	c.SetGeneration(4)
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue,
		AnnotationReserved: `{"vcpus":24,"memoryGiB":48,"diskGiB":380,"clusters":1}`})
	status := func(observed, workers int64) {
		_ = unstructured.SetNestedField(c.Object, map[string]any{
			"observedGeneration": observed,
			"conditions": []any{map[string]any{"type": "TopologyReconciled", "status": "True",
				"observedGeneration": observed}},
			"controlPlane": map[string]any{"desiredReplicas": int64(1), "replicas": int64(1), "upToDateReplicas": int64(1)},
			"workers":      map[string]any{"desiredReplicas": int64(2), "replicas": workers, "upToDateReplicas": int64(2)},
		}, "status")
	}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(c).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}
	ctx := context.Background()
	reserved := func() string {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(gvkCluster)
		if err := cl.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
			t.Fatal(err)
		}
		return got.GetAnnotations()[AnnotationReserved]
	}

	// Still shrinking: an old machine is left.
	status(4, 3)
	if _, err := r.lowerReservation(ctx, c.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if got := reserved(); !strings.Contains(got, `"vcpus":24`) {
		t.Fatalf("lowered before the shrink was done: %s", got)
	}
	// Status of an older generation does not count either.
	status(3, 2)
	if _, err := r.lowerReservation(ctx, c.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if got := reserved(); !strings.Contains(got, `"vcpus":24`) {
		t.Fatalf("lowered on an old status: %s", got)
	}
	// Every machine counted by the status is up to date and at its number,
	// but the shrink has not reached the worker pools yet.
	notYet := map[string]func(*unstructured.Unstructured){
		"the topology controller has not seen it": func(u *unstructured.Unstructured) {
			setTopologyReconciled(u, "True", 3)
		},
		"the topology controller holds it back": func(u *unstructured.Unstructured) {
			setTopologyReconciled(u, "False", 4)
		},
		"the condition is missing": func(u *unstructured.Unstructured) {
			unstructured.RemoveNestedField(u.Object, "status", "conditions")
		},
		"the cluster is paused": func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(u.Object, true, "spec", "paused")
		},
	}
	status(4, 2)
	for name, change := range notYet {
		u := c.DeepCopy()
		change(u)
		if _, err := r.lowerReservation(ctx, u); err != nil {
			t.Fatal(err)
		}
		if got := reserved(); !strings.Contains(got, `"vcpus":24`) {
			t.Fatalf("lowered although %s: %s", name, got)
		}
	}
	// Machines the smaller cluster does not reserve are left: looked at again
	// later. Each alone is less than the cluster's whole reservation.
	twoSockets := machineOf(c, "pool-1", "old", 4, 8192, 60)
	_ = unstructured.SetNestedField(twoSockets.Object, int64(2), "spec", "numSockets")
	disguised := machineOf(c, "", "old", 2, 4096, 40)
	disguised.SetLabels(map[string]string{LabelClusterName: "web", labelControlPlane: "", labelDeploymentName: "pool-1"})
	unlabelled := machineOf(c, "", "old", 2, 4096, 40)
	unlabelled.SetLabels(map[string]string{LabelClusterName: "web"})
	for name, ms := range map[string][]*unstructured.Unstructured{
		"labelled as both":       {disguised},
		"labelled as neither":    {unlabelled},
		"more cores":             {machineOf(c, "pool-1", "old", 5, 8192, 60)},
		"more sockets":           {twoSockets},
		"more memory":            {machineOf(c, "pool-1", "old", 4, 8193, 60)},
		"a larger disk":          {machineOf(c, "pool-1", "old", 4, 8192, 61)},
		"a larger control plane": {machineOf(c, "", "old", 4, 4096, 40)},
		"a removed pool":         {machineOf(c, "gone", "old", 1, 1024, 20)},
		"too many": {machineOf(c, "pool-1", "a", 1, 1024, 20), machineOf(c, "pool-1", "b", 1, 1024, 20),
			machineOf(c, "pool-1", "c", 1, 1024, 20), machineOf(c, "pool-1", "d", 1, 1024, 20)},
	} {
		for _, m := range ms {
			if err := cl.Create(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
		res, err := r.lowerReservation(ctx, c.DeepCopy())
		if err != nil || res.RequeueAfter == 0 {
			t.Fatalf("%s: result %+v, error %v; want another look later", name, res, err)
		}
		if got := reserved(); !strings.Contains(got, `"vcpus":24`) {
			t.Fatalf("%s: lowered while such a machine is left: %s", name, got)
		}
		for _, m := range ms {
			if err := cl.Delete(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Machines of the new size do not hold it back, nor do another cluster's.
	other := c.DeepCopy()
	other.SetName("api")
	for _, m := range []*unstructured.Unstructured{machineOf(c, "", "cp-1", 2, 4096, 40),
		machineOf(c, "pool-1", "a", 4, 8192, 60), machineOf(c, "pool-1", "b", 4, 8192, 60),
		machineOf(other, "", "cp-1", 64, 4096, 40)} {
		if err := cl.Create(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	// Settled, but the cluster changed on the server since it was read (it
	// grew back): the stale copy must not lower the reservation.
	status(4, 2)
	stale := &unstructured.Unstructured{}
	stale.SetGroupVersionKind(gvkCluster)
	if err := cl.Get(ctx, client.ObjectKeyFromObject(c), stale); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(stale.Object, c.Object["status"], "status")
	newer := stale.DeepCopy()
	newer.SetLabels(map[string]string{"changed": "yes"})
	if err := cl.Update(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if _, err := r.lowerReservation(ctx, stale); err == nil {
		t.Fatal("a stale copy patched the reservation")
	}
	if got := reserved(); !strings.Contains(got, `"vcpus":24`) {
		t.Fatalf("lowered from a stale copy: %s", got)
	}

	fresh := &unstructured.Unstructured{}
	fresh.SetGroupVersionKind(gvkCluster)
	if err := cl.Get(ctx, client.ObjectKeyFromObject(c), fresh); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(fresh.Object, c.Object["status"], "status")
	fresh.SetGeneration(4)
	if _, err := r.lowerReservation(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if got := reserved(); !strings.Contains(got, `"vcpus":16`) {
		t.Fatalf("not lowered after the shrink: %s", got)
	}
}

// setTopologyReconciled sets the only condition of a Cluster.
func setTopologyReconciled(c *unstructured.Unstructured, status string, generation int64) {
	_ = unstructured.SetNestedSlice(c.Object, []any{map[string]any{"type": "TopologyReconciled",
		"status": status, "observedGeneration": generation}}, "status", "conditions")
}

// machineOf is a ProxmoxMachine of a cluster's pool (the control plane when
// pool is empty), with its size.
func machineOf(c *unstructured.Unstructured, pool, name string, cores, memoryMiB, diskGiB int64) *unstructured.Unstructured {
	m := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"numCores": cores, "memoryMiB": memoryMiB,
		"disks": map[string]any{"bootVolume": map[string]any{"disk": "scsi0", "sizeGb": diskGiB}},
	}}}
	m.SetGroupVersionKind(gvkProxmoxMachine)
	m.SetNamespace(c.GetNamespace())
	m.SetName(c.GetName() + "-" + pool + "-" + name)
	labels := map[string]string{LabelClusterName: c.GetName()}
	if pool == "" {
		labels[labelControlPlane] = ""
	} else {
		labels[labelDeploymentName] = pool
	}
	m.SetLabels(labels)
	return m
}

// A pool without replicas keeps machines above its lowered maximum: its
// reservation stays until they are gone.
func TestLowerReservationKeepsLiveReplicas(t *testing.T) {
	c := quotaCluster(1, "1")
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	c.SetGeneration(4)
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue,
		AnnotationReserved: `{"vcpus":48,"memoryGiB":96,"diskGiB":740,"clusters":1}`})
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	delete(mds[0].(map[string]any), "replicas")
	_ = unstructured.SetNestedSlice(c.Object, mds, "spec", "topology", "workers", "machineDeployments")
	part := func(n int64) map[string]any {
		return map[string]any{"desiredReplicas": n, "replicas": n, "upToDateReplicas": n}
	}
	_ = unstructured.SetNestedField(c.Object, map[string]any{"observedGeneration": int64(4),
		"controlPlane": part(1), "workers": part(10)}, "status")
	setTopologyReconciled(c, "True", 4)

	md := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"replicas": int64(10)}}}
	md.SetGroupVersionKind(gvkMachineDeploymentList.GroupVersion().WithKind("MachineDeployment"))
	md.SetNamespace(c.GetNamespace())
	md.SetName("web-pool-1")
	md.SetLabels(map[string]string{LabelClusterName: "web", labelDeploymentName: "pool-1"})
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c, md).Build()
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}
	ctx := context.Background()
	lowered := func() string {
		t.Helper()
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(gvkCluster)
		if err := cl.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
			t.Fatal(err)
		}
		got.Object["status"] = c.Object["status"]
		got.SetGeneration(4)
		if _, err := r.lowerReservation(ctx, got); err != nil {
			t.Fatal(err)
		}
		return got.GetAnnotations()[AnnotationReserved]
	}
	if got := lowered(); !strings.Contains(got, `"vcpus":48`) {
		t.Fatalf("lowered below the 10 replicas the pool has: %s", got)
	}
	_ = unstructured.SetNestedField(md.Object, int64(1), "spec", "replicas")
	if err := cl.Update(ctx, md); err != nil {
		t.Fatal(err)
	}
	if got := lowered(); !strings.Contains(got, `"vcpus":12`) {
		t.Fatalf("not lowered after the pool shrank: %s", got)
	}
}

func TestLiveReplicas(t *testing.T) {
	c := quotaCluster(1, "")
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	delete(mds[0].(map[string]any), "replicas")
	_ = unstructured.SetNestedSlice(c.Object, mds, "spec", "topology", "workers", "machineDeployments")
	md := func(name, cluster string, replicas int64) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"replicas": replicas}}}
		u.SetGroupVersionKind(gvkMachineDeploymentList.GroupVersion().WithKind("MachineDeployment"))
		u.SetNamespace(c.GetNamespace())
		u.SetName(name)
		u.SetLabels(map[string]string{LabelClusterName: cluster, labelDeploymentName: "pool-1"})
		return u
	}
	deleting := md("deleting", "web", 50)
	deleting.SetFinalizers([]string{"kurnik.run/test"})
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		md("a", "web", 2), md("b", "web", 3), md("other", "api", 100), deleting).Build()
	live, err := LiveReplicas(context.Background(), cl, c)
	if err != nil || live["pool-1"] != 5 {
		t.Fatalf("live = %v, error %v; want 5 in pool-1", live, err)
	}
	// Nothing to look up when every pool sets its replicas.
	if live, err := LiveReplicas(context.Background(), nil, quotaCluster(1, "")); live != nil || err != nil {
		t.Fatalf("live = %v, error %v; want none", live, err)
	}
}
