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
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// With the console in the management cluster, owners are bound by the name the
// API server gives them after a sign-in too, in every binding; without it, not.
func TestOwnersOfSignIn(t *testing.T) {
	ctx := context.Background()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "u1"},
		Spec: kurnikv1.TenantSpec{Owners: []string{"group:team-a-admins", "user:dana@example.com"}}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tenant).Build()
	r := &TenantReconciler{Client: cl}
	plain := []string{"team-a-admins", "dana@example.com"}
	both := []string{"team-a-admins", "oidc:team-a-admins", "dana@example.com", "oidc:dana@example.com"}
	for _, step := range []struct {
		client, admins string
		want           []string
	}{{"", "", plain}, {"kurnik-console", "platform", both}, {"kurnik-console", "", both}, {"", "platform", plain}} {
		if err := r.ensureOwnerRBAC(ctx, tenant, "tenant-team-a", Installation{ConsoleClientID: step.client,
			ConsoleAdminGroup: step.admins}); err != nil {
			t.Fatal(err)
		}
		var rbs rbacv1.RoleBindingList
		var crbs rbacv1.ClusterRoleBindingList
		if err := cl.List(ctx, &rbs); err != nil {
			t.Fatal(err)
		}
		if err := cl.List(ctx, &crbs); err != nil {
			t.Fatal(err)
		}
		subjects := map[string][]rbacv1.Subject{}
		for _, b := range rbs.Items {
			subjects[b.Namespace+"/"+b.Name] = b.Subjects
		}
		for _, b := range crbs.Items {
			subjects[b.Name] = b.Subjects
		}
		owners := 0
		for name, subs := range subjects {
			if strings.Contains(name, "volume-guard") {
				continue
			}
			owners++
			var got []string
			for _, s := range subs {
				got = append(got, s.Name)
			}
			want := step.want
			if step.client != "" && step.admins != "" && name == "tenant-team-a/kurnik:tenant-owner" {
				want = append(slices.Clone(want), "oidc:"+step.admins)
			}
			if !slices.Equal(got, want) {
				t.Errorf("client %q, binding %s: subjects %v, want %v", step.client, name, got, want)
			}
		}
		if owners != 4 {
			t.Errorf("%d bindings of owners, want 4", owners)
		}
	}
}

// A token for the console is good only there, and one for a cluster only in its
// tenant's own clusters: the two never share a client ID.
func TestConsoleClientIsItsOwn(t *testing.T) {
	const issuer = "https://idp.example"
	data := map[string]string{KeyOIDCIssuerURL: issuer, KeyOIDCClientID: "kubernetes", KeyConsoleClientID: "kubernetes"}
	if _, err := readOIDC(data); err == nil || !strings.Contains(err.Error(), "client of its own") {
		t.Errorf("the installation's client ID is the console's: %v", err)
	}
	data[KeyConsoleClientID] = "console"
	provider, err := readOIDC(data)
	if err != nil {
		t.Fatal(err)
	}
	inst := Installation{ID: "abcde", OIDC: provider, OIDCIssuer: issuer, ConsoleClientID: "console"}
	named := func(id string) *kurnikv1.Tenant {
		return &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}, Spec: kurnikv1.TenantSpec{OIDCClientID: id}}
	}
	platform, own := usageCluster("web", nil), usageCluster("web", nil)
	if err := setVariable(&own, VariableOIDC, map[string]any{"issuerURL": "https://other.example", "clientID": "console"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, client string
		own, refused bool
	}{
		{"no client of the tenant's", "", false, false},
		{"another client", "team-a", false, false},
		{"the console's client", "console", false, true},
		{"the console's client, but a provider of the owner's", "console", true, false},
	} {
		c := &platform
		if tc.own {
			c = &own
		}
		reason, msg := installationRefusal(c, inst, named(tc.client))
		if refused := reason == "IdentityProviderInvalid"; refused != tc.refused {
			t.Errorf("%s: refused %v (%s)", tc.name, refused, msg)
		}
	}
	inst.ConsoleClientID = ""
	if reason, msg := installationRefusal(&platform, inst, named("console")); reason != "" {
		t.Errorf("without a console: %s %s", reason, msg)
	}
}

func TestConsoleClientChanged(t *testing.T) {
	cm := func(ns, id string) client.Object {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: InstallationConfigMap},
			Data: map[string]string{KeyConsoleClientID: id}}
	}
	for _, tc := range []struct {
		ns, from, to string
		want         bool
	}{{SystemNamespace, "", "c", true}, {SystemNamespace, "c", "", true}, {SystemNamespace, "c", "c", false}, {"tenant-a", "", "c", false}} {
		if got := consoleChanged.Update(event.UpdateEvent{ObjectOld: cm(tc.ns, tc.from), ObjectNew: cm(tc.ns, tc.to)}); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
