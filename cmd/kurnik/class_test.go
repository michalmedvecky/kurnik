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
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestClassReleases(t *testing.T) {
	r, err := classReleases()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"standard", "hosted"} {
		if n := r[family]; len(n) < 2 || n[0] != family+"-v0.1.0" {
			t.Errorf("%s: %v", family, n)
		}
	}
	all := slices.Concat(r["standard"], r["hosted"])
	for _, n := range all {
		if parts, err := templatesOf(n); err != nil || len(parts) < 3 {
			t.Errorf("%s: %v, %v", n, parts, err)
		}
	}
	parts, _ := templatesOf("standard-v0.6.0")
	want := "KubeadmControlPlaneTemplate.v1beta2.controlplane.cluster.x-k8s.io/standard-v0.6.0-control-plane"
	if !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
}

const someClusters = `{"items":[
 {"metadata":{"name":"web","namespace":"tenant-a","labels":{"kurnik.run/addon-set":"standard-v0.2.0"}},
  "spec":{"topology":{"classRef":{"name":"standard-v0.2.0"}}}},
 {"metadata":{"name":"mover","namespace":"tenant-a","labels":{"kurnik.run/addon-set":"standard-v0.5.0"},
   "annotations":{"kurnik.run/class-move":
    "{\"from\":[\"standard-v0.3.0\"],\"to\":\"standard-v0.5.0\",\"phase\":\"ReplacingWorkers\"}"}},
  "spec":{"topology":{"classRef":{"name":"standard-v0.5.0"}}}},
 {"metadata":{"name":"bare","namespace":"other"},"spec":{}}]}`

func TestClassPrune(t *testing.T) {
	const have = "standard-v0.1.0 standard-v0.2.0 standard-v0.3.0 standard-v0.3.1 " +
		"standard-v0.5.0 standard-v0.6.0 standard-v0.99.0"
	for _, tc := range []struct {
		name, refuse, before, recorded string
		yes                            bool
		deleted                        []string
	}{
		{name: "dry run"},
		{name: "all", yes: true, deleted: []string{"standard-v0.1.0", "standard-v0.3.1"},
			recorded: "standard-v0.1.0 standard-v0.3.1"},
		{name: "again", before: "standard-v0.0.1", yes: true, deleted: []string{"standard-v0.1.0", "standard-v0.3.1"},
			recorded: "standard-v0.0.1 standard-v0.1.0 standard-v0.3.1"},
		{name: "a cluster made meanwhile", refuse: "standard-v0.1.0", yes: true,
			deleted: []string{"standard-v0.3.1"}, recorded: "standard-v0.3.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var classes, sets []string
			patch := ""
			p := classPrune{yes: tc.yes, kubectl: func(args ...string) (string, error) {
				line := strings.Join(args, " ")
				switch {
				case strings.Contains(line, "get clusterclasses"):
					return have, nil
				case strings.Contains(line, "get clusters."):
					return someClusters, nil
				case strings.Contains(line, "get configmap"):
					return tc.before, nil
				case strings.Contains(line, "patch configmap"):
					patch = args[len(args)-1]
				case strings.Contains(line, "delete clusterclass "):
					if n := args[4]; n == tc.refuse {
						return "", errors.New("in use")
					}
					classes = append(classes, args[4])
				case strings.Contains(line, "delete helmchartproxies -A"):
					sets = append(sets, strings.TrimPrefix(args[len(args)-1], "kurnik.run/addon-set="))
				case strings.Contains(line, "delete"):
				default:
					t.Errorf("unexpected kubectl %s", line)
				}
				return "", nil
			}}
			if err := p.run(); (err != nil) != (tc.refuse != "") {
				t.Fatal(err)
			}
			if !slices.Equal(classes, tc.deleted) || !slices.Equal(sets, tc.deleted) {
				t.Errorf("deleted %v and the add-on sets %v, want %v", classes, sets, tc.deleted)
			}
			want := ""
			if tc.recorded != "" {
				want = `{"data":{"removedClassReleases":"` + tc.recorded + `"}}`
			}
			if patch != want {
				t.Errorf("recorded %s, want %s", patch, want)
			}
		})
	}
}

func TestInstallationKeepsRemovedReleases(t *testing.T) {
	prev := map[string]string{removedReleases: "standard-v0.1.0"}
	b, err := initOptions{}.installationObjects("abcde", prev)
	if err != nil || !strings.Contains(string(b), removedReleases+": standard-v0.1.0") {
		t.Errorf("%v\n%s", err, b)
	}
	b, err = initOptions{allClassReleases: true}.installationObjects("abcde", prev)
	if err != nil || !strings.Contains(string(b), removedReleases+`: ""`) {
		t.Errorf("%v\n%s", err, b)
	}
}
