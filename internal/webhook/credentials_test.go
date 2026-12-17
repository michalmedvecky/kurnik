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
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func credentialsRequest(t *testing.T, ns string, obj map[string]any) admission.Response {
	t.Helper()
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return CredentialsNamespace{}.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create, Namespace: ns, Object: runtime.RawExtension{Raw: b},
	}})
}

func proxmoxCluster(ref map[string]any) map[string]any {
	spec := map[string]any{"dnsServers": []any{"192.0.2.1"}}
	if ref != nil {
		spec["credentialsRef"] = ref
	}
	return map[string]any{
		"apiVersion": "infrastructure.cluster.x-k8s.io/v1alpha2", "kind": "ProxmoxCluster",
		"metadata": map[string]any{"name": "web", "namespace": "tenant-a"}, "spec": spec,
	}
}

func TestCredentialsNamespace(t *testing.T) {
	template := map[string]any{
		"apiVersion": "infrastructure.cluster.x-k8s.io/v1alpha2", "kind": "ProxmoxClusterTemplate",
		"metadata": map[string]any{"name": "t", "namespace": "tenant-a"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"credentialsRef": map[string]any{"name": "proxmox-capmox", "namespace": "tenant-b"}}}},
	}
	cases := []struct {
		name    string
		obj     map[string]any
		allowed bool
	}{
		{"no reference", proxmoxCluster(nil), true},
		{"name only", proxmoxCluster(map[string]any{"name": "proxmox-capmox"}), true},
		{"own namespace", proxmoxCluster(map[string]any{"name": "proxmox-capmox", "namespace": "tenant-a"}), true},
		{"empty namespace", proxmoxCluster(map[string]any{"name": "proxmox-capmox", "namespace": ""}), true},
		{"another tenant", proxmoxCluster(map[string]any{"name": "proxmox-capmox", "namespace": "tenant-b"}), false},
		{"the platform's", proxmoxCluster(map[string]any{"name": "main-platform-token", "namespace": "kurnik-system"}), false},
		{"not a string", proxmoxCluster(map[string]any{"name": "proxmox-capmox", "namespace": 7}), false},
		{"template", template, false},
	}
	for _, c := range cases {
		r := credentialsRequest(t, "tenant-a", c.obj)
		if r.Allowed != c.allowed {
			t.Errorf("%s: allowed %v, want %v (%v)", c.name, r.Allowed, c.allowed, r.Result)
			continue
		}
		if !r.Allowed && (!strings.HasPrefix(r.Result.Message, "[ForeignCredentials]") ||
			!strings.Contains(r.Result.Message, "credentialsRef.namespace")) {
			t.Errorf("%s: message %q", c.name, r.Result.Message)
		}
	}
	// A class template in kurnik-system that names its own namespace would
	// be copied into every tenant's namespace with the platform's Secret.
	own := template["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	own["credentialsRef"] = map[string]any{"name": "main-platform-token", "namespace": "kurnik-system"}
	template["metadata"].(map[string]any)["namespace"] = "kurnik-system"
	if r := credentialsRequest(t, "kurnik-system", template); r.Allowed ||
		!strings.Contains(r.Result.Message, "a template names no namespace") {
		t.Errorf("template naming its own namespace: allowed %v, %q", r.Allowed, r.Result.Message)
	}
	own["credentialsRef"] = map[string]any{"name": "proxmox-capmox"}
	if r := credentialsRequest(t, "kurnik-system", template); !r.Allowed {
		t.Errorf("template with a name only refused: %v", r.Result)
	}
	own["credentialsRef"] = map[string]any{"name": "proxmox-capmox", "namespace": "tenant-b"}
	if r := credentialsRequest(t, "tenant-a", template); !strings.Contains(r.Result.Message, "spec.template.spec.credentialsRef") {
		t.Errorf("template: message does not name the field: %q", r.Result.Message)
	}
}
