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
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const overQuotaMsg = "over the quota of tenant team-b (vcpus: 0 granted + 12 asked > 8); lower replicas"

// refusedTestCluster is a Cluster as Cluster API leaves a paused one: only
// the Paused condition.
func refusedTestCluster(paused bool) *unstructured.Unstructured {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-b"))
	c.SetName("shop")
	c.SetGeneration(1)
	ann := map[string]string{}
	if paused {
		ann[AnnotationPausedByPlatform] = valueTrue
	}
	c.SetAnnotations(ann)
	_ = unstructured.SetNestedField(c.Object, paused, "spec", "paused")
	_ = setClusterConditions(c, []metav1.Condition{{
		Type: "Paused", Status: metav1.ConditionTrue, Reason: "Paused",
		LastTransitionTime: metav1.NewTime(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)),
	}})
	return c
}

func refusedTestClient(t *testing.T, c *unstructured.Unstructured) client.Client {
	t.Helper()
	status := &unstructured.Unstructured{}
	status.SetGroupVersionKind(gvkCluster)
	return fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(c).WithStatusSubresource(status).Build()
}

func getTestCluster(t *testing.T, cl client.Client) *unstructured.Unstructured {
	t.Helper()
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gvkCluster)
	if err := cl.Get(context.Background(), client.ObjectKey{Namespace: TenantNamespace("team-b"), Name: "shop"}, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRefuseShowsReasonInAvailable(t *testing.T) {
	ctx := context.Background()
	cl := refusedTestClient(t, refusedTestCluster(true))
	rec := record.NewFakeRecorder(10)
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: rec}

	if _, err := r.refuse(ctx, getTestCluster(t, cl), "OverQuota", overQuotaMsg, time.Minute); err != nil {
		t.Fatal(err)
	}
	got := getTestCluster(t, cl)
	if v := got.GetAnnotations()[AnnotationRefused]; v != "OverQuota: "+overQuotaMsg {
		t.Errorf("annotation = %q", v)
	}
	conds := clusterConditions(got)
	av := meta.FindStatusCondition(conds, conditionAvailable)
	if av == nil || av.Status != metav1.ConditionFalse || av.Reason != "OverQuota" || av.Message != overQuotaMsg ||
		av.ObservedGeneration != 1 {
		t.Fatalf("Available = %+v", av)
	}
	if p := meta.FindStatusCondition(conds, "Paused"); p == nil || p.Status != metav1.ConditionTrue {
		t.Errorf("Cluster API's Paused condition lost: %+v", conds)
	}
	if len(rec.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(rec.Events))
	}
	<-rec.Events

	// The same refusal again writes nothing and records no new event.
	rv := got.GetResourceVersion()
	if _, err := r.refuse(ctx, got, "OverQuota", overQuotaMsg, time.Minute); err != nil {
		t.Fatal(err)
	}
	if again := getTestCluster(t, cl); again.GetResourceVersion() != rv {
		t.Errorf("an unchanged refusal wrote the Cluster again")
	}
	if len(rec.Events) != 0 {
		t.Errorf("an unchanged refusal recorded an event")
	}

	// A different refusal replaces the reason and message.
	if _, err := r.refuse(ctx, getTestCluster(t, cl), "NoControllerVMID", "the tenant has no free controller VMID", time.Minute); err != nil {
		t.Fatal(err)
	}
	av = meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable)
	if av == nil || av.Reason != "NoControllerVMID" || av.Message != "the tenant has no free controller VMID" {
		t.Fatalf("Available after a new refusal = %+v", av)
	}
}

// A refusal noted before kurnik wrote conditions gets its condition on the
// next reconcile, without a second event.
func TestRefuseShowsEarlierRefusal(t *testing.T) {
	ctx := context.Background()
	c := refusedTestCluster(true)
	ann := c.GetAnnotations()
	ann[AnnotationRefused] = "OverQuota: " + overQuotaMsg
	c.SetAnnotations(ann)
	cl := refusedTestClient(t, c)
	rec := record.NewFakeRecorder(10)
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: rec}

	if _, err := r.refuse(ctx, getTestCluster(t, cl), "OverQuota", overQuotaMsg, time.Minute); err != nil {
		t.Fatal(err)
	}
	av := meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable)
	if av == nil || av.Reason != "OverQuota" {
		t.Fatalf("Available = %+v", av)
	}
	if len(rec.Events) != 0 {
		t.Errorf("events = %d, want none", len(rec.Events))
	}
}

// A running Cluster's Available condition belongs to Cluster API.
func TestRefuseLeavesRunningClusterConditions(t *testing.T) {
	ctx := context.Background()
	cl := refusedTestClient(t, refusedTestCluster(false))
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}

	if _, err := r.refuse(ctx, getTestCluster(t, cl), "OverQuota", overQuotaMsg, time.Minute); err != nil {
		t.Fatal(err)
	}
	if av := meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable); av != nil {
		t.Fatalf("Available written on a running Cluster: %+v", av)
	}
}

func TestClearRefusal(t *testing.T) {
	ctx := context.Background()
	cl := refusedTestClient(t, refusedTestCluster(true))
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}
	if _, err := r.refuse(ctx, getTestCluster(t, cl), "OverQuota", overQuotaMsg, time.Minute); err != nil {
		t.Fatal(err)
	}

	c := getTestCluster(t, cl)
	// An unsaved change, as grant makes after clearRefusal, survives.
	if err := r.clearRefusal(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.SetLabels(map[string]string{LabelTenant: "team-b"})
	if err := cl.Update(ctx, c); err != nil {
		t.Fatalf("update after clearRefusal: %v", err)
	}
	got := getTestCluster(t, cl)
	conds := clusterConditions(got)
	if av := meta.FindStatusCondition(conds, conditionAvailable); av != nil {
		t.Fatalf("Available kept after the grant: %+v", av)
	}
	if meta.FindStatusCondition(conds, "Paused") == nil {
		t.Errorf("Paused condition lost: %+v", conds)
	}
	if got.GetLabels()[LabelTenant] != "team-b" {
		t.Errorf("labels = %v", got.GetLabels())
	}
}

// An Available condition that is not kurnik's refusal stays.
func TestClearRefusalKeepsOtherAvailable(t *testing.T) {
	ctx := context.Background()
	c := refusedTestCluster(true)
	ann := c.GetAnnotations()
	ann[AnnotationRefused] = "OverQuota: " + overQuotaMsg
	c.SetAnnotations(ann)
	conds := clusterConditions(c)
	meta.SetStatusCondition(&conds, metav1.Condition{Type: conditionAvailable, Status: metav1.ConditionTrue, Reason: "Available"})
	_ = setClusterConditions(c, conds)
	cl := refusedTestClient(t, c)
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}

	if err := r.clearRefusal(ctx, getTestCluster(t, cl)); err != nil {
		t.Fatal(err)
	}
	if av := meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable); av == nil {
		t.Fatal("Cluster API's Available condition removed")
	}
}

// A refusal whose condition write lost a conflict leaves an older reason in
// Available; the grant removes that too.
func TestClearRefusalRemovesOlderReason(t *testing.T) {
	ctx := context.Background()
	c := refusedTestCluster(true)
	ann := c.GetAnnotations()
	ann[AnnotationRefused] = "OverQuota: " + overQuotaMsg
	c.SetAnnotations(ann)
	conds := clusterConditions(c)
	meta.SetStatusCondition(&conds, metav1.Condition{Type: conditionAvailable, Status: metav1.ConditionFalse,
		Reason: "TenantNotReady", Message: "tenant team-b is not ready yet"})
	_ = setClusterConditions(c, conds)
	cl := refusedTestClient(t, c)
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: record.NewFakeRecorder(10)}

	if err := r.clearRefusal(ctx, getTestCluster(t, cl)); err != nil {
		t.Fatal(err)
	}
	if av := meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable); av != nil {
		t.Fatalf("older refusal kept: %+v", av)
	}
}

// When the annotation write loses a conflict, refuse records no event and
// tries again soon.
func TestRefuseConflictRecordsNothing(t *testing.T) {
	ctx := context.Background()
	status := &unstructured.Unstructured{}
	status.SetGroupVersionKind(gvkCluster)
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(refusedTestCluster(true)).WithStatusSubresource(status).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				return apierrors.NewConflict(schema.GroupResource{Group: groupCAPI, Resource: "clusters"}, obj.GetName(), nil)
			},
		}).Build()
	rec := record.NewFakeRecorder(10)
	r := &ClusterReconciler{Client: cl, APIReader: cl, Recorder: rec}

	res, err := r.refuse(ctx, getTestCluster(t, cl), "OverQuota", overQuotaMsg, time.Minute)
	if err != nil || res.RequeueAfter != time.Second {
		t.Fatalf("refuse = %+v, %v; want a requeue after 1s", res, err)
	}
	if len(rec.Events) != 0 {
		t.Errorf("an event was recorded for a refusal that was not saved")
	}
	if av := meta.FindStatusCondition(clusterConditions(getTestCluster(t, cl)), conditionAvailable); av != nil {
		t.Errorf("Available written for a refusal that was not saved: %+v", av)
	}
}

// A cluster its owner paused is not deleted while it is paused, and its owner
// may not unpause it before it is granted.
func TestDeletedClusterIsUnpaused(t *testing.T) {
	for name, c := range map[string]struct{ platform, granted, paused bool }{
		"paused by the platform":           {true, false, false},
		"paused by its owner":              {false, false, false},
		"granted, and paused by its owner": {false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			u := refusedTestCluster(true)
			ann := map[string]string{}
			if c.platform {
				ann[AnnotationPausedByPlatform] = valueTrue
			}
			if c.granted {
				ann[AnnotationGranted] = valueTrue
			}
			u.SetAnnotations(ann)
			cl := refusedTestClient(t, u)
			r := &ClusterReconciler{Client: cl}
			if err := r.releaseRefused(context.Background(), getTestCluster(t, cl)); err != nil {
				t.Fatal(err)
			}
			if paused, _, _ := unstructured.NestedBool(getTestCluster(t, cl).Object, "spec", "paused"); paused != c.paused {
				t.Fatalf("paused = %v, want %v", paused, c.paused)
			}
		})
	}
}
