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
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

func TestRestoreAdmission(t *testing.T) {
	const old, withHook = "standard-v0.4.0", "standard-v0.5.0"
	taken := time.Now().Add(-14*time.Hour - 20*time.Minute)
	snapshot := func(name, uid, version string) *kurnikv1.EtcdSnapshot {
		return &kurnikv1.EtcdSnapshot{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: name},
			Spec: kurnikv1.EtcdSnapshotSpec{ClusterName: "web", ClusterUID: uid, Time: metav1.NewTime(taken), KubernetesVersion: version}}
	}
	machine := func(name string, created time.Time, labels map[string]string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Machine"}}
		u.SetNamespace("tenant-a")
		u.SetName(name)
		u.SetCreationTimestamp(metav1.NewTime(created))
		labels[labelClusterName] = "web"
		u.SetLabels(labels)
		return u
	}
	hook := release(withHook, "standard", "v1.36.8, v1.36.7", old)
	ann := hook.GetAnnotations()
	ann[controller.AnnotationClassRestores] = "true"
	hook.SetAnnotations(ann)
	p := quotaPause(t, kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}, nil,
		release(old, "standard", "v1.36.8", ""), hook, addon(withHook),
		snapshot("good", "web-uid", "v1.36.7"), snapshot("minor-before", "web-uid", "v1.35.9"), snapshot("old", "web-uid", "v1.34.1"),
		snapshot("other", "another-uid", "v1.36.7"),
		machine("web-young", time.Now(), map[string]string{}), machine("web-aged", taken.Add(-time.Hour), map[string]string{}),
		machine("web-cp", time.Now(), map[string]string{"cluster.x-k8s.io/control-plane": ""}))

	begun := time.Now().Add(-time.Hour)
	annotate := func(k, v string) edit {
		return func(c map[string]any) {
			u := &unstructured.Unstructured{Object: c}
			ann := u.GetAnnotations()
			ann[k] = v
			u.SetAnnotations(ann)
		}
	}
	want := func(s string) edit { return annotate(controller.AnnotationRestoreSnapshot, s) }
	confirm := func(s string) edit { return annotate(controller.AnnotationRestoreConfirm, s) }
	at := func(phase controller.EtcdRestorePhase) edit {
		return func(c map[string]any) {
			want("good")(c)
			if err := (controller.EtcdRestore{Snapshot: "good", Phase: phase, Started: metav1.NewTime(begun), Since: metav1.Unix(1_800_000_000, 0)}).Write(
				&unstructured.Unstructured{Object: c}); err != nil {
				t.Fatal(err)
			}
		}
	}
	web := func(class string, edits ...edit) map[string]any {
		c := running(class, edits...)
		(&unstructured.Unstructured{Object: c}).SetUID(types.UID("web-uid"))
		return c
	}
	backups := func(reason string) edit {
		return func(c map[string]any) {
			c["status"] = map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}, "conditions": []any{
				map[string]any{"type": controller.ConditionEtcdBackup, "status": "True", "reason": reason, "message": "m",
					"lastTransitionTime": "2026-12-22T10:00:00Z"}}}
		}
	}
	hosted := func(c map[string]any) {
		_ = unstructured.SetNestedField(c, "KamajiControlPlane", "spec", "controlPlaneRef", "kind")
	}
	stored := backups(controller.ReasonBackupStored)
	for _, tc := range []struct {
		name     string
		old, new map[string]any
		refused  []string
		starts   bool
		again    bool
		noCopy   bool
	}{
		{name: "confirmed", old: web(withHook, stored), new: web(withHook, stored, want("good"), confirm("good")), starts: true},
		{name: "confirmed without a copy", old: web(withHook, backups(controller.ReasonBackupQuota)),
			new: web(withHook, want("good"), confirm("good")), starts: true, noCopy: true},
		{name: "not confirmed, and there will be a copy", old: web(withHook, stored), new: web(withHook, stored, want("good")),
			refused: []string{"kurnik first takes a snapshot"}},
		{name: "not confirmed, and the quota is full", old: web(withHook, backups(controller.ReasonBackupQuota)),
			new: web(withHook, want("good")), refused: []string{"NOT saved first, because the tenant's quota"}},
		{name: "a confirmation alone", old: web(withHook), new: web(withHook, confirm("good"))},
		{name: "of the minor version before", noCopy: true, old: web(withHook), new: web(withHook, want("minor-before"), confirm("minor-before")), starts: true},
		{name: "not confirmed", old: web(withHook), new: web(withHook, want("good")), refused: []string{
			taken.UTC().Format("2006-01-02 15:04"), "14 h 20 min ago", "replaces them: web-young.", "All that was made or changed",
			"rights and Secrets", controller.AnnotationRestoreConfirm + " to good"}},
		{name: "another one confirmed", old: web(withHook, confirm("old")), new: web(withHook, want("good"), confirm("old")),
			refused: []string{"To confirm"}},
		{name: "confirmed long before", old: web(withHook, confirm("good")), new: web(withHook, want("good"), confirm("good")),
			refused: []string{"To confirm"}},
		{name: "the same file again", old: web(withHook, want("good")), new: web(withHook, want("good"), confirm("good"))},
		{name: "the confirmation again during a restore", old: web(withHook, at(controller.RestoreStarting)),
			new: web(withHook, at(controller.RestoreStarting), confirm("good"))},
		{name: "the annotation removed", old: web(withHook, want("good")), new: web(withHook)},
		{name: "no such snapshot", old: web(withHook), new: web(withHook, want("nope"), confirm("nope")),
			refused: []string{`no snapshot "nope"`, "Its last snapshots: old, minor-before, good."}},
		{name: "of another cluster", old: web(withHook), new: web(withHook, want("other"), confirm("other")),
			refused: []string{"only from its own snapshots"}},
		{name: "of an old Kubernetes", old: web(withHook), new: web(withHook, want("old"), confirm("old")), refused: []string{"v1.34.1"}},
		{name: "on a class without the hook", old: web(old), new: web(old, want("good"), confirm("good")),
			refused: []string{"newer class release first"}},
		{name: "with a hosted control plane", old: web(withHook, hosted), new: web(withHook, hosted, want("good"), confirm("good")),
			refused: []string{"has a hosted control plane"}},
		{name: "together with a move", old: web(old), new: web(withHook, want("good"), confirm("good")), refused: []string{"in the same edit"}},
		{name: "during a move", old: web(withHook, moving(controller.MoveUpdatingAddons, withHook, old)),
			new:     web(withHook, moving(controller.MoveUpdatingAddons, withHook, old), want("good"), confirm("good")),
			refused: []string{"is moving to class"}},
		{name: "paused", old: web(withHook, paused), new: web(withHook, paused, want("good"), confirm("good")), refused: []string{"spec.paused"}},

		{name: "cancelled", old: web(withHook, at(controller.RestorePreparing)),
			new: web(withHook, at(controller.RestorePreparing), func(c map[string]any) {
				u := &unstructured.Unstructured{Object: c}
				ann := u.GetAnnotations()
				delete(ann, controller.AnnotationRestoreSnapshot)
				u.SetAnnotations(ann)
			})},
		{name: "cancelled too late", old: web(withHook, at(controller.RestoreRemoving)),
			new: web(withHook, at(controller.RestoreRemoving), want(""))},
		{name: "again, not confirmed", old: web(withHook, at(controller.RestoreCompleting), want("")),
			new: web(withHook, at(controller.RestoreCompleting)), refused: []string{"NOT saved first, because a restore is under way"}},
		{name: "again", old: web(withHook, at(controller.RestoreCompleting), want("")),
			new: web(withHook, at(controller.RestoreCompleting), confirm("good")), starts: true, again: true},
		{name: "another one in its place", old: web(withHook, at(controller.RestoreStarting)),
			new:    web(withHook, at(controller.RestoreStarting), want("minor-before"), confirm("minor-before")),
			starts: true, again: true},
		{name: "again while it is taken back", old: web(withHook, at(controller.RestorePreparing), want("")),
			new: web(withHook, at(controller.RestorePreparing), confirm("good")), refused: []string{"Try again in a few seconds"}},
		{name: "another one meanwhile", old: web(withHook, at(controller.RestoreSaving)),
			new: web(withHook, at(controller.RestoreSaving), want("minor-before"), confirm("minor-before")), refused: []string{"to cancel that"}},
		{name: "a new version meanwhile", old: web(withHook, onOlder, at(controller.RestoreStarting)),
			new: web(withHook, at(controller.RestoreStarting)), refused: []string{"cannot change meanwhile"}},
		{name: "a schedule meanwhile", old: web(withHook, at(controller.RestoreStarting)),
			new: web(withHook, at(controller.RestoreStarting), annotate(controller.AnnotationBackupKeep, "5"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := handle(t, p, admissionv1.Update, tc.old, tc.new)
			if len(tc.refused) > 0 {
				for _, s := range tc.refused {
					if r.Allowed || !strings.Contains(r.Result.Message, s) || !strings.HasPrefix(r.Result.Message, reasonEtcdRestore) {
						t.Errorf("want a refusal with %q, got allowed=%v %v", s, r.Allowed, r.Result)
					}
				}
				return
			}
			if !r.Allowed {
				t.Fatalf("refused: %s", r.Result.Message)
			}
			var state *controller.EtcdRestore
			confirmGone := false
			for _, patch := range r.Patches {
				switch patch.Path {
				case "/metadata/annotations/kurnik.run~1etcd-restore-state":
					state = &controller.EtcdRestore{}
					if err := json.Unmarshal([]byte(patch.Value.(string)), state); err != nil {
						t.Fatal(err)
					}
				case "/metadata/annotations/kurnik.run~1etcd-restore-confirm":
					confirmGone = patch.Operation == "remove"
				default:
					t.Errorf("unexpected change %s %s", patch.Operation, patch.Path)
				}
			}
			_, given := (&unstructured.Unstructured{Object: tc.new}).GetAnnotations()[controller.AnnotationRestoreConfirm]
			if (state != nil) != tc.starts || confirmGone != given {
				t.Fatalf("restore %+v, confirmation taken off: %v; want it started: %v", state, confirmGone, tc.starts)
			}
			if (len(r.Warnings) > 0) != (tc.name == "cancelled too late") {
				t.Errorf("warnings %v", r.Warnings)
			}
			if state == nil {
				return
			}
			phase, started := controller.RestoreSaving, time.Now()
			if tc.again {
				phase, started = controller.RestorePreparing, begun
			}
			if state.Phase != phase || state.Started.Sub(started).Abs() > time.Minute || state.Time.Unix() != taken.Unix() ||
				state.Again != tc.again || (state.Replaced != nil) != (tc.name == "again") || state.WithoutCopy != tc.noCopy {
				t.Errorf("state %+v", state)
			}
		})
	}

	r := handle(t, p, admissionv1.Update, web(withHook), web(withHook, at(controller.RestoreStarting)))
	if r.Allowed || !strings.HasPrefix(r.Result.Message, reasonPlatformField) {
		t.Errorf("an owner writes the state: allowed=%v %v", r.Allowed, r.Result)
	}
	for _, k := range []string{controller.AnnotationRestoreSnapshot, controller.AnnotationRestoreConfirm} {
		fresh := cluster(map[string]string{k: "good"}, false)
		if r := handle(t, p, admissionv1.Create, nil, fresh); r.Allowed || !strings.Contains(r.Result.Message, "is new and cannot be restored") {
			t.Errorf("a new cluster with %s: allowed=%v %v", k, r.Allowed, r.Result)
		}
	}
}
