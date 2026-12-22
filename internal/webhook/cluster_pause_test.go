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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

func cluster(ann map[string]string, paused bool, vars ...map[string]any) map[string]any {
	a := map[string]any{}
	for k, v := range ann {
		a[k] = v
	}
	vs := make([]any, 0, len(vars))
	for _, v := range vars {
		vs = append(vs, v)
	}
	return map[string]any{
		"apiVersion": "cluster.x-k8s.io/v1beta2",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "web", "namespace": "tenant-a", "annotations": a},
		"spec": map[string]any{
			"paused":   paused,
			"topology": map[string]any{"variables": vs, "classRef": map[string]any{"name": "standard-v0.1.0", "namespace": "kurnik-system"}},
		},
	}
}

func update(t *testing.T, oldObj, newObj map[string]any) admission.Response {
	t.Helper()
	o, err := json.Marshal(oldObj)
	if err != nil {
		t.Fatal(err)
	}
	n, err := json.Marshal(newObj)
	if err != nil {
		t.Fatal(err)
	}
	return testPause(t).Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Update,
		Namespace: "tenant-a",
		OldObject: runtime.RawExtension{Raw: o},
		Object:    runtime.RawExtension{Raw: n},
	}})
}

// The backup schedule is the owner's; what cannot be read is refused.
func TestBackupScheduleRules(t *testing.T) {
	cluster := func(ann map[string]string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetName("web")
		u.SetAnnotations(ann)
		return u
	}
	find := func(broken []string) string {
		for _, b := range broken {
			if strings.HasPrefix(b, reasonEtcdBackup) || strings.HasPrefix(b, reasonPlatformField) {
				return b
			}
		}
		return ""
	}
	for name, c := range map[string]struct{ value, want string }{
		"set": {"12", ""}, "off": {"0", ""}, "no number": {"weekly", `is "weekly"; it must be a whole number from 0 to 1000`}, "negative": {"-1", "from 0 to 1000"},
	} {
		u := cluster(map[string]string{controller.AnnotationBackupKeep: c.value})
		for op, got := range map[string]string{"create": find(createRules(u)), "change": find(updateRules(cluster(nil), u, false))} {
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("%s, %s: %q", name, op, got)
			}
		}
		if got := find(updateRules(u, cluster(nil), false)); got != "" {
			t.Errorf("%s: removing it: %q", name, got)
		}
	}
	u := cluster(map[string]string{controller.AnnotationBackupHours: "0"})
	if find(createRules(u)) == "" {
		t.Error("a backup every 0 hours was admitted")
	}
}

func TestUpdateProtectsPlatformFields(t *testing.T) {
	granted := map[string]string{"kurnik.run/granted": "true", "kurnik.run/controller-vmid": "7390"}
	kv := map[string]any{"name": "kurnik", "value": map[string]any{"vmidRange": map[string]any{"start": 7300, "end": 7389}}}
	other := map[string]any{"name": "workerSize", "value": map[string]any{"vcpus": 4}}
	foreign := map[string]any{"name": "kurnik", "value": map[string]any{"vmidRange": map[string]any{"start": int64(7400), "end": int64(7489)}}}

	cases := []struct {
		name    string
		old     map[string]any
		new     map[string]any
		allowed bool
		patched bool
	}{
		{"other changes pass", cluster(granted, false, kv), cluster(granted, false, kv, other), true, false},
		{"changed controller VMID", cluster(granted, false, kv), cluster(map[string]string{"kurnik.run/granted": "true", "kurnik.run/controller-vmid": "7490"}, false, kv), false, false},
		{"self-granted", cluster(map[string]string{"kurnik.run/paused-by-platform": "true"}, true), cluster(map[string]string{"kurnik.run/paused-by-platform": "true", "kurnik.run/granted": "true"}, true), false, false},
		{"removed platform annotation", cluster(granted, false, kv), cluster(map[string]string{"kurnik.run/granted": "true"}, false, kv), false, false},
		{"changed kurnik variable", cluster(granted, false, kv), cluster(granted, false, foreign), false, false},
		{"kurnik variable added by user", cluster(nil, true), cluster(nil, true, foreign), false, false},
		{"unpause before grant", cluster(map[string]string{"kurnik.run/paused-by-platform": "true"}, true), cluster(map[string]string{"kurnik.run/paused-by-platform": "true"}, false), false, false},
		{"pause after grant", cluster(granted, false, kv), cluster(granted, true, kv), true, false},
		{"variable dropped by apply is restored", cluster(granted, false, kv, other), cluster(granted, false, other), true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := update(t, c.old, c.new)
			if r.Allowed != c.allowed {
				t.Fatalf("allowed = %v, want %v (%v)", r.Allowed, c.allowed, r.Result)
			}
			if got := len(r.Patches) > 0; got != c.patched {
				t.Fatalf("patched = %v, want %v (%v)", got, c.patched, r.Patches)
			}
		})
	}
}

func withOverride(obj map[string]any, part string, v map[string]any) map[string]any {
	topo := obj["spec"].(map[string]any)["topology"].(map[string]any)
	ov := map[string]any{"overrides": []any{v}}
	if part == "controlPlane" {
		topo["controlPlane"] = map[string]any{"replicas": int64(1), "variables": ov}
	} else {
		topo["workers"] = map[string]any{"machineDeployments": []any{
			map[string]any{"name": "pool-1", "class": "worker", "variables": ov},
		}}
	}
	return obj
}

func TestOverridesOfKurnikVariable(t *testing.T) {
	foreign := map[string]any{"name": "kurnik", "value": map[string]any{"vmidRange": map[string]any{"start": int64(7400), "end": int64(7489)}}}
	granted := map[string]string{"kurnik.run/granted": "true"}
	for _, part := range []string{"controlPlane", "worker"} {
		t.Run("update adds one for "+part, func(t *testing.T) {
			r := update(t, cluster(granted, false), withOverride(cluster(granted, false), part, foreign))
			if r.Allowed {
				t.Fatal("an override of kurnik was allowed")
			}
		})
		t.Run("create strips one for "+part, func(t *testing.T) {
			raw, err := json.Marshal(withOverride(cluster(nil, false), part, foreign))
			if err != nil {
				t.Fatal(err)
			}
			r := testPause(t).Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create, Namespace: "tenant-a", Object: runtime.RawExtension{Raw: raw},
			}})
			if !r.Allowed {
				t.Fatalf("create refused: %v", r.Result)
			}
			u := &unstructured.Unstructured{Object: withOverride(cluster(nil, false), part, foreign)}
			stripOverrides(u)
			if left := kurnikOverrides(u); len(left) > 0 {
				t.Fatalf("override not stripped: %v", left)
			}
			if _, found, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "topology", "controlPlane", "variables"); found {
				t.Fatal("an empty variables block was left on the control plane")
			}
		})
	}
	t.Run("other overrides pass", func(t *testing.T) {
		size := map[string]any{"name": "workerSize", "value": map[string]any{"vcpus": 8}}
		old := cluster(granted, false)
		old["status"] = topologySeen(0)
		r := update(t, old, withOverride(cluster(granted, false), "worker", size))
		if !r.Allowed {
			t.Fatalf("refused: %v", r.Result)
		}
	})
}

func TestClassFromElsewhereIsRefused(t *testing.T) {
	granted := map[string]string{"kurnik.run/granted": "true"}
	other := cluster(granted, false)
	other["spec"].(map[string]any)["topology"].(map[string]any)["classRef"] = map[string]any{"name": "standard-v0.1.0", "namespace": "tenant-b"}
	if r := update(t, cluster(granted, false), other); r.Allowed {
		t.Fatal("a class from another namespace was allowed")
	}
}

func TestPlatformOIDCIsRestored(t *testing.T) {
	kv := map[string]any{"name": "kurnik", "value": map[string]any{"vmidRange": map[string]any{"start": int64(7300), "end": int64(7389)}}}
	oidc := map[string]any{"name": "oidc", "value": map[string]any{"issuerURL": "https://idp.example", "clientID": "k"}}
	platform := map[string]string{"kurnik.run/granted": "true", "kurnik.run/oidc": "platform"}
	own := map[string]string{"kurnik.run/granted": "true"}

	r := update(t, cluster(platform, false, kv, oidc), cluster(platform, false))
	if !r.Allowed || !strings.Contains(string(mustJSON(t, r.Patches)), "idp.example") ||
		!strings.Contains(string(mustJSON(t, r.Patches)), "vmidRange") {
		t.Fatalf("the platform's oidc and kurnik were not put back: %v %v", r.Result, r.Patches)
	}
	// Replacing the platform's oidc makes it the owner's: the mark goes.
	mine := map[string]any{"name": "oidc", "value": map[string]any{"issuerURL": "https://own.example", "clientID": "k"}}
	r = update(t, cluster(platform, false, kv, oidc), cluster(platform, false, kv, mine))
	if !r.Allowed || !strings.Contains(string(mustJSON(t, r.Patches)), "kurnik.run~1oidc") {
		t.Fatalf("the platform mark stayed on an owner's oidc: %v %v", r.Result, r.Patches)
	}
	// An owner's own oidc is theirs to drop.
	if r := update(t, cluster(own, false, kv, oidc), cluster(own, false, kv)); !r.Allowed || len(r.Patches) > 0 {
		t.Fatalf("an owner's oidc was put back: %v %v", r.Result, r.Patches)
	}
}
