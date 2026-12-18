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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

type credFixture struct {
	t   *testing.T
	ctx context.Context
	cl  client.Client
	r   *MonitoringCredentialsReconciler
	req ctrl.Request
}

func newCredFixture(t *testing.T, series int64) *credFixture {
	t.Helper()
	tenant := metricsTenant("team-a", "0f8fad5b-d9cb-469f-a165-70867728950e", new(series), nil, nil)
	c := usageCluster("web", map[string]string{AnnotationGranted: valueTrue})
	c.SetUID("c1")
	c.SetLabels(map[string]string{LabelTenant: "team-a"})
	objs := []client.Object{tenant, &c,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: MonitoringNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: CredentialsNamespace}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap},
			Data: map[string]string{KeyGatewayURL: "https://192.0.2.10:30443/"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayTLSSecret},
			Data: map[string][]byte{KeyCA: []byte("CA1"), corev1.TLSPrivateKeyKey: []byte("KEY")}},
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	return &credFixture{t: t, ctx: context.Background(), cl: cl, r: &MonitoringCredentialsReconciler{Client: cl},
		req: ctrl.Request{NamespacedName: client.ObjectKey{Namespace: TenantNamespace("team-a"), Name: "web"}}}
}

func (f *credFixture) reconcile() ctrl.Result {
	f.t.Helper()
	res, err := f.r.Reconcile(f.ctx, f.req)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

// workload returns the Secret the cluster gets, or nil.
func (f *credFixture) workload() *corev1.Secret {
	f.t.Helper()
	var res corev1.Secret
	if err := f.cl.Get(f.ctx, client.ObjectKey{Namespace: f.req.Namespace, Name: "web" + MonitoringSuffix}, &res); err != nil {
		return nil
	}
	if res.Type != resourceSetType {
		f.t.Errorf("resource Secret type %q", res.Type)
	}
	docs := strings.Split(string(res.Data[keyResource]), yamlSeparator)
	var s corev1.Secret
	if len(docs) != 2 || yaml.Unmarshal([]byte(docs[1]), &s) != nil {
		f.t.Fatalf("resource manifest:\n%s", res.Data[keyResource])
	}
	return &s
}

func (f *credFixture) gateway() *corev1.Secret {
	var gw corev1.Secret
	if err := f.cl.Get(f.ctx, client.ObjectKey{Namespace: CredentialsNamespace,
		Name: GatewayCredentialName(f.req.Namespace, "web")}, &gw); err != nil {
		return nil
	}
	return &gw
}

func TestMonitoringCredentialIssued(t *testing.T) {
	f := newCredFixture(t, 1000)
	f.reconcile()
	s, gw := f.workload(), f.gateway()
	if s == nil || gw == nil {
		t.Fatal("no credential issued")
	}
	token := s.StringData[KeyWorkloadToken]
	if s.Namespace != WorkloadMonitoringNamespace || s.Name != WorkloadCredentialSecret ||
		s.StringData[KeyWorkloadURL] != "https://192.0.2.10:30443" || s.StringData[KeyCA] != "CA1" || len(token) != 43 {
		t.Errorf("workload Secret %s/%s %v", s.Namespace, s.Name, s.StringData)
	}
	if string(gw.Data[monitoring.KeySHA256]) != monitoring.Sum(token) || string(gw.Data[monitoring.KeyRole]) != monitoring.RoleWrite ||
		string(gw.Data[monitoring.KeyTenantID]) != "team-a_0f8fad5b-d9cb-469f-a165-70867728950e" ||
		gw.Labels[monitoring.LabelCredential] != valueTrue {
		t.Errorf("gateway copy %v %v", gw.Labels, gw.Data)
	}
	if _, ok := gw.Data["token"]; ok {
		t.Error("the gateway's copy holds the token")
	}
	m, skipped := monitoring.FromSecrets([]*corev1.Secret{gw})
	if len(m) != 1 || len(skipped) != 0 {
		t.Errorf("the gateway cannot read its copy: %v %v", m, skipped)
	}
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	if err := f.cl.Get(f.ctx, client.ObjectKey{Namespace: f.req.Namespace, Name: "web" + MonitoringSuffix}, crs); err != nil {
		t.Fatal(err)
	}
	if sel, _, _ := unstructured.NestedString(crs.Object, "spec", "clusterSelector", "matchLabels", LabelMonitoringCluster); sel != "web" {
		t.Errorf("selector %q", sel)
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	_ = f.cl.Get(f.ctx, f.req.NamespacedName, c)
	if c.GetLabels()[LabelMonitoringCluster] != "web" {
		t.Errorf("cluster labels %v", c.GetLabels())
	}

	// Again: the same token. A new URL and CA reach the cluster's copy
	// with the same token.
	f.reconcile()
	if f.workload().StringData[KeyWorkloadToken] != token {
		t.Fatal("token changed without reason")
	}
	var cm corev1.ConfigMap
	_ = f.cl.Get(f.ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap}, &cm)
	cm.Data[KeyGatewayURL] = "https://metrics.example.org"
	if err := f.cl.Update(f.ctx, &cm); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if s := f.workload(); s.StringData[KeyWorkloadToken] != token || s.StringData[KeyWorkloadURL] != "https://metrics.example.org" {
		t.Errorf("after the URL changed: %v", s.StringData)
	}

	// The gateway's copy lost: a new token, never the old one again.
	if err := f.cl.Delete(f.ctx, f.gateway()); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if s := f.workload(); s.StringData[KeyWorkloadToken] == token ||
		string(f.gateway().Data[monitoring.KeySHA256]) != monitoring.Sum(s.StringData[KeyWorkloadToken]) {
		t.Error("a lost gateway copy did not give a new token")
	}

	// The cluster goes: the gateway's copy goes.
	if err := f.cl.Delete(f.ctx, c); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if f.gateway() != nil {
		t.Error("the gateway still accepts a deleted cluster's token")
	}
}

func TestMonitoringCredentialRevoked(t *testing.T) {
	// The owner opts out.
	f := newCredFixture(t, 1000)
	f.reconcile()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	_ = f.cl.Get(f.ctx, f.req.NamespacedName, c)
	_ = setVariable(c, variableManagedMonitoring, nil)
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	vars[len(vars)-1] = map[string]any{"name": variableManagedMonitoring, "value": false}
	_ = unstructured.SetNestedSlice(c.Object, vars, "spec", "topology", "variables")
	if err := f.cl.Update(f.ctx, c); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if f.gateway() != nil || f.workload() != nil {
		t.Error("an opted-out cluster keeps its credential")
	}

	// The Tenant is gone, the Cluster not yet.
	f = newCredFixture(t, 1000)
	f.reconcile()
	tenant := &kurnikv1.Tenant{}
	_ = f.cl.Get(f.ctx, client.ObjectKey{Name: "team-a"}, tenant)
	if err := f.cl.Delete(f.ctx, tenant); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if f.gateway() != nil {
		t.Error("a cluster of a deleted tenant keeps its credential")
	}

	// Opting out with the string "false" counts too.
	if managedMonitoring(clusterWith(variableManagedMonitoring, "false")) ||
		!managedMonitoring(clusterWith(variableManagedMonitoring, true)) || !managedMonitoring(clusterWith("other", int64(1))) {
		t.Error("managedMonitoring misread")
	}

	// The tenant has no series quota.
	f = newCredFixture(t, 0)
	f.reconcile()
	if f.gateway() != nil || f.workload() != nil {
		t.Error("a tenant without monitoring got a credential")
	}
}

func TestMonitoringCredentialWaits(t *testing.T) {
	// No endpoint ConfigMap yet: nothing is issued, and it tries again.
	f := newCredFixture(t, 1000)
	var cm corev1.ConfigMap
	_ = f.cl.Get(f.ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap}, &cm)
	_ = f.cl.Delete(f.ctx, &cm)
	if res := f.reconcile(); res.RequeueAfter == 0 {
		t.Error("no retry while the endpoint is missing")
	}
	if f.gateway() != nil {
		t.Error("issued a credential without an endpoint")
	}
	// A user's Secret named like the credential, beside an ungranted
	// cluster, is not touched.
	h := newCredFixture(t, 1000)
	hc := &unstructured.Unstructured{}
	hc.SetGroupVersionKind(gvkCluster)
	_ = h.cl.Get(h.ctx, h.req.NamespacedName, hc)
	hc.SetAnnotations(nil)
	_ = h.cl.Update(h.ctx, hc)
	mine := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: h.req.Namespace, Name: "web" + MonitoringSuffix}}
	_ = h.cl.Create(h.ctx, mine)
	h.reconcile()
	if err := h.cl.Get(h.ctx, client.ObjectKeyFromObject(mine), mine); err != nil {
		t.Error("deleted a Secret kurnik did not make")
	}

	// A Cluster that is not granted gets nothing.
	g := newCredFixture(t, 1000)
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	_ = g.cl.Get(g.ctx, g.req.NamespacedName, c)
	c.SetAnnotations(nil)
	_ = g.cl.Update(g.ctx, c)
	g.reconcile()
	if g.gateway() != nil {
		t.Error("an ungranted cluster got a credential")
	}
}

func clusterWith(name string, value any) *unstructured.Unstructured {
	c := usageCluster("x", nil)
	_ = unstructured.SetNestedSlice(c.Object, []any{map[string]any{"name": name, "value": value}}, "spec", "topology", "variables")
	return &c
}
