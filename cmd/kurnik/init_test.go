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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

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

func TestClusterctlConfig(t *testing.T) {
	read := func(capmox string) map[string]map[string]string {
		t.Helper()
		f, err := clusterctlConfig(capmox)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(f) }()
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct{ Images map[string]map[string]string }
		if err := yaml.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		return c.Images
	}
	versions := strings.Join(providers, " ")
	images := read("")
	if len(images) != len(providers)/2 {
		t.Errorf("%d images for the providers %s", len(images), versions)
	}
	for component, i := range images {
		// The image is that of the version clusterctl installs: the
		// component's name without the provider's type, and its version.
		version, digest, _ := strings.Cut(i["tag"], "@")
		provider := component
		for _, kind := range []string{"bootstrap-", "control-plane-", "infrastructure-", "ipam-", "addon-"} {
			provider = strings.TrimPrefix(provider, kind)
		}
		if len(digest) != len("sha256:")+64 || !strings.Contains(versions, " "+provider+":"+version) {
			t.Errorf("%s: %v", component, i)
		}
	}
	i := read("localhost/capmox:v1")[imageCAPMOX]
	if i["repository"] != "localhost" || i["name"] != "capmox" || i["tag"] != "v1" {
		t.Errorf("--capmox-image became %v", i)
	}
}

func TestSameImage(t *testing.T) {
	if !sameImage("docker.io/library/capmox:v1", "capmox:v1") {
		t.Error("a local image and the name kind gives it differ")
	}
	if sameImage("capmox:v1", "capmox:v2") || sameImage("", "capmox:v1") {
		t.Error("different images are the same")
	}
}

func TestOIDCOptions(t *testing.T) {
	if d, err := (oidcOptions{}).data(); err != nil || len(d) != 0 {
		t.Fatalf("no provider: %v %v", d, err)
	}
	d, err := oidcOptions{issuerURL: "https://idp.example", clientID: "kubernetes", groupsClaim: "roles"}.data()
	if err != nil || d["oidcIssuerURL"] != "https://idp.example" || d["oidcGroupsClaim"] != "roles" ||
		d["oidcUsernameClaim"] != "" {
		t.Fatalf("data = %v, %v", d, err)
	}
	d, err = oidcOptions{issuerURL: "https://idp.example", clientID: "k", maxTokenLifetime: time.Hour}.data()
	if err != nil || d["oidcMaxTokenLifetimeMinutes"] != "60" {
		t.Errorf("a limit of an hour: %v %v", d, err)
	}
	for _, bad := range []oidcOptions{
		{maxTokenLifetime: time.Hour},
		{issuerURL: "https://idp.example", clientID: "k", maxTokenLifetime: 25 * time.Hour},
		{issuerURL: "https://idp.example", clientID: "k", maxTokenLifetime: 4 * time.Minute},
		{issuerURL: "https://idp.example", clientID: "k", maxTokenLifetime: 90 * time.Second},
		{issuerURL: "http://idp.example", clientID: "k"},
		{issuerURL: "https://idp.example"},
		{groupsClaim: "roles"},
		{issuerURL: "https://idp.example", clientID: "k", caFile: "/nonexistent"},
	} {
		if _, err := bad.data(); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// fakeKubectl puts a kubectl on PATH that fails with message its first
// failures calls and then succeeds; it returns the file counting the calls.
func fakeKubectl(t *testing.T, failures int, message string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho x >> " + calls + "\n" +
		"if [ $(wc -l < " + calls + ") -le " + strconv.Itoa(failures) + " ]; then echo '" + message + "' >&2; exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func countCalls(t *testing.T, calls string) int {
	t.Helper()
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func TestKubectlUntilWebhooksAnswer(t *testing.T) {
	wait, retry := webhookWait, webhookRetry
	t.Cleanup(func() { webhookWait, webhookRetry = wait, retry })
	webhookWait, webhookRetry = time.Second, time.Millisecond

	calls := fakeKubectl(t, 2, `Internal error occurred: failed calling webhook "credentials-namespace.kurnik.run"`)
	if err := kubectlUntilWebhooksAnswer("kind-test", "apply", "-f", "x.yaml"); err != nil {
		t.Fatalf("webhook that answers on the third try: %v", err)
	}
	if n := countCalls(t, calls); n != 3 {
		t.Errorf("kubectl ran %d times, want 3", n)
	}

	calls = fakeKubectl(t, 2, "error: the server doesn't have a resource type")
	if err := kubectlUntilWebhooksAnswer("kind-test", "apply", "-f", "x.yaml"); err == nil {
		t.Fatal("another error was retried into success")
	}
	if n := countCalls(t, calls); n != 1 {
		t.Errorf("kubectl ran %d times on another error, want 1", n)
	}

	webhookWait = 50 * time.Millisecond
	calls = fakeKubectl(t, 1000000, `failed calling webhook "x"`)
	if err := kubectlUntilWebhooksAnswer("kind-test", "apply", "-f", "x.yaml"); err == nil ||
		!strings.Contains(err.Error(), "run kurnik init again") {
		t.Fatalf("a webhook that never answers: %v, want an error that says what to do", err)
	}
	if n := countCalls(t, calls); n < 2 {
		t.Errorf("kubectl ran %d times for a webhook that never answers, want retries", n)
	}
}

// Tenants made before decision 0030 keep the installation on the given token.
func TestLegacyTenants(t *testing.T) {
	list := `{"items":[
	 {"metadata":{"name":"old-pool"},"status":{"proxmox":{"pool":"kurnik-x-old-pool"}}},
	 {"metadata":{"name":"old-user"},"status":{"proxmox":{"pool":"kurnik-x/old-user","user":"kurnik-x-old-user@pve"}}},
	 {"metadata":{"name":"own-bs"},"status":{"proxmox":{"pool":"kurnik-x/own-bs",
	   "bootstrapStorage":"kurnik-x-own-bs-bs"}}},
	 {"metadata":{"name":"new"},"status":{"proxmox":{"pool":"kurnik-x/new","bootstrapStorage":"kurnik-x-bs-3"}}},
	 {"metadata":{"name":"fresh"},"status":{}}]}`
	got := legacyTenants([]byte(list))
	if len(got) != 3 || got[0] != "old-pool" || got[1] != "old-user" || got[2] != "own-bs" {
		t.Errorf("legacy tenants %v", got)
	}
}

// Add-on sets are applied before the classes, and a failing file does not
// stop the rest: the lab once ended with a half-applied release because a
// class template was refused first.
func TestApplyClassesOrderAndFailures(t *testing.T) {
	var applied []string
	kubectl := func(args ...string) error {
		f := args[len(args)-1]
		if strings.Contains(f, "standard-v0.1.0") {
			t.Errorf("%s is put back", f)
		}
		applied = append(applied, f)
		if strings.Contains(f, "/classes/") {
			return errors.New("field is immutable")
		}
		return nil
	}
	err := applyClasses(kubectl, "/bundle", false, []string{"standard-v0.1.0"})
	firstClass := slices.IndexFunc(applied, func(f string) bool { return strings.Contains(f, "/classes/") })
	lastAddon := -1
	for i, f := range applied {
		if strings.Contains(f, "/addons/") {
			lastAddon = i
		}
	}
	if firstClass < 0 || lastAddon < 0 || lastAddon > firstClass {
		t.Fatalf("add-on sets are not applied before the classes: %v", applied)
	}
	classes := len(applied) - firstClass
	if classes < 2 {
		t.Fatalf("want every class file tried after a failure, got %v", applied)
	}
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d of the cluster class", classes)) {
		t.Fatalf("error %v does not report the %d failed files", err, classes)
	}
}

func TestInstallationKeepsTokenLimit(t *testing.T) {
	prev := map[string]string{"id": "abcde", "oidcIssuerURL": "https://idp.example.com", "oidcClientID": "k8s",
		"oidcMaxTokenLifetimeMinutes": "60"}
	for lifetime, want := range map[time.Duration]string{0: `"60"`, 2 * time.Hour: `"120"`} {
		o := initOptions{oidc: oidcOptions{issuerURL: "https://idp.example.com", clientID: "new", maxTokenLifetime: lifetime}}
		b, err := o.installationObjects("abcde", prev)
		if err != nil || !strings.Contains(string(b), "oidcMaxTokenLifetimeMinutes: "+want) ||
			!strings.Contains(string(b), "oidcClientID: new") {
			t.Errorf("--oidc-max-token-lifetime %s: %v\n%s", lifetime, err, b)
		}
	}
}

func TestInstallationKeepsOIDC(t *testing.T) {
	prev := map[string]string{"id": "abcde", "oidcIssuerURL": "https://idp.example.com", "oidcClientID": "k8s",
		"oidcGroupsClaim": "roles"}
	b, err := initOptions{}.installationObjects("abcde", prev)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"oidcIssuerURL: https://idp.example.com", "oidcClientID: k8s",
		"oidcGroupsClaim: roles"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("a run without --oidc-* lost %q:\n%s", want, b)
		}
	}
	o := initOptions{oidc: oidcOptions{issuerURL: "https://new.example.com", clientID: "c"}}
	b, err = o.installationObjects("abcde", prev)
	if err != nil || strings.Contains(string(b), "idp.example.com") || strings.Contains(string(b), "roles") {
		t.Fatalf("new provider mixed with the old one: %v\n%s", err, b)
	}
	b, _ = initOptions{}.installationObjects("abcde", map[string]string{})
	if strings.Contains(string(b), "oidc") {
		t.Fatalf("a provider appeared from nowhere:\n%s", b)
	}
}

func TestKindCreateArgs(t *testing.T) {
	got := kindCreateArgs("kurnik", "", "/tmp/k.yaml")
	want := []string{"create", "cluster", "--name", "kurnik", "--wait", "2m", "--config", "/tmp/k.yaml"}
	if !slices.Equal(got, want) {
		t.Errorf("without an image: got %v, want %v", got, want)
	}
	got = kindCreateArgs("kurnik", "kindest/node:v1.37.0", "/tmp/k.yaml")
	want = []string{"create", "cluster", "--name", "kurnik", "--wait", "2m", "--config", "/tmp/k.yaml",
		"--image", "kindest/node:v1.37.0"}
	if !slices.Equal(got, want) {
		t.Errorf("with an image: got %v, want %v", got, want)
	}
}

func TestWaitProviders(t *testing.T) {
	var calls []string
	ok := func(args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil }
	if err := waitProviders(ok); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "-n cert-manager wait deploy --all") ||
		!strings.Contains(calls[1], "-l clusterctl.cluster.x-k8s.io") {
		t.Fatalf("calls %q", calls)
	}
	fail := func(...string) error { return errors.New("timed out") }
	if err := waitProviders(fail); err == nil || !strings.Contains(err.Error(), "cert-manager is not available") {
		t.Fatalf("error %v", err)
	}
}

func TestIgnitionPatch(t *testing.T) {
	const off = `["--leader-elect","--feature-gates=A=true,KubeadmBootstrapFormatIgnition=false,B=true"]`
	for name, c := range map[string]struct{ args, want string }{
		"off":     {off, `"value":"--feature-gates=A=true,KubeadmBootstrapFormatIgnition=true,B=true"`},
		"unnamed": {`["--feature-gates=A=true"]`, `"value":"--feature-gates=A=true,KubeadmBootstrapFormatIgnition=true"`},
		"on":      {`["--feature-gates=KubeadmBootstrapFormatIgnition=true"]`, ""},
	} {
		got, err := ignitionPatch(c.args)
		if err != nil || (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v, want %q", name, got, err, c.want)
		}
	}
	if got, _ := ignitionPatch(off); !strings.Contains(got, "/args/1") {
		t.Errorf("patches another argument: %s", got)
	}
	if _, err := ignitionPatch(`["--leader-elect"]`); err == nil {
		t.Error("no error without feature gates")
	}
}

// The platform user keeps its grants on storages where tenants had volumes.
func TestFormerStorages(t *testing.T) {
	env := map[string]any{"metadata": map[string]any{"name": "lab"}, "spec": map[string]any{"storage": []any{"san"}}}
	got, err := formerStorages([]byte(`{"items":[
		{"spec":{"environmentName":"lab"},"status":{"proxmox":{"volumeStorages":["san","old"]}}},
		{"spec":{"environmentName":"lab"},"status":{"proxmox":{"volumeStorages":["old","older"]}}},
		{"spec":{"environmentName":"other"},"status":{"proxmox":{"volumeStorages":["elsewhere"]}}},
		{"spec":{"environmentName":"lab"}}]}`), env)
	if err != nil || strings.Join(got, " ") != "old older" {
		t.Errorf("former storages %v, %v", got, err)
	}
	if _, err := formerStorages([]byte("oops"), env); err == nil {
		t.Error("an unreadable list passes for one without former storages")
	}
}

func TestLoadImageTriesAgain(t *testing.T) {
	wait := loadRetryWait
	loadRetryWait = 0
	t.Cleanup(func() { loadRetryWait = wait })
	for _, c := range []struct{ failures, calls int }{{0, 1}, {1, 2}, {2, 3}, {3, 3}} {
		dir := t.TempDir()
		calls := filepath.Join(dir, "calls")
		// A kind that fails its first calls.
		script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >>%q\n[ $(wc -l <%q) -gt %d ]\n", calls, calls, c.failures)
		if err := os.WriteFile(filepath.Join(dir, "kind"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := loadImage("k", "img:1"); (err != nil) != (c.failures >= 3) {
			t.Errorf("%d failures: got error %v", c.failures, err)
		}
		b, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Repeat("load docker-image --name k img:1\n", c.calls); string(b) != want {
			t.Errorf("%d failures: kind was called with\n%swant\n%s", c.failures, b, want)
		}
	}
}
