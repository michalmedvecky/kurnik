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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

type fakeMimir struct {
	deleted, rules, rulesDeleted []string
	err                          error
}

func (m *fakeMimir) DeletePlatformRules(_ context.Context, tenant string) error {
	if m.err != nil {
		return m.err
	}
	m.rulesDeleted = append(m.rulesDeleted, tenant)
	return nil
}

func (m *fakeMimir) SetPlatformRules(_ context.Context, tenant string) error {
	if m.err != nil {
		return m.err
	}
	m.rules = append(m.rules, tenant)
	return nil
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
	objs := []client.Object{metricsTenant("team-a", "0f8fad5b-d9cb-469f-a165-70867728950e", new(int64(1000)), nil, nil)}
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
	res, err := r.Reconcile(ctx, teamA)
	if err != nil || res.RequeueAfter < platformRulesResync || res.RequeueAfter > platformRulesResync+10*time.Minute {
		t.Fatalf("second pass: %v %+v", err, res)
	}
	if want := []string{"team-a_0f8fad5b-d9cb-469f-a165-70867728950e"}; !slices.Equal(m.rules, want) {
		t.Errorf("platform rules written for %v, want %v", m.rules, want)
	}
	var tn kurnikv1.Tenant
	_ = cl.Get(ctx, teamA.NamespacedName, &tn)
	tn.Finalizers = append(tn.Finalizers, FinalizerProxmox)
	if err := cl.Update(ctx, &tn); err != nil {
		t.Fatal(err)
	}
	id := "team-a_0f8fad5b-d9cb-469f-a165-70867728950e"
	cred := func(name, tenantID, role string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: CredentialsNamespace, Name: name,
			Labels: map[string]string{monitoring.LabelCredential: "true"}},
			Data: map[string][]byte{monitoring.KeyTenantID: []byte(tenantID), monitoring.KeyRole: []byte(role)}}
	}
	for _, c := range []*corev1.Secret{cred("read-a", id, "read"), cred("write-a", id, "write"),
		cred("read-b", "team-b_1f8fad5b-d9cb-469f-a165-70867728950e", "read")} {
		if err := cl.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Delete(ctx, &tn); err != nil {
		t.Fatal(err)
	}

	// While the tenant's clusters may still write, Mimir is not asked.
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if len(m.deleted) != 0 {
		t.Fatalf("Mimir asked before the Proxmox finalizer went: %v", m.deleted)
	}
	_ = cl.Get(ctx, teamA.NamespacedName, &tn)
	controllerutil.RemoveFinalizer(&tn, FinalizerProxmox)
	if err := cl.Update(ctx, &tn); err != nil {
		t.Fatal(err)
	}

	// Every credential of the tenant goes first, and Mimir waits for the
	// gateways to drop them.
	res, err = r.Reconcile(ctx, teamA)
	if err != nil || res.RequeueAfter == 0 || len(m.deleted) != 0 {
		t.Fatalf("after revoking: %v %+v %v, want a wait without a call", err, res, m.deleted)
	}
	var left corev1.SecretList
	_ = cl.List(ctx, &left, client.InNamespace(CredentialsNamespace))
	if len(left.Items) != 1 || left.Items[0].Name != "read-b" {
		t.Errorf("credentials left: %v, want only another tenant's", left.Items)
	}

	// Mimir fails: the tenant stays, and the reason is told.
	m.err = errors.New("connection refused")
	res, err = r.Reconcile(ctx, teamA)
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
	if want := []string{id}; !slices.Equal(m.deleted, want) {
		t.Errorf("deleted %v, want %v", m.deleted, want)
	}
	if f, exists := tenantFinalizers(t, cl); exists {
		t.Errorf("tenant still there with finalizers %v", f)
	}
}

// Mimir may not be up yet, for example after `kurnik restore`.
func TestMonitoringDataRetriesRules(t *testing.T) {
	ctx := context.Background()
	r, m, _ := newDataFixture(t, true)
	if _, err := r.Reconcile(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	m.err = errors.New("connection refused")
	if res, err := r.Reconcile(ctx, teamA); err != nil || res.RequeueAfter != time.Minute {
		t.Fatalf("Mimir down: %v %+v, want another try in a minute", err, res)
	}
	m.err = nil
	m.rules = nil
	if _, err := r.Reconcile(ctx, teamA); err != nil || len(m.rules) != 1 {
		t.Fatalf("Mimir back: %v, rules written for %v", err, m.rules)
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

func TestMonitoringDataRulesWhenMonitoringOff(t *testing.T) {
	ctx := context.Background()
	r, m, cl := newDataFixture(t, true)
	for range 2 {
		if _, err := r.Reconcile(ctx, teamA); err != nil {
			t.Fatal(err)
		}
	}
	var tn kurnikv1.Tenant
	_ = cl.Get(ctx, teamA.NamespacedName, &tn)
	tn.Spec.Quota.Metrics.ActiveSeries = new(int64(0))
	if err := cl.Update(ctx, &tn); err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(ctx, teamA)
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("monitoring off: %v %+v", err, res)
	}
	id := "team-a_0f8fad5b-d9cb-469f-a165-70867728950e"
	if !slices.Equal(m.rules, []string{id}) || !slices.Equal(m.rulesDeleted, []string{id}) {
		t.Errorf("rules written %v, deleted %v; want each once for %s", m.rules, m.rulesDeleted, id)
	}
}
