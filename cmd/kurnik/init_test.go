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

import "testing"

func TestSplitImage(t *testing.T) {
	ok := []struct{ ref, repo, name, tag string }{
		{"capmox:v0.9.2-kurnik.1", "docker.io/library", "capmox", "v0.9.2-kurnik.1"},
		{"localhost/capmox:v1", "localhost", "capmox", "v1"},
		{"registry.example.com/team/capmox:v1", "registry.example.com/team", "capmox", "v1"},
		{"registry.example.com:5000/capmox:v1", "registry.example.com:5000", "capmox", "v1"},
	}
	for _, c := range ok {
		repo, name, tag, err := splitImage(c.ref)
		if err != nil || repo != c.repo || name != c.name || tag != c.tag {
			t.Errorf("splitImage(%q) = %q, %q, %q, %v; want %q, %q, %q",
				c.ref, repo, name, tag, err, c.repo, c.name, c.tag)
		}
	}
	for _, ref := range []string{
		"", "capmox", "capmox:", "registry.example.com:5000/capmox",
		"/capmox:v1", "registry.example.com/:v1", "capmox@sha256:abc", "cap mox:v1",
	} {
		if _, _, _, err := splitImage(ref); err == nil {
			t.Errorf("splitImage(%q) succeeded, want an error", ref)
		}
	}
}
