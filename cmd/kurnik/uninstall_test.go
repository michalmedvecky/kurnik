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
	"os/exec"
	"strings"
	"testing"
)

// fakeUninstall stands in for kind and kubectl and records what was run.
func fakeUninstall(t *testing.T, kinds string, out map[string]string, failRun string) *[]string {
	t.Helper()
	var ran []string
	uninstallOutput = func(name string, args ...string) (string, error) {
		line := name + " " + strings.Join(args, " ")
		if name == "kind" {
			return kinds, nil
		}
		for k, v := range out {
			if strings.Contains(line, k) {
				if v == "no-crd" {
					return "", &exec.ExitError{Stderr: []byte(`error: the server doesn't have a resource type "` + k + `"`)}
				}
				return v, nil
			}
		}
		return "", nil
	}
	uninstallRun = func(name string, args ...string) error {
		line := name + " " + strings.Join(args, " ")
		ran = append(ran, line)
		if failRun != "" && strings.Contains(line, failRun) {
			return errors.New("timed out")
		}
		return nil
	}
	t.Cleanup(func() { uninstallRun, uninstallOutput = run, output })
	return &ran
}

func TestUninstallWithoutYesDeletesNothing(t *testing.T) {
	ran := fakeUninstall(t, "kurnik\n", map[string]string{
		"clusters.cluster.x-k8s.io": "tenant-a/web\n", "tenants.kurnik.run": "/a\n"}, "")
	if err := (uninstallOptions{kindName: "kurnik"}).run(); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Fatalf("ran without --yes: %v", *ran)
	}
}

func TestUninstallOrder(t *testing.T) {
	ran := fakeUninstall(t, "kurnik\n", map[string]string{
		"clusters.cluster.x-k8s.io": "tenant-a/web\n", "tenants.kurnik.run": "/a\n", "configmap": "abcde"}, "")
	if err := (uninstallOptions{kindName: "kurnik", yes: true}).run(); err != nil {
		t.Fatal(err)
	}
	want := []string{"delete clusters.cluster.x-k8s.io", "delete tenants.kurnik.run", "kind delete cluster --name kurnik"}
	if len(*ran) != len(want) {
		t.Fatalf("ran %v", *ran)
	}
	for i, w := range want {
		if !strings.Contains((*ran)[i], w) {
			t.Errorf("step %d: %q, want %q", i, (*ran)[i], w)
		}
	}
}

func TestUninstallStopsBeforeKind(t *testing.T) {
	ran := fakeUninstall(t, "kurnik\n", map[string]string{
		"clusters.cluster.x-k8s.io": "tenant-a/web\n", "tenants.kurnik.run": "/a\n"}, "delete clusters")
	err := (uninstallOptions{kindName: "kurnik", yes: true}).run()
	if err == nil || !strings.Contains(err.Error(), "describe clusters") {
		t.Fatalf("err = %v", err)
	}
	if len(*ran) != 1 {
		t.Fatalf("went on after a failure: %v", *ran)
	}
}

func TestUninstallInterruptedInit(t *testing.T) {
	ran := fakeUninstall(t, "kurnik\n", map[string]string{
		"clusters.cluster.x-k8s.io": "no-crd", "tenants.kurnik.run": "no-crd"}, "")
	if err := (uninstallOptions{kindName: "kurnik", yes: true}).run(); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 1 || !strings.HasPrefix((*ran)[0], "kind delete") {
		t.Fatalf("ran %v", *ran)
	}
}

func TestUninstallNoKindCluster(t *testing.T) {
	fakeUninstall(t, "other\n", nil, "")
	if err := (uninstallOptions{kindName: "kurnik", yes: true}).run(); err == nil {
		t.Fatal("uninstalled a missing cluster")
	}
}
