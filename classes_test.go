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

package kurnik

import (
	"io/fs"
	"path"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// TestClassesCarryTheirOffer checks that every ClusterClass carries what the
// console and the version check read (console contract C5).
func TestClassesCarryTheirOffer(t *testing.T) {
	found := 0
	err := fs.WalkDir(Manifests, "classes", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".yaml" {
			return err
		}
		f, err := Manifests.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); err != nil {
				break
			}
			if u.GetKind() != "ClusterClass" {
				continue
			}
			found++
			l, a := u.GetLabels(), u.GetAnnotations()
			if l["kurnik.run/class-family"] == "" || !strings.HasPrefix(u.GetName(), l["kurnik.run/class-family"]+"-") {
				t.Errorf("%s: %s has no or a wrong kurnik.run/class-family", p, u.GetName())
			}
			if r := l["kurnik.run/release"]; r == "" || !strings.HasSuffix(u.GetName(), "-"+r) {
				t.Errorf("%s: %s has no or a wrong kurnik.run/release", p, u.GetName())
			}
			if a["kurnik.run/kubernetes-versions"] == "" {
				t.Errorf("%s: %s offers no kurnik.run/kubernetes-versions", p, u.GetName())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no ClusterClass found under classes/")
	}
}
