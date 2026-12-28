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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func metricsTenant(name, uid string, series *int64, rate *int64, days *int32) *kurnikv1.Tenant {
	t := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(uid)}}
	t.Spec.Quota.Metrics = kurnikv1.MetricsQuota{ActiveSeries: series, SamplesPerSecond: rate, RetentionDays: days}
	return t
}

func TestRuntimeConfig(t *testing.T) {
	now := metav1.Now()
	gone := metricsTenant("gone", "u3", ptr.To[int64](10), nil, nil)
	gone.DeletionTimestamp = &now
	tenants := []kurnikv1.Tenant{
		*metricsTenant("team-b", "u2", ptr.To[int64](500), ptr.To[int64](100), ptr.To[int32](7)),
		*metricsTenant("team-a", "u1", ptr.To[int64](1000), nil, nil),
		*metricsTenant("off", "u4", ptr.To[int64](0), nil, nil),
		*metricsTenant("unset", "u5", nil, nil, nil),
		*gone,
	}
	b, err := RuntimeConfig(tenants, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rt mimirRuntime
	if err := yaml.Unmarshal(b, &rt); err != nil {
		t.Fatal(err)
	}
	want := map[string]mimirLimits{
		"team-a_u1": {MaxGlobalSeriesPerUser: 1000, IngestionRate: 20000, IngestionBurstSize: 400000,
			CompactorBlocksRetentionPeriod: "720h"},
		"team-b_u2": {MaxGlobalSeriesPerUser: 500, IngestionRate: 100, IngestionBurstSize: 10000,
			CompactorBlocksRetentionPeriod: "168h"},
	}
	// A tenant with no series quota, or being deleted, has no quota here, but
	// its webhooks stay within the same networks: Mimir may still have some.
	want["off_u4"], want["unset_u5"], want["gone_u3"] = mimirLimits{}, mimirLimits{}, mimirLimits{}
	if len(rt.Overrides) != len(want) || strings.Contains(string(b), ": 0\n") {
		t.Fatalf("overrides\n%s\nwant %v", b, want)
	}
	for id, l := range want {
		l.ReceiversBlockPrivateAddresses = true
		l.ReceiversBlockCIDRNetworks = webhookNetworks(nil, nil)
		if rt.Overrides[id] != l {
			t.Errorf("%s: %+v, want %+v", id, rt.Overrides[id], l)
		}
	}
	// Stable: the same tenants in another order give the same bytes.
	again, _ := RuntimeConfig([]kurnikv1.Tenant{tenants[1], tenants[0], tenants[2], tenants[3], tenants[4]}, nil, nil)
	if string(again) != string(b) {
		t.Errorf("not stable:\n%s\n%s", b, again)
	}
}

func TestMonitoringLimitsReconcile(t *testing.T) {
	ctx := context.Background()
	a := metricsTenant("team-a", "u1", ptr.To[int64](1000), nil, nil)

	// Monitoring not installed: nothing is written.
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(a).Build()
	r := &MonitoringLimitsReconciler{Client: cl}
	if _, err := r.Reconcile(ctx, ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: MimirRuntimeConfigMap}, &cm); err == nil {
		t.Fatal("wrote the runtime configuration without the monitoring namespace")
	}

	// Installed: the file holds the tenant, and an edit by hand is undone.
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}}
	hand := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: MimirRuntimeConfigMap},
		Data: map[string]string{KeyMimirRuntime: "overrides: {team-a_u1: {max_global_series_per_user: 0}}"}}
	cl = fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(a, ns, hand).Build()
	r = &MonitoringLimitsReconciler{Client: cl}
	if _, err := r.Reconcile(ctx, ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKeyFromObject(hand), &cm); err != nil {
		t.Fatal(err)
	}
	want, _ := RuntimeConfig([]kurnikv1.Tenant{*a}, nil, nil)
	if cm.Data[KeyMimirRuntime] != string(want) {
		t.Errorf("runtime configuration:\n%s\nwant:\n%s", cm.Data[KeyMimirRuntime], want)
	}
}
