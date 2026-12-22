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
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// release is a class of a family that takes clusters from other releases.
func release(name, family, versions, movesFrom string) *unstructured.Unstructured {
	cc := class(name, versions)
	cc.SetLabels(map[string]string{LabelClassFamily: family})
	if movesFrom != "" {
		ann := cc.GetAnnotations()
		ann[AnnotationMovesFrom] = movesFrom
		cc.SetAnnotations(ann)
	}
	return cc
}

// addon is one chart of a release's add-on set.
func addon(set string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "addons.cluster.x-k8s.io/v1alpha1",
		"kind": "HelmChartProxy", "metadata": map[string]any{"name": set + "-cilium", "namespace": ClassNamespace}}}
	u.SetLabels(map[string]string{controller.LabelAddonSet: set})
	return u
}

type edit func(c map[string]any)

// running is a granted cluster on which nothing is being rolled out.
func running(className string, edits ...edit) map[string]any {
	c := versioned(className, "v1.36.8", 1, false)
	c["status"] = map[string]any{
		"observedGeneration": int64(0),
		"conditions": []any{map[string]any{"type": "TopologyReconciled", "status": "True",
			"observedGeneration": int64(0)}},
		"controlPlane": map[string]any{"desiredReplicas": int64(1), "replicas": int64(1), "upToDateReplicas": int64(1)},
		"workers":      map[string]any{"desiredReplicas": int64(1), "replicas": int64(1), "upToDateReplicas": int64(1)},
	}
	for _, e := range edits {
		e(c)
	}
	return c
}

func paused(c map[string]any) { c["spec"].(map[string]any)["paused"] = true }

// onOlder puts the cluster on the version before the one of running.
func onOlder(c map[string]any) {
	c["spec"].(map[string]any)["topology"].(map[string]any)["version"] = "v1.36.7"
}

func moving(phase controller.ClassMovePhase, to string, from ...string) edit {
	return func(c map[string]any) {
		u := &unstructured.Unstructured{Object: c}
		if err := (controller.ClassMove{From: from, To: to, Phase: phase, Since: metav1.Unix(1_800_000_000, 0)}).Write(u); err != nil {
			panic(err)
		}
	}
}

func rollingOut(c map[string]any) {
	c["status"].(map[string]any)["workers"].(map[string]any)["upToDateReplicas"] = int64(0)
}

// result applies the response's patches to what the webhook may change.
func result(t *testing.T, sent map[string]any, r admission.Response) (isPausedNow bool, move *controller.ClassMove) {
	t.Helper()
	b, _ := json.Marshal(sent)
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(b); err != nil {
		t.Fatal(err)
	}
	for _, p := range r.Patches {
		switch p.Path {
		case "/spec/paused":
			_ = unstructured.SetNestedField(u.Object, p.Value, "spec", "paused")
		case "/metadata/annotations/kurnik.run~1class-move":
			ann := u.GetAnnotations()
			ann[controller.AnnotationClassMove], _ = p.Value.(string)
			u.SetAnnotations(ann)
		default:
			t.Errorf("unexpected change %s %s", p.Operation, p.Path)
		}
	}
	m, err := controller.ReadClassMove(u)
	if err != nil {
		t.Fatal(err)
	}
	return isPaused(u), m
}

func TestClassMoveAdmission(t *testing.T) {
	const v3, v4, v5, v6 = "standard-v0.3.1", "standard-v0.4.0", "standard-v0.5.0", "standard-v0.6.0"
	big := kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}
	p := quotaPause(t, big, nil,
		release(v3, "standard", "v1.36.8, v1.36.7", ""),
		release(v4, "standard", "v1.36.8", v3),
		release(v5, "standard", "v1.36.8", v3+", "+v4),
		release(v6, "standard", "v1.36.8", v5),
		release("standard-ha-v0.5.0", "standard-ha", "v1.36.8", v3),
		release("standard-v0.7.0", "standard", "v1.36.8", v6),
		addon(v4), addon(v5), addon(v6))

	const prep, addons = controller.MovePreparing, controller.MoveUpdatingAddons
	for _, tc := range []struct {
		name     string
		old, new map[string]any
		// refused is part of the refusal's message; empty admits.
		refused    string
		wantPaused bool
		wantPhase  controller.ClassMovePhase
		wantFrom   string
	}{
		{name: "a release that takes it", old: running(v3), new: running(v5),
			wantPaused: true, wantPhase: prep, wantFrom: v3},
		{name: "a release that does not", old: running(v3), new: running(v6),
			refused: "cannot move to " + v6 + " directly. Classes that take it: " + v4 + ", " + v5},
		{name: "backwards", old: running(v6), new: running(v5), refused: "Classes that take it: standard-v0.7.0"},
		{name: "from a release nothing takes yet", old: running("standard-v0.7.0"), new: running(v5),
			refused: "no class of this installation takes clusters from standard-v0.7.0"},
		{name: "a release without its add-ons", old: running(v6), new: running("standard-v0.7.0"), refused: "add-ons are not installed"},
		{name: "another family", old: running(v3), new: running("standard-ha-v0.5.0"), refused: "only within its family"},
		{name: "a class that is not there", old: running(v3), new: running("nope"), refused: reasonClassNotFound},
		{name: "with a new version", old: running(v3, onOlder), new: running(v5), refused: "in one edit"},
		{name: "on a version the release dropped", old: running(v3, onOlder),
			new: running(v5, onOlder), refused: "First upgrade the cluster"},
		{name: "paused by its owner", old: running(v3, paused), new: running(v5, paused), refused: "Remove spec.paused"},
		{name: "during a rollout", old: running(v3, rollingOut), new: running(v5, rollingOut), refused: "still being changed"},

		{name: "the user's file applied again does not end the pause", old: running(v5, moving(prep, v5, v3), paused),
			new: running(v5, moving(prep, v5, v3)), wantPaused: true, wantPhase: prep, wantFrom: v3},
		{name: "cancelled", old: running(v5, moving(prep, v5, v3), paused), new: running(v3, moving(prep, v5, v3)),
			wantPaused: true, wantPhase: controller.MoveCancelling, wantFrom: v3},
		{name: "to another release before the switch", old: running(v5, moving(prep, v5, v3), paused),
			new: running(v4, moving(prep, v5, v3), paused), refused: "first set spec.topology.classRef.name back to " + v3},
		{name: "again while it is being cancelled", old: running(v3, moving(controller.MoveCancelling, v5, v3), paused),
			new: running(v5, moving(controller.MoveCancelling, v5, v3), paused), refused: "Try again in a few seconds"},
		{name: "back after the switch", old: running(v5, moving(addons, v5, v3)), new: running(v3, moving(addons, v5, v3)),
			refused: "it cannot go back"},
		{name: "on to a fixed release that takes both", old: running(v4, moving(addons, v4, v3), rollingOut),
			new: running(v5, moving(addons, v4, v3), rollingOut), wantPaused: true, wantPhase: prep, wantFrom: v3 + " " + v4},
		{name: "on to a release that takes only one", old: running(v5, moving(addons, v5, v3)),
			new: running(v6, moving(addons, v5, v3)), refused: "nodes of " + v3},
		{name: "a new version meanwhile", old: running(v3, onOlder, moving(addons, v3, "older")),
			new: running(v3, moving(addons, v3, "older")), refused: "cannot change meanwhile"},
		{name: "an owner's pause after the switch is theirs", old: running(v5, moving(addons, v5, v3), paused),
			new: running(v5, moving(addons, v5, v3)), wantPhase: addons, wantFrom: v3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := handle(t, p, admissionv1.Update, tc.old, tc.new)
			if tc.refused != "" {
				if r.Allowed || !strings.Contains(r.Result.Message, tc.refused) || !strings.HasPrefix(r.Result.Message, "[Class") {
					t.Fatalf("want a refusal with %q, got allowed=%v %v", tc.refused, r.Allowed, r.Result)
				}
				return
			}
			if !r.Allowed {
				t.Fatalf("refused: %s", r.Result.Message)
			}
			pausedNow, m := result(t, tc.new, r)
			if m == nil || pausedNow != tc.wantPaused || m.Phase != tc.wantPhase || strings.Join(m.From, " ") != tc.wantFrom {
				t.Errorf("paused %v, move %+v; want paused %v, phase %s from %s", pausedNow, m, tc.wantPaused, tc.wantPhase, tc.wantFrom)
			}
		})
	}
}

// The state of a move is the platform's: its owner cannot write it to skip a
// step.
func TestClassMoveStateIsProtected(t *testing.T) {
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, nil)
	r := handle(t, p, admissionv1.Update, running("a"), running("a", moving(controller.MoveReplacingWorkers, "a", "b")))
	if r.Allowed || !strings.HasPrefix(r.Result.Message, reasonPlatformField) {
		t.Fatalf("want %s, got allowed=%v %v", reasonPlatformField, r.Allowed, r.Result)
	}
}
