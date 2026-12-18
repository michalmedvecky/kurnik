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
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

type fakeMimir struct {
	deleted []string
	err     error
}

func (m *fakeMimir) DeleteTenant(_ context.Context, tenant string) error {
	if m.err != nil {
		return m.err
	}
	m.deleted = append(m.deleted, tenant)
	return nil
}

func newDataFixture(t *testing.T, installed bool) (*MonitoringDataReconciler, *fakeMimir, client.Client) {
	t.Helper()
	objs := []client.Object{metricsTenant("team-a", "0f8fad5b-d9cb-469f-a165-70867728950e", nil, nil, nil)}
	if installed {
		objs = append(objs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}})
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	m := &fakeMimir{}
	return &MonitoringDataReconciler{Client: cl, Recorder: record.NewFakeRecorder(10), Mimir: m}, m, cl
}

var teamA = ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}}

func tenantFinalizers(t *testing.T, cl client.Client) ([]string, bool) {
	t.Helper()
	var tn kurnikv1.Tenant
	err := cl.Get(context.Background(), teamA.NamespacedName, &tn)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return tn.Finalizers, true
}

func TestMonitoringDataDeletesTenant(t *testing.T) {
	ctx := context.Background()
	r, m, cl := newDataFixture(t, true)
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if f, _ := tenantFinalizers(t, cl); !slices.Contains(f, FinalizerMonitoring) {
		t.Fatalf("finalizers %v lack %s", f, FinalizerMonitoring)
	}
	var tn kurnikv1.Tenant
	_ = cl.Get(ctx, teamA.NamespacedName, &tn)
	if err := cl.Delete(ctx, &tn); err != nil {
		t.Fatal(err)
	}

	// Mimir fails: the tenant stays, and the reason is told.
	m.err = errors.New("connection refused")
	res, err := r.Reconcile(ctx, teamA)
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("on a Mimir error: %v %+v, want a retry", err, res)
	}
	if _, exists := tenantFinalizers(t, cl); !exists {
		t.Fatal("the tenant went although Mimir did not delete its data")
	}
	if ev := <-r.Recorder.(*record.FakeRecorder).Events; ev == "" {
		t.Error("no event")
	}

	m.err = nil
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if want := []string{"team-a_0f8fad5b-d9cb-469f-a165-70867728950e"}; !slices.Equal(m.deleted, want) {
		t.Errorf("deleted %v, want %v", m.deleted, want)
	}
	if f, exists := tenantFinalizers(t, cl); exists {
		t.Errorf("tenant still there with finalizers %v", f)
	}
}

func TestMonitoringDataWithoutMonitoring(t *testing.T) {
	ctx := context.Background()
	r, m, cl := newDataFixture(t, false)
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if f, _ := tenantFinalizers(t, cl); slices.Contains(f, FinalizerMonitoring) {
		t.Errorf("finalizer added without monitoring: %v", f)
	}

	// Monitoring was removed after the finalizer was added: the tenant
	// is not held.
	var tn kurnikv1.Tenant
	_ = cl.Get(ctx, teamA.NamespacedName, &tn)
	tn.Finalizers = append(tn.Finalizers, FinalizerMonitoring)
	if err := cl.Update(ctx, &tn); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &tn); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if len(m.deleted) != 0 {
		t.Errorf("Mimir asked to delete %v although monitoring is not installed", m.deleted)
	}
	if f, exists := tenantFinalizers(t, cl); exists {
		t.Errorf("tenant still there with finalizers %v", f)
	}
}
