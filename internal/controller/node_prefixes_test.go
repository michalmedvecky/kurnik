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

package controller

import (
	"slices"
	"testing"
)

func TestNodePrefixes(t *testing.T) {
	got, err := nodePrefixes([]string{"192.0.2.20-192.0.2.23", "192.0.2.64/30", "192.0.2.100"}, "192.0.2.21", "198.51.100.7")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.20/32", "192.0.2.22/31", "192.0.2.64/30", "192.0.2.100/32"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := nodePrefixes([]string{"192.0.2.30-192.0.2.20"}); err == nil {
		t.Error("a reversed range was taken")
	}
}
