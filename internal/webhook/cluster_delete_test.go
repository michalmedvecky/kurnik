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
	"errors"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestClusterDelete(t *testing.T) {
	const agree = "kubectl -n tenant-a annotate cluster web kurnik.run/allow-delete-with-retained-volumes=true"
	for name, c := range map[string]struct {
		disks       []string
		err         error
		annotations map[string]string
		deleting    bool
		asks        bool
		want        []string // parts of the refusal; none: allowed
	}{
		"nothing to keep":     {asks: true},
		"a volume to keep":    {disks: []string{"vm-1-pvc-a"}, asks: true, want: []string{"[RetainedVolumes]", "has 1 volumes", "(vm-1-pvc-a)", agree}},
		"many volumes":        {disks: []string{"a", "b", "c", "d", "e", "f", "g"}, asks: true, want: []string{"(a, b, c, d, e and 2 more)"}},
		"no answer":           {err: errors.New("no route"), asks: true, want: []string{"[VolumesUnknown]", "no route", agree}},
		"agreed":              {disks: []string{"a"}, annotations: map[string]string{"kurnik.run/allow-delete-with-retained-volumes": "true"}},
		"agreed to nothing":   {disks: []string{"a"}, asks: true, annotations: map[string]string{"kurnik.run/allow-delete-with-retained-volumes": "false"}, want: []string{"[RetainedVolumes]"}},
		"moved by clusterctl": {disks: []string{"a"}, annotations: map[string]string{annotationDeleteForMove: ""}},
		"already deleting":    {disks: []string{"a"}, deleting: true},
	} {
		t.Run(name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: sized("web", 1, reservation(1))}
			u.SetNamespace("tenant-a")
			u.SetAnnotations(c.annotations)
			if c.deleting {
				now := metav1.Now()
				u.SetDeletionTimestamp(&now)
			}
			asked := false
			d := ClusterDelete{Retained: func(ctx context.Context, _ client.Reader, _ *unstructured.Unstructured) ([]string, error) {
				asked = true
				if _, bounded := ctx.Deadline(); !bounded {
					t.Error("the question to the cluster has no time limit")
				}
				return c.disks, c.err
			}}
			r := d.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Delete, OldObject: runtime.RawExtension{Raw: mustJSON(t, u.Object)}}})
			if r.Allowed != (len(c.want) == 0) || asked != c.asks {
				t.Fatalf("allowed %v, asked %v: %v", r.Allowed, asked, r.Result)
			}
			for _, w := range c.want {
				if !strings.Contains(r.Result.Message, w) {
					t.Errorf("refusal %q does not say %q", r.Result.Message, w)
				}
			}
		})
	}
}
