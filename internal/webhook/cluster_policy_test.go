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
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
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

func TestEndpointIsThePlatforms(t *testing.T) {
	with := func(endpoint map[string]any, ann string) map[string]any {
		c := sized("web", 1, ann)
		c["spec"].(map[string]any)["controlPlaneEndpoint"] = endpoint
		return c
	}
	set := map[string]any{"host": "192.0.2.20", "port": int64(6443)}
	mine := map[string]any{"host": "198.51.100.7", "port": int64(6443)}
	empty := map[string]any{"host": "", "port": int64(0)}
	granted := reservation(1)
	cases := []struct {
		name     string
		op       admissionv1.Operation
		old, new map[string]any
		allowed  bool
		restored bool
	}{
		{"set on create", admissionv1.Create, nil, with(mine, ""), false, false},
		{"empty on create", admissionv1.Create, nil, with(empty, ""), true, false},
		{"set before the platform does", admissionv1.Update, sized("web", 1, granted), with(mine, granted), false, false},
		{"changed", admissionv1.Update, with(set, granted), with(mine, granted), false, false},
		{"unchanged", admissionv1.Update, with(set, granted), with(set, granted), true, false},
		{"left out", admissionv1.Update, with(set, granted), sized("web", 1, granted), true, true},
		{"emptied", admissionv1.Update, with(set, granted), with(empty, granted), true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := handle(t, testPause(t), c.op, c.old, c.new)
			if r.Allowed != c.allowed {
				t.Fatalf("allowed %v, %v", r.Allowed, r.Result)
			}
			if !c.allowed && !strings.Contains(r.Result.Message, "spec.controlPlaneEndpoint") {
				t.Fatalf("message %q", r.Result.Message)
			}
			if got := strings.Contains(string(mustJSON(t, r.Patches)), "192.0.2.20"); got != c.restored {
				t.Fatalf("restored %v, want %v: %v", got, c.restored, r.Patches)
			}
		})
	}
}

func TestPlatformLabels(t *testing.T) {
	with := func(value, ann string) map[string]any {
		c := sized("web", 1, ann)
		c["metadata"].(map[string]any)["labels"] = map[string]any{"team": value, "kurnik.run/addon-set": value}
		return c
	}
	granted := reservation(1)
	own := with("a", granted)
	own["metadata"].(map[string]any)["labels"].(map[string]any)["team"] = "b"
	for name, c := range map[string]struct {
		op       admissionv1.Operation
		old, new map[string]any
		allowed  bool
	}{
		"set on create":         {admissionv1.Create, nil, with("a", ""), false},
		"changed":               {admissionv1.Update, with("a", granted), with("b", granted), false},
		"added":                 {admissionv1.Update, sized("web", 1, granted), with("a", granted), false},
		"added empty":           {admissionv1.Update, sized("web", 1, granted), with("", granted), false},
		"another label changed": {admissionv1.Update, with("a", granted), own, true},
	} {
		r := handle(t, testPause(t), c.op, c.old, c.new)
		if r.Allowed != c.allowed || !c.allowed && !strings.Contains(r.Result.Message, "label kurnik.run/addon-set") {
			t.Errorf("%s: allowed %v, %v", name, r.Allowed, r.Result)
		}
	}
}

func TestLeftOutPlatformLabelIsPutBack(t *testing.T) {
	old := sized("web", 1, reservation(1))
	old["metadata"].(map[string]any)["labels"] = map[string]any{"kurnik.run/tenant": "a",
		"kurnik.run/addon-set": "standard", "kurnik.run/monitoring-cluster": "web", "team": "x"}
	r := handle(t, testPause(t), admissionv1.Update, old, sized("web", 1, reservation(1)))
	patches := string(mustJSON(t, r.Patches))
	if !r.Allowed || strings.Contains(patches, "team") {
		t.Fatalf("allowed %v, %v, patches %s", r.Allowed, r.Result, patches)
	}
	for _, l := range []string{"tenant", "addon-set", "monitoring-cluster"} {
		if !strings.Contains(patches, l) {
			t.Errorf("label %s not put back: %s", l, patches)
		}
	}
}

// An owner who drops the finalizers of a deleted Cluster would leave behind
// what it has on Proxmox and its hosted etcd.
func TestOwnerKeepsPlatformFinalizers(t *testing.T) {
	for name, c := range map[string]struct {
		had, kept []any
		groups    []string
		refused   bool
	}{
		"the operator's":      {[]any{"kurnik.run/datastore"}, nil, nil, true},
		"one of two":          {[]any{"kurnik.run/datastore", "kurnik.run/volumes"}, []any{"kurnik.run/volumes"}, nil, true},
		"Cluster API's":       {[]any{"cluster.cluster.x-k8s.io"}, nil, nil, true},
		"all kept":            {[]any{"kurnik.run/datastore"}, []any{"kurnik.run/datastore"}, nil, false},
		"the owner's":         {[]any{"example.com/a"}, nil, nil, false},
		"by an administrator": {[]any{"kurnik.run/datastore"}, nil, []string{"kubeadm:cluster-admins"}, false},
		"by some other group": {[]any{"kurnik.run/datastore"}, nil, []string{"system:authenticated"}, true},
	} {
		oldC, newC := sized("web", 1, reservation(1)), sized("web", 1, reservation(1))
		oldC["metadata"].(map[string]any)["finalizers"] = c.had
		newC["metadata"].(map[string]any)["finalizers"] = c.kept
		r := testPause(t).Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update, Namespace: "tenant-a", UserInfo: authenticationv1.UserInfo{Groups: c.groups},
			OldObject: runtime.RawExtension{Raw: mustJSON(t, oldC)}, Object: runtime.RawExtension{Raw: mustJSON(t, newC)}}})
		if r.Allowed == c.refused {
			t.Errorf("%s: allowed %v, %v", name, r.Allowed, r.Result)
		}
	}
}

func TestHostedNameWithDot(t *testing.T) {
	for class, refused := range map[string]bool{"hosted-v0.1.0": true, "standard-v0.4.0": false} {
		u := sized("web.x", 1, reservation(1))
		delete(u["metadata"].(map[string]any), "annotations")
		u["spec"].(map[string]any)["topology"].(map[string]any)["classRef"].(map[string]any)["name"] = class
		r := handle(t, testPause(t), admissionv1.Create, nil, u)
		if r.Allowed == refused || refused && !strings.Contains(r.Result.Message, "dot") {
			t.Errorf("%s: allowed %v, %v", class, r.Allowed, r.Result)
		}
	}
}

func TestTopologyMetadata(t *testing.T) {
	const paused, pool = "cluster.x-k8s.io/paused", "topology.cluster.x-k8s.io/deployment-name"
	for name, c := range map[string]struct {
		kind, key string
		refused   bool
	}{
		"a pause":                   {"annotations", paused, true},
		"a deletion hook":           {"annotations", "pre-terminate.delete.hook.machine.cluster.x-k8s.io/x", true},
		"a drain hook":              {"annotations", "pre-drain.delete.hook.machine.cluster.x-k8s.io/x", true},
		"a pause of Kamaji":         {"annotations", "kamaji.clastix.io/paused", true},
		"a label of Kamaji":         {"labels", "kamaji.clastix.io/name", true},
		"a pool's label":            {"labels", pool, true},
		"the control plane's label": {"labels", "cluster.x-k8s.io/control-plane", true},
		"the leaving nodes' label":  {"labels", "node.cluster.x-k8s.io/kurnik-leaving", true},
		"the settled nodes' label":  {"labels", "node.cluster.x-k8s.io/kurnik-settled", true},
		"a label for the nodes":     {"labels", "node.cluster.x-k8s.io/disk", false},
		"an upgrade held back":      {"annotations", "topology.cluster.x-k8s.io/defer-upgrade", false},
		"the user's own":            {"annotations", "example.com/a", false},
	} {
		meta := func() map[string]any { return map[string]any{c.kind: map[string]any{c.key: ""}} }
		cp, md := sized("web", 1, reservation(1)), sized("web", 1, reservation(1))
		cp["spec"].(map[string]any)["topology"].(map[string]any)["controlPlane"].(map[string]any)["metadata"] = meta()
		workers := md["spec"].(map[string]any)["topology"].(map[string]any)["workers"].(map[string]any)
		workers["machineDeployments"].([]any)[0].(map[string]any)["metadata"] = meta()
		for part, u := range map[string]map[string]any{"the control plane": cp, `worker pool "pool-1"`: md} {
			r := handle(t, testPause(t), admissionv1.Update, sized("web", 1, reservation(1)), u)
			if r.Allowed == c.refused || c.refused && (!strings.Contains(r.Result.Message, part) ||
				!strings.Contains(r.Result.Message, c.key)) {
				t.Errorf("%s on %s: allowed %v, %v", name, part, r.Allowed, r.Result)
			}
			delete(u["metadata"].(map[string]any), "annotations")
			if r = handle(t, testPause(t), admissionv1.Create, nil, u); r.Allowed == c.refused {
				t.Errorf("%s on %s at creation: allowed %v, %v", name, part, r.Allowed, r.Result)
			}
		}
	}
}

func TestGeneratedNamesFollowTheRules(t *testing.T) {
	for prefix, want := range map[string]string{
		"web-":                  "",
		"kurnik-":               "[ReservedName]",
		strings.Repeat("x", 27): "",
		strings.Repeat("x", 28): "[NameTooLong]",
	} {
		c := sized("", 1, "")
		delete(c["metadata"].(map[string]any), "name")
		c["metadata"].(map[string]any)["generateName"] = prefix
		r := handle(t, testPause(t), admissionv1.Create, nil, c)
		if r.Allowed != (want == "") || want != "" && !strings.Contains(r.Result.Message, want) {
			t.Errorf("%s: allowed %v, %v; want %q", prefix, r.Allowed, r.Result, want)
		}
	}
}

func TestPoolBounds(t *testing.T) {
	cluster := func(replicas any, lo, hi string) map[string]any {
		c := sized("web", 1, reservation(1))
		md := map[string]any{"class": "worker", "name": "burst"}
		ann := map[string]any{}
		if lo != "" {
			ann[annotationMinSize] = lo
		}
		if hi != "" {
			ann[annotationMaxSize] = hi
		}
		md["metadata"] = map[string]any{"annotations": ann}
		if replicas != nil {
			md["replicas"] = replicas
		}
		c["spec"].(map[string]any)["topology"].(map[string]any)["workers"] = map[string]any{"machineDeployments": []any{md}}
		return c
	}
	for _, tc := range []struct {
		name     string
		replicas any
		lo, hi   string
		refusal  string
	}{
		{"both", nil, "0", "2", ""},
		{"equal", nil, "2", "2", ""},
		{"neither", int64(1), "", "", ""},
		{"minimum only", nil, "1", "", "both a minimum and a maximum"},
		{"maximum only", nil, "", "2", "both a minimum and a maximum"},
		{"minimum above maximum", nil, "3", "2", "minimum is 3 and its maximum 2"},
		{"never a node", nil, "0", "0", "at least 1"},
		{"replicas too", int64(1), "0", "2", "Remove replicas"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: cluster(tc.replicas, tc.lo, tc.hi)}
			got := denial(poolBoundsRules(nil, u))
			if (got == "") != (tc.refusal == "") || !strings.Contains(got, tc.refusal) {
				t.Errorf("new pool: %q, want %q", got, tc.refusal)
			}
			if tc.refusal != "" && !strings.HasPrefix(got, "[InvalidTopology]") {
				t.Errorf("no reason in %q", got)
			}
			// A pool the cluster already had does not hold up other changes.
			changed := u.DeepCopy()
			mds, _, _ := unstructured.NestedSlice(changed.Object, "spec", "topology", "workers", "machineDeployments")
			mds[0].(map[string]any)["class"] = "another"
			_ = unstructured.SetNestedSlice(changed.Object, mds, "spec", "topology", "workers", "machineDeployments")
			if got := poolBoundsRules(u, changed); len(got) != 0 {
				t.Errorf("a pool whose size settings stay: %v", got)
			}
			// Through the webhook, a change to such bounds is refused.
			r := handle(t, testPause(t), admissionv1.Update, cluster(nil, "0", "1"), u.Object)
			if tc.refusal != "" && (r.Allowed || !strings.Contains(r.Result.Message, tc.refusal)) {
				t.Errorf("update: allowed %v, %v", r.Allowed, r.Result)
			}
		})
	}
}
