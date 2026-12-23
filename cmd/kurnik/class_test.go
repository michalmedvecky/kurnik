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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/envtest"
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
		name, refuse, before, recorded, finished string
		yes                                      bool
		deleted                                  []string
	}{
		{name: "dry run"},
		{name: "all", yes: true, deleted: []string{"standard-v0.1.0", "standard-v0.3.1"},
			recorded: "standard-v0.1.0 standard-v0.3.1"},
		{name: "again", before: "standard-v0.0.1", yes: true, deleted: []string{"standard-v0.1.0", "standard-v0.3.1"},
			recorded: "standard-v0.0.1 standard-v0.1.0 standard-v0.3.1"},
		{name: "after an interrupted one", before: "standard-v0.4.0", yes: true,
			deleted: []string{"standard-v0.1.0", "standard-v0.3.1"}, finished: "standard-v0.4.0",
			recorded: "standard-v0.1.0 standard-v0.3.1 standard-v0.4.0"},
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
			wantSets := tc.deleted
			if tc.finished != "" {
				wantSets = append([]string{tc.finished}, tc.deleted...)
			}
			if !slices.Equal(classes, tc.deleted) || !slices.Equal(sets, wantSets) {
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
}

// The record against a real API server: init and prune both write it, and an
// apply that changes what the other wrote would be a conflict.
func TestRemovedReleasesRecord(t *testing.T) {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("make test sets KUBEBUILDER_ASSETS")
	}
	env := &envtest.Environment{}
	if _, err := env.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	admin, err := env.AddUser(envtest.User{Name: "admin", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := admin.KubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", file)
	t.Setenv("PATH", assets+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := output("kubectl", "config", "current-context")
	if err != nil {
		t.Fatal(err)
	}
	ctx := strings.TrimSpace(out)
	if err := run("kubectl", flagContext, ctx, "create", "namespace", "kurnik-system"); err != nil {
		t.Fatal(err)
	}
	p := classPrune{kubectl: func(args ...string) (string, error) { return output("kubectl", args...) }}
	recorded := func(want ...string) {
		t.Helper()
		if got, err := p.removed(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("recorded %v, %v; want %v", got, err, want)
		}
	}
	step := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	step(initOptions{}.applyInstallation(ctx, "abcde"))
	recorded()
	// As prune writes it; there are no classes here to remove.
	step(run("kubectl", flagContext, ctx, "-n", "kurnik-system", "patch", "configmap", "kurnik-installation",
		"--type=merge", "-p", `{"data":{"`+removedReleases+`":"standard-v0.1.0"}}`))
	step(initOptions{}.applyInstallation(ctx, "abcde"))
	recorded("standard-v0.1.0")
	step(initOptions{allClassReleases: true}.applyInstallation(ctx, "abcde"))
	recorded()
	step(initOptions{}.applyInstallation(ctx, "abcde"))
	recorded()
}
