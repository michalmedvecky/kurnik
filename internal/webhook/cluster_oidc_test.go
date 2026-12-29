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

package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// The installation of quotaPause: issuer https://platform.example, client ID
// all, limit 60 minutes. Class limited knows the limit, class plain does not.
func TestOIDCRules(t *testing.T) {
	class := func(name string, fields map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"variables": []any{map[string]any{
			"name": "oidc", "schema": map[string]any{"openAPIV3Schema": map[string]any{"properties": fields}}}}}}}
		u.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: "ClusterClass"})
		u.SetNamespace(ClassNamespace)
		u.SetName(name)
		return u
	}
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, nil,
		class("plain", map[string]any{}), class("limited", map[string]any{"maxTokenLifetimeMinutes": map[string]any{"type": "integer"}}))
	// limit 0 leaves the field out; an empty issuer leaves the variable out.
	of := func(className, issuer, clientID string, limit int64, marked bool) map[string]any {
		ann := map[string]string{"kurnik.run/granted": "true"}
		if marked {
			ann["kurnik.run/oidc"] = "platform"
		}
		var vars []map[string]any
		if issuer != "" {
			value := map[string]any{"issuerURL": issuer, "clientID": clientID}
			if limit != 0 {
				value["maxTokenLifetimeMinutes"] = limit
			}
			vars = append(vars, map[string]any{"name": "oidc", "value": value})
		}
		c := cluster(ann, false, vars...)
		c["spec"].(map[string]any)["topology"].(map[string]any)["classRef"].(map[string]any)["name"] = className
		return c
	}
	const platform, own = "https://platform.example", "https://own.example"
	overridden := func(c map[string]any, clientID string) map[string]any {
		c["spec"].(map[string]any)["topology"].(map[string]any)["controlPlane"] = map[string]any{"variables": map[string]any{
			"overrides": []any{map[string]any{"name": "oidc", "value": map[string]any{"issuerURL": platform, "clientID": clientID}}}}}
		return c
	}
	waiting := func(c map[string]any) map[string]any {
		delete(c["metadata"].(map[string]any), "annotations")
		return c
	}
	noIssuer := of("limited", own, "x", 0, false)
	delete(noIssuer["spec"].(map[string]any)["topology"].(map[string]any)["variables"].([]any)[0].(map[string]any)["value"].(map[string]any), "issuerURL")
	for _, tc := range []struct {
		name     string
		old, new map[string]any // old nil: a new cluster
		admin    bool
		denied   string // part of the refusal
		patch    string // part of the patches; "-" for none
	}{
		{"unchanged", of("limited", platform, "all", 60, true), of("limited", platform, "all", 60, true), false, "", "-"},
		{"another client ID", of("limited", platform, "all", 60, true), of("limited", platform, "x", 60, true), false, `client ID "all"`, ""},
		{"a longer life", of("limited", platform, "all", 60, true), of("limited", platform, "all", 1440, true), false, "is 60, not 1440", ""},
		{"the limit left out", of("limited", platform, "all", 60, true), of("limited", platform, "all", 0, true), false, "", "maxTokenLifetimeMinutes"},
		{"an administrator's limit left out", of("limited", platform, "all", 30, true), of("limited", platform, "all", 0, true), false, "", ":30"},
		{"an administrator's client ID stays", of("limited", platform, "x", 60, true), of("limited", platform, "x", 0, true), false, "", ":60"},
		{"a provider of their own", of("limited", platform, "all", 60, true), of("limited", own, "x", 0, true), false, "", "kurnik.run~1oidc"},
		{"back to the platform's, another client ID", of("limited", own, "x", 0, false), of("limited", platform, "x", 60, false), false, `client ID "all"`, ""},
		{"back to the platform's", of("limited", own, "x", 0, false), of("limited", platform, "all", 0, false), false, "", ":60"},
		{"a class without the limit", of("plain", own, "x", 0, false), of("plain", platform, "all", 0, false), false, "", "-"},
		{"an administrator's change keeps the mark", of("limited", platform, "all", 60, true), of("limited", platform, "x", 1440, true), true, "", "-"},
		{"an override", of("limited", platform, "all", 60, true), overridden(of("limited", platform, "all", 60, true), "x"), false, "remove its override", ""},
		{"an override that was there", overridden(of("limited", platform, "all", 60, true), "x"),
			overridden(of("limited", platform, "all", 60, true), "x"), false, "", "-"},
		{"to another class with an override", overridden(of("plain", platform, "all", 0, true), "x"),
			overridden(of("limited", platform, "all", 0, true), "x"), false, "remove its override", ""},
		{"to another class while it waits", waiting(of("plain", platform, "all", 0, false)),
			waiting(of("limited", platform, "all", 0, false)), false, "", ":60"},
		{"to a class without the limit while it waits", waiting(of("limited", platform, "all", 60, false)),
			waiting(of("plain", platform, "all", 0, false)), false, "", "-"},
		{"no issuer", of("limited", own, "x", 0, false), noIssuer, false, "", "-"},
		{"new, another client ID", nil, of("limited", platform, "x", 0, false), false, `client ID "all"`, ""},
		{"new, the platform's by name", nil, of("limited", platform, "all", 0, false), false, "", "maxTokenLifetimeMinutes"},
		{"new, a provider of their own", nil, of("limited", own, "x", 1440, false), false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update, Namespace: "tenant-a"}}
			if tc.admin {
				req.UserInfo = authenticationv1.UserInfo{Groups: []string{"kubeadm:cluster-admins"}}
			}
			if tc.old == nil {
				req.Operation = admissionv1.Create
				delete(tc.new["metadata"].(map[string]any), "annotations")
			} else {
				req.OldObject.Raw = mustJSON(t, tc.old)
			}
			req.Object = runtime.RawExtension{Raw: mustJSON(t, tc.new)}
			r := p.Handle(context.Background(), req)
			if tc.denied != "" {
				if r.Allowed || !strings.HasPrefix(r.Result.Message, "[IdentityProvider] ") || !strings.Contains(r.Result.Message, tc.denied) {
					t.Fatalf("want a refusal with %q, got %v %v", tc.denied, r.Allowed, r.Result)
				}
				return
			}
			b, _ := json.Marshal(r.Patches)
			if !r.Allowed {
				t.Fatalf("refused: %v", r.Result)
			}
			if tc.patch == "-" && len(r.Patches) > 0 || tc.patch != "-" && !strings.Contains(string(b), tc.patch) {
				t.Errorf("patches %s, want %q", b, tc.patch)
			}
		})
	}
}

// A tenant took the web console's client ID: its owner cannot give it to a
// cluster that runs (decision 0048).
func TestConsoleClientStaysOutOfClusters(t *testing.T) {
	ctx := context.Background()
	class := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	class.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: "ClusterClass"})
	class.SetNamespace(ClassNamespace)
	class.SetName("standard-v0.1.0")
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, nil, class)
	cl := p.Reader.(client.Client)
	var tenant kurnikv1.Tenant
	var inst corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKey{Name: "a"}, &tenant); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "kurnik-system", Name: "kurnik-installation"}, &inst); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.OIDCClientID = "console"
	inst.Data["consoleClientID"] = "console"
	if err := errors.Join(cl.Update(ctx, &tenant), cl.Update(ctx, &inst)); err != nil {
		t.Fatal(err)
	}
	with := func(id string) runtime.RawExtension {
		return runtime.RawExtension{Raw: mustJSON(t, cluster(map[string]string{"kurnik.run/granted": "true"}, false,
			map[string]any{"name": "oidc", "value": map[string]any{"issuerURL": "https://platform.example", "clientID": id}}))}
	}
	r := p.Handle(ctx, admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Update,
		Namespace: "tenant-a", OldObject: with("all"), Object: with("console")}})
	if r.Allowed || !strings.Contains(r.Result.Message, "the client of the web console") {
		t.Errorf("the console's client ID in a cluster: %v %v", r.Allowed, r.Result)
	}
}
