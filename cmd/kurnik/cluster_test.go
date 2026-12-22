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

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const refusal = `Error from server (Forbidden): admission webhook "cluster-pause.kurnik.run" denied the request: ` +
	`[EtcdRestore] Cluster "web" `

func TestClusterRestore(t *testing.T) {
	const snapshot, confirm = controller.AnnotationRestoreSnapshot, controller.AnnotationRestoreConfirm
	for _, tc := range []struct {
		name, typed string
		yes         bool
		before      map[string]string
		refusal     string
		end         metav1.Condition
		wantErr     string
		wantOut     []string
		wantStarted bool
	}{
		{name: "confirmed", typed: "web\n", wantStarted: true,
			end:     metav1.Condition{Status: metav1.ConditionTrue, Message: "The cluster went back."},
			wantOut: []string{"All that was made is lost.\n", "Type the cluster's name", "step one", "The cluster went back."}},
		{name: "--yes, and the last restore's annotation is there", yes: true,
			before: map[string]string{snapshot: "s1"}, wantStarted: true,
			end: metav1.Condition{Status: metav1.ConditionTrue, Message: "The cluster went back."}},
		{name: "another name", typed: "prod\n", wantErr: "nothing was changed"},
		{name: "nothing typed", wantErr: "nothing was changed"},
		{name: "called off", yes: true, wantStarted: true,
			end:     metav1.Condition{Status: metav1.ConditionFalse, Message: "is as it was"},
			wantErr: "is as it was"},
		{name: "not possible", yes: true, refusal: "runs class old. Move it first.", wantErr: "Move it first"},
		{name: "under way", yes: true,
			before:  map[string]string{controller.AnnotationEtcdRestore: `{"phase":"PreparingSnapshot"}`},
			wantErr: "being restored already"},
		{name: "in the place of another", yes: true, wantStarted: true,
			before: map[string]string{snapshot: "s1", controller.AnnotationEtcdRestore: `{"phase":"CompletingControlPlane"}`},
			end:    metav1.Condition{Status: metav1.ConditionTrue, Message: "The cluster went back."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ann, started, reads := tc.before, false, 0
			if ann == nil {
				ann = map[string]string{}
			}
			var out bytes.Buffer
			r := clusterRestore{name: "web", namespace: "tenant-a", snapshot: "s1", yes: tc.yes, wait: true,
				in: strings.NewReader(tc.typed), out: &out}
			r.kubectl = func(args ...string) (string, error) {
				if strings.Join(args[:2], " ") != "-n tenant-a" {
					t.Errorf("kubectl %v", args)
				}
				switch {
				case args[2] == "get":
					s := clusterState{}
					s.Metadata.Annotations = ann
					if started {
						reads++
						c := metav1.Condition{Status: metav1.ConditionUnknown, Message: "step one"}
						if reads > 2 {
							delete(ann, controller.AnnotationEtcdRestore)
							c = tc.end
						}
						c.Type = controller.ConditionEtcdRestore
						s.Status.Conditions = []metav1.Condition{c}
					}
					b, _ := json.Marshal(s)
					return string(b), nil
				case slices.Contains(args, snapshot+"-"):
					delete(ann, snapshot)
					return "", nil
				case ann[snapshot] == "s1":
					t.Error("the annotation was not taken off first")
					return "", nil
				case !slices.Contains(args, confirm+"=s1"):
					if !slices.Contains(args, "--dry-run=server") {
						t.Errorf("not a dry run: %v", args)
					}
					if tc.refusal != "" {
						return refusal + tc.refusal, errors.New("exit status 1")
					}
					return refusal + "would go back. All that was made is lost. To confirm, set annotation x.",
						errors.New("exit status 1")
				}
				started = true
				ann[snapshot], ann[controller.AnnotationEtcdRestore] = "s1", "{}"
				return "", nil
			}
			err := r.run()
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("error %v, want %q", err, tc.wantErr)
			}
			if started != tc.wantStarted {
				t.Errorf("started %v, want %v", started, tc.wantStarted)
			}
			for _, w := range tc.wantOut {
				if !strings.Contains(out.String(), w) {
					t.Errorf("the output lacks %q:\n%s", w, out.String())
				}
			}
		})
	}
}
