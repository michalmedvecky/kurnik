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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func TestReadOIDC(t *testing.T) {
	if o, err := readOIDC(map[string]string{"id": "abcde"}); o != nil || err != nil {
		t.Fatalf("no provider: %v %v", o, err)
	}
	o, err := readOIDC(map[string]string{KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "kubernetes"})
	if err != nil || o.UsernameClaim != "email" || o.GroupsClaim != "groups" {
		t.Fatalf("defaults: %+v %v", o, err)
	}
	v := o.Variable(false)
	if v["usernamePrefix"] != OIDCPrefix || v["groupsPrefix"] != OIDCPrefix || v["ca"] != nil ||
		v[FieldTokenLifetime] != nil || o.Variable(true)[FieldTokenLifetime] != int64(1440) {
		t.Fatalf("variable = %v", v)
	}
	for _, bad := range []map[string]string{
		{KeyOIDCIssuerURL: "http://idp.example", KeyOIDCClientID: "k"},
		{KeyOIDCIssuerURL: "https://idp.example"},
		{KeyOIDCClientID: "k"},
		{KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "k", KeyOIDCMaxLifetime: "1441"},
		{KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "k", KeyOIDCMaxLifetime: "1h"},
	} {
		if _, err := readOIDC(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

func TestOwnersBinding(t *testing.T) {
	b, err := ownersBinding([]string{"group:team-a-admins", "user:dana@example.com", "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"name: cluster-admin", "name: oidc:team-a-admins", "kind: Group", "name: oidc:dana@example.com"} {
		if !strings.Contains(s, want) {
			t.Errorf("binding lacks %q:\n%s", want, s)
		}
	}
	if empty, _ := ownersBinding(nil); !strings.Contains(string(empty), "subjects: []") {
		t.Errorf("no owners must still write an empty binding:\n%s", empty)
	}
}

func TestEnsureWorkloadOwners(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"},
		Spec: kurnikv1.TenantSpec{Owners: []string{"group:team-a-admins"}}}
	ns := TenantNamespace("team-a")
	inst := Installation{ID: "abcde", OIDC: &OIDC{IssuerURL: "https://idp.example", ClientID: "k"}}
	if err := ensureWorkloadOwners(ctx, cl, tenant, ns, inst); err != nil {
		t.Fatal(err)
	}
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: ownersName}, crs); err != nil {
		t.Fatal(err)
	}
	if sel, _, _ := unstructured.NestedString(crs.Object, "spec", "clusterSelector", "matchLabels", LabelTenant); sel != "team-a" {
		t.Fatalf("selector = %q", sel)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: ownersName}, &cm); err != nil ||
		!strings.Contains(cm.Data["owners.yaml"], "oidc:team-a-admins") {
		t.Fatalf("owners ConfigMap: %v %v", cm.Data, err)
	}
	// Without an identity provider both go.
	if err := ensureWorkloadOwners(ctx, cl, tenant, ns, Installation{ID: "abcde"}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: ownersName}, &cm); err == nil {
		t.Fatal("owners ConfigMap left without an identity provider")
	}
}

// What a sign-in needs to know of the provider: its CA, and the scopes of the
// installation's provider, not of one an owner chose.
func TestClusterAccessProvider(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "abcde", KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "k",
			KeyOIDCScopes: "email roles"}}
	for _, tc := range []struct{ name, mark, issuer, scopes string }{
		{"the installation's provider", OIDCFromPlatform, "https://idp.example", "email roles"},
		{"the installation's former provider", OIDCFromPlatform, "https://old.example", DefaultOIDCScopes},
		{"an owner's provider", "", "https://idp.example", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ann := map[string]string{AnnotationGranted: valueTrue}
			if tc.mark != "" {
				ann[AnnotationOIDC] = tc.mark
			}
			c := usageCluster("web", ann)
			_ = unstructured.SetNestedField(c.Object, map[string]any{"host": "192.0.2.20", "port": int64(6443)},
				"spec", "controlPlaneEndpoint")
			_ = setVariable(&c, "oidc", map[string]any{"issuerURL": tc.issuer, "clientID": "k", "ca": "IDP"})
			ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-ca"},
				Data: map[string][]byte{corev1.TLSCertKey: []byte("CERT")}}
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(&c, ca, inst.DeepCopy()).Build()
			r := &ClusterAccessReconciler{Client: cl}
			reqs := r.clustersOfInstallation(ctx, inst)
			if len(reqs) != 1 || len(r.clustersOfInstallation(ctx, &corev1.ConfigMap{})) != 0 {
				t.Fatalf("requests for a changed installation: %v", reqs)
			}
			if _, err := r.Reconcile(ctx, reqs[0]); err != nil {
				t.Fatal(err)
			}
			var cm corev1.ConfigMap
			if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web" + AccessSuffix}, &cm); err != nil {
				t.Fatal(err)
			}
			if cm.Data[KeyAccessOIDCCA] != "IDP" || cm.Data[KeyAccessOIDCScopes] != tc.scopes {
				t.Errorf("data = %v, want scopes %q", cm.Data, tc.scopes)
			}
		})
	}
}

// A Cluster made again under the same name does not get the earlier one's
// ConfigMap, and settings that cannot be read leave the scopes alone.
func TestClusterAccessStale(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	c := usageCluster("web", map[string]string{AnnotationGranted: valueTrue, AnnotationOIDC: OIDCFromPlatform})
	c.SetUID("2")
	_ = setVariable(&c, "oidc", map[string]any{"issuerURL": "https://idp.example", "clientID": "k"})
	old := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web" + AccessSuffix, UID: "cm"},
		Data: map[string]string{KeyAccessOIDCIssuerURL: "https://other.example"}}
	ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-ca"},
		Data: map[string][]byte{corev1.TLSCertKey: []byte("CERT")}}
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "abcde", KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "k",
			KeyOIDCScopes: "email roles"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(&c, ca, old, inst).Build()
	r := &ClusterAccessReconciler{Client: cl}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&c)}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKeyFromObject(old), &cm); !apierrors.IsNotFound(err) {
		t.Errorf("the earlier cluster's ConfigMap is still there: %v %v", err, cm.Data)
	}

	_ = unstructured.SetNestedField(c.Object, map[string]any{"host": "192.0.2.20", "port": int64(6443)},
		"spec", "controlPlaneEndpoint")
	if err := cl.Update(ctx, &c); err != nil {
		t.Fatal(err)
	}
	for _, issuer := range []string{"https://idp.example", "http://broken.example"} {
		inst.Data[KeyOIDCIssuerURL] = issuer
		if err := cl.Update(ctx, inst); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := cl.Get(ctx, client.ObjectKeyFromObject(old), &cm); err != nil || cm.Data[KeyAccessOIDCScopes] != "email roles" {
			t.Errorf("installation's issuer %s: %v %v", issuer, err, cm.Data)
		}
	}
}

func TestClusterAccess(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	c := usageCluster("web", map[string]string{AnnotationGranted: valueTrue})
	_ = unstructured.SetNestedField(c.Object, map[string]any{"host": "192.0.2.20", "port": int64(6443)},
		"spec", "controlPlaneEndpoint")
	_ = setVariable(&c, "oidc", map[string]any{"issuerURL": "https://idp.example", "clientID": "k"})
	ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-ca"},
		Data: map[string][]byte{corev1.TLSCertKey: []byte("CERT"), corev1.TLSPrivateKeyKey: []byte("KEY")}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(&c, ca).Build()
	r := &ClusterAccessReconciler{Client: cl}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: "web"}}); err != nil {
		t.Fatal(err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web" + AccessSuffix}, &cm); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{KeyAccessServer: "https://192.0.2.20:6443", KeyAccessCA: "CERT",
		KeyAccessOIDCIssuerURL: "https://idp.example", KeyAccessOIDCClientID: "k"}
	for k, v := range want {
		if cm.Data[k] != v {
			t.Errorf("%s = %q, want %q", k, cm.Data[k], v)
		}
	}
	for _, v := range cm.Data {
		if strings.Contains(v, "KEY") {
			t.Fatal("the CA key reached the access ConfigMap")
		}
	}
	if len(cm.OwnerReferences) != 1 || cm.OwnerReferences[0].Name != "web" {
		t.Fatalf("owner = %v", cm.OwnerReferences)
	}
}
