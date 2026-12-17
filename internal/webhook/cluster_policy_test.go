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
	"maps"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
)

func TestClusterWithoutManagedTopologyIsRefused(t *testing.T) {
	noTopology := sized("web", 1, "")
	delete(noTopology["spec"].(map[string]any), "topology")
	noClass := sized("web", 1, "")
	delete(noClass["spec"].(map[string]any)["topology"].(map[string]any), "classRef")
	for name, c := range map[string]map[string]any{"no topology": noTopology, "no classRef": noClass} {
		r := handle(t, testPause(t), admissionv1.Create, nil, c)
		if r.Allowed || !strings.HasPrefix(r.Result.Message, "[ManagedTopologyOnly]") ||
			!strings.Contains(r.Result.Message, "spec.topology.classRef") {
			t.Errorf("%s: allowed %v, %q", name, r.Allowed, r.Result.Message)
		}
	}
	// Taking the topology away later is refused too.
	r := handle(t, testPause(t), admissionv1.Update, sized("web", 1, reservation(1)), noTopology)
	if r.Allowed || !strings.Contains(r.Result.Message, "[ManagedTopologyOnly]") {
		t.Fatalf("topology removed: allowed %v, %q", r.Allowed, r.Result.Message)
	}
}

func TestCreateListsEveryBrokenRule(t *testing.T) {
	c := sized("kurnik-"+strings.Repeat("x", 40), 1, "")
	c["metadata"].(map[string]any)["annotations"] = map[string]any{"kurnik.run/granted": "true"}
	c["spec"].(map[string]any)["topology"].(map[string]any)["classRef"].(map[string]any)["namespace"] = "tenant-b"
	c["spec"].(map[string]any)["infrastructureRef"] = map[string]any{
		"apiGroup": "infrastructure.cluster.x-k8s.io", "kind": "ProxmoxCluster", "name": "mine"}
	r := handle(t, testPause(t), admissionv1.Create, nil, c)
	if r.Allowed {
		t.Fatal("allowed")
	}
	for _, want := range []string{"[ReservedName]", "[NameTooLong]", "[PlatformClassOnly]",
		"[PlatformField]", "spec.infrastructureRef", "kurnik.run/granted"} {
		if !strings.Contains(r.Result.Message, want) {
			t.Errorf("message %q lacks %q", r.Result.Message, want)
		}
	}
}

func TestReferencesAreThePlatforms(t *testing.T) {
	ref := map[string]any{"apiGroup": "infrastructure.cluster.x-k8s.io", "kind": "ProxmoxCluster", "name": "web-abcde"}
	withRef := func(name string) map[string]any {
		c := sized("web", 1, reservation(1))
		r := maps.Clone(ref)
		r["name"] = name
		c["spec"].(map[string]any)["infrastructureRef"] = r
		return c
	}
	// Pointing an existing cluster at another ProxmoxCluster is refused.
	r := handle(t, testPause(t), admissionv1.Update, withRef("web-abcde"), withRef("mine"))
	if r.Allowed || !strings.Contains(r.Result.Message, "spec.infrastructureRef") {
		t.Fatalf("changed reference: allowed %v, %q", r.Allowed, r.Result.Message)
	}
	// Leaving it out, as an apply of the user's own file does, puts it back.
	r = handle(t, testPause(t), admissionv1.Update, withRef("web-abcde"), sized("web", 1, reservation(1)))
	if !r.Allowed || !strings.Contains(string(mustJSON(t, r.Patches)), "web-abcde") {
		t.Fatalf("left-out reference not restored: allowed %v, %v, %v", r.Allowed, r.Result, r.Patches)
	}
	// Unchanged passes without a patch.
	r = handle(t, testPause(t), admissionv1.Update, withRef("web-abcde"), withRef("web-abcde"))
	if !r.Allowed || len(r.Patches) != 0 {
		t.Fatalf("unchanged reference: allowed %v, patches %v", r.Allowed, r.Patches)
	}
}

func TestUpdateListsEveryBrokenRule(t *testing.T) {
	old := sized("web", 1, "")
	old["spec"].(map[string]any)["paused"] = true
	c := sized("web", 1, "")
	c["metadata"].(map[string]any)["annotations"] = map[string]any{"kurnik.run/vmid-range": "1-2"}
	c["spec"].(map[string]any)["topology"].(map[string]any)["classRef"].(map[string]any)["namespace"] = "tenant-b"
	r := handle(t, testPause(t), admissionv1.Update, old, c)
	for _, want := range []string{"[PlatformField]", "[PlatformClassOnly]", "[NotGranted]"} {
		if r.Allowed || !strings.Contains(r.Result.Message, want) {
			t.Errorf("allowed %v, message %q lacks %q", r.Allowed, r.Result.Message, want)
		}
	}
}

func TestOverflowingGrowthIsRefused(t *testing.T) {
	// A max-size so large that, multiplied by the worker size, it would wrap
	// around to a reservation that fits.
	huge := sized("web", 1, reservation(1))
	pools := huge["spec"].(map[string]any)["topology"].(map[string]any)["workers"].(map[string]any)
	pools["machineDeployments"].([]any)[0].(map[string]any)["metadata"] = map[string]any{
		"annotations": map[string]any{annotationMaxSize: "4611686018427387903"}}
	r := handle(t, testPause(t), admissionv1.Update, sized("web", 1, reservation(1)), huge)
	if r.Allowed {
		t.Fatalf("an overflowing pool was allowed to grow, patches %v", r.Patches)
	}
}
