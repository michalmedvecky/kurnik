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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func class(name, versions string) *unstructured.Unstructured {
	cc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "ClusterClass",
		"metadata": map[string]any{"name": name, "namespace": ClassNamespace},
	}}
	if versions != "" {
		cc.SetAnnotations(map[string]string{AnnotationKubeVersions: versions})
	}
	return cc
}

// versioned is sized(workers) on a class and version; granted (with the
// reservation of one worker) unless it is created.
func versioned(className, version string, workers int64, created bool) map[string]any {
	reserved := reservation(1)
	if created {
		reserved = ""
	}
	c := sized("web", workers, reserved)
	topo := c["spec"].(map[string]any)["topology"].(map[string]any)
	topo["version"] = version
	topo["classRef"] = map[string]any{"name": className, "namespace": ClassNamespace}
	return c
}

func TestVersionCheck(t *testing.T) {
	big := kurnikv1.Quota{VCPUs: 1000, MemoryGiB: 1000, DiskGiB: 10000, Clusters: 10}
	p := quotaPause(t, big, nil, class("standard-v0.2.0", "v1.36.8, v1.36.7"), class("open", ""))

	cases := []struct {
		name   string
		op     admissionv1.Operation
		old    map[string]any
		new    map[string]any
		reason string
	}{
		{"offered on create", admissionv1.Create, nil, versioned("standard-v0.2.0", "v1.36.7", 1, true), ""},
		{"offered without v", admissionv1.Create, nil, versioned("standard-v0.2.0", "1.36.8", 1, true), ""},
		{"not offered on create", admissionv1.Create, nil, versioned("standard-v0.2.0", "v1.35.0", 1, true), reasonUnsupportedVersion},
		{"missing class", admissionv1.Create, nil, versioned("nope", "v1.36.8", 1, true), reasonClassNotFound},
		{"class without list", admissionv1.Create, nil, versioned("open", "v1.20.0", 1, true), ""},
		{"upgrade to offered", admissionv1.Update, versioned("standard-v0.2.0", "v1.36.7", 1, false),
			versioned("standard-v0.2.0", "v1.36.8", 1, false), ""},
		{"upgrade to dropped", admissionv1.Update, versioned("standard-v0.2.0", "v1.36.7", 1, false),
			versioned("standard-v0.2.0", "v1.37.0", 1, false), reasonUnsupportedVersion},
		{"scale on a dropped version", admissionv1.Update, versioned("standard-v0.2.0", "v1.35.0", 1, false),
			versioned("standard-v0.2.0", "v1.35.0", 2, false), ""},
		// Before the grant a cluster may still pick another class.
		{"class and version change together", admissionv1.Update, versioned("open", "v1.35.0", 1, true),
			versioned("standard-v0.2.0", "v1.36.8", 1, true), ""},
		{"class change keeps a dropped version", admissionv1.Update, versioned("open", "v1.35.0", 1, true),
			versioned("standard-v0.2.0", "v1.35.0", 1, true), reasonUnsupportedVersion},
		// A granted cluster keeps its class (decision 0033).
		{"granted cluster moves class", admissionv1.Update, versioned("open", "v1.36.8", 1, false),
			versioned("standard-v0.2.0", "v1.36.8", 1, false), reasonClassChange},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := handle(t, p, c.op, c.old, c.new)
			if c.reason == "" {
				if !r.Allowed {
					t.Fatalf("refused: %s", r.Result.Message)
				}
				return
			}
			if r.Allowed || !strings.HasPrefix(r.Result.Message, c.reason) {
				t.Fatalf("want %s, got allowed=%v %v", c.reason, r.Allowed, r.Result)
			}
		})
	}
}

func TestVersionCheckFailsClosed(t *testing.T) {
	r := handle(t, ClusterPause{Reader: failingReader{}}, admissionv1.Create, nil, versioned("standard-v0.2.0", "v1.36.7", 1, true))
	if r.Allowed || r.Result.Code != 500 {
		t.Fatalf("a failed read was not an error: %v", r.Result)
	}
}

type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("unreachable")
}
