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
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// routed is versioned() with the variable nativeRouting set to native, or
// left out when native is nil.
func routed(native any, created bool) map[string]any {
	c := versioned("open", "v1.36.8", 1, created)
	if native != nil {
		topo := c["spec"].(map[string]any)["topology"].(map[string]any)
		topo["variables"] = []any{map[string]any{"name": controller.VariableNativeRouting, "value": native}}
	}
	return c
}

func TestRoutingCheck(t *testing.T) {
	big := kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}
	cases := []struct {
		name    string
		allowed bool
		op      admissionv1.Operation
		old     map[string]any
		new     map[string]any
		refused bool
	}{
		{"tunnel on create", false, admissionv1.Create, nil, routed(nil, true), false},
		{"explicit tunnel on create", false, admissionv1.Create, nil, routed(false, true), false},
		{"native on create", false, admissionv1.Create, nil, routed(true, true), true},
		{"native on create, allowed", true, admissionv1.Create, nil, routed(true, true), false},
		{"switch to native", false, admissionv1.Update, routed(nil, false), routed(true, false), true},
		{"switch to native, allowed", true, admissionv1.Update, routed(nil, false), routed(true, false), false},
		{"native stays native", false, admissionv1.Update, routed(true, false), routed(true, false), false},
		{"native back to tunnel", false, admissionv1.Update, routed(true, false), routed(false, false), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := quotaPause(t, big, nil, class("open", ""))
			if c.allowed {
				cl := p.Reader.(client.Client)
				var tn kurnikv1.Tenant
				if err := cl.Get(context.Background(), client.ObjectKey{Name: "a"}, &tn); err != nil {
					t.Fatal(err)
				}
				tn.Annotations = map[string]string{controller.AnnotationAllowNativeRouting: "true"}
				if err := cl.Update(context.Background(), &tn); err != nil {
					t.Fatal(err)
				}
			}
			r := handle(t, p, c.op, c.old, c.new)
			if !c.refused {
				if !r.Allowed {
					t.Fatalf("refused: %s", r.Result.Message)
				}
				return
			}
			if r.Allowed || !strings.HasPrefix(r.Result.Message, reasonNativeRoutingNotAllowed) ||
				!strings.Contains(r.Result.Message, controller.AnnotationAllowNativeRouting) {
				t.Fatalf("want %s naming the annotation, got allowed=%v %v", reasonNativeRoutingNotAllowed, r.Allowed, r.Result)
			}
		})
	}
}
