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
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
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

// fakeCleaner stands in for the Proxmox client of --all.
type fakeCleaner struct {
	ran     *[]string
	objects proxmox.InstallationObjects
	failDel bool
}

func (f fakeCleaner) ListInstallation(_ context.Context, prefix string) (proxmox.InstallationObjects, error) {
	*f.ran = append(*f.ran, "list "+prefix)
	return f.objects, nil
}

func (f fakeCleaner) DeleteInstallation(_ context.Context, o proxmox.InstallationObjects) error {
	*f.ran = append(*f.ran, "delete-installation "+strings.Join(o.List(), ","))
	if f.failDel {
		return errors.New("deleted nothing on Proxmox: pool kurnik-abcde has 1 members")
	}
	return nil
}

const twoEnvironments = `{"items":[
 {"metadata":{"name":"a"},"spec":{"endpoint":{"urls":["https://192.0.2.10:8006/"]}}},
 {"metadata":{"name":"b"},"spec":{"endpoint":{"urls":["https://192.0.2.10:8006"]}}}]}`

func fakeAll(t *testing.T, failDel bool) (*[]string, uninstallOptions) {
	t.Helper()
	ran := fakeUninstall(t, "kurnik\n", map[string]string{
		"clusters.cluster.x-k8s.io": "tenant-a/web\n", "tenants.kurnik.run": "/a\n", "configmap": "abcde",
		"proxmoxenvironments": twoEnvironments, "get deploy": "deployment.apps/kurnik-controller-manager"}, "")
	var urls []string
	orig := uninstallProxmox
	uninstallProxmox = func(ep imageEnv, _, _, prefix string) (installationCleaner, error) {
		urls = append(urls, ep.url+" "+prefix)
		return fakeCleaner{ran: ran, failDel: failDel,
			objects: proxmox.InstallationObjects{Users: []string{"kurnik-abcde-platform@pve"}}}, nil
	}
	t.Cleanup(func() {
		uninstallProxmox = orig
		if len(urls) != 1 || urls[0] != "https://192.0.2.10:8006 kurnik-abcde-" {
			t.Errorf("clients made for %v, want one for the one endpoint", urls)
		}
	})
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("root@pam!kurnik=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ran, uninstallOptions{kindName: "kurnik", yes: true, all: true, tokenFile: token}
}

func TestUninstallAllOrder(t *testing.T) {
	ran, o := fakeAll(t, false)
	if err := o.run(); err != nil {
		t.Fatal(err)
	}
	want := []string{"list kurnik-abcde-", "delete clusters.cluster.x-k8s.io", "delete tenants.kurnik.run",
		"scale deploy/kurnik-controller-manager --replicas=0", "wait --for=delete pod",
		"list kurnik-abcde-", "delete-installation user kurnik-abcde-platform@pve",
		"kind delete cluster --name kurnik"}
	if len(*ran) != len(want) {
		t.Fatalf("ran %q", *ran)
	}
	for i, w := range want {
		if !strings.Contains((*ran)[i], w) {
			t.Errorf("step %d: %q, want %q", i, (*ran)[i], w)
		}
	}
}

func TestUninstallAllWithoutYesOnlyLists(t *testing.T) {
	ran, o := fakeAll(t, false)
	o.yes = false
	if err := o.run(); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 1 || (*ran)[0] != "list kurnik-abcde-" {
		t.Fatalf("ran %q", *ran)
	}
}

func TestUninstallAllKeepsKindWhenProxmoxRefuses(t *testing.T) {
	ran, o := fakeAll(t, true)
	err := o.run()
	if err == nil || !strings.Contains(err.Error(), "run kurnik uninstall --all again") {
		t.Fatalf("err = %v", err)
	}
	for _, r := range *ran {
		if strings.HasPrefix(r, "kind delete") {
			t.Fatalf("deleted the kind cluster after a refusal: %q", *ran)
		}
	}
}

func TestUninstallAllNeedsTokenFile(t *testing.T) {
	if err := runUninstall([]string{"--all", "--yes"}); err == nil || !strings.Contains(err.Error(), "--token-file") {
		t.Fatalf("err = %v", err)
	}
	if err := runUninstall([]string{"--token-file", "x"}); err == nil || !strings.Contains(err.Error(), "only with --all") {
		t.Fatalf("err = %v", err)
	}
}
