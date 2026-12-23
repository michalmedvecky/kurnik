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
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

// writeKubeconfig writes a kubeconfig with an admin context (client
// certificate in files), an owner context (token file) and a context that
// signs in with a credential plugin.
func writeKubeconfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"ca.crt": "CA", "admin.crt": "CERT", "admin.key": "KEY", "token": "tok\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kc := `apiVersion: v1
kind: Config
current-context: kind-kurnik
clusters:
- name: kind-kurnik
  cluster:
    server: https://127.0.0.1:6443
    certificate-authority: ` + filepath.Join(dir, "ca.crt") + `
- name: other
  cluster:
    server: https://192.0.2.10:6443
contexts:
- name: kind-kurnik
  context: {cluster: kind-kurnik, user: admin, namespace: kube-system}
- name: team-a-owner
  context: {cluster: kind-kurnik, user: alice}
- name: cloud
  context: {cluster: other, user: plugin}
users:
- name: admin
  user:
    client-certificate: ` + filepath.Join(dir, "admin.crt") + `
    client-key: ` + filepath.Join(dir, "admin.key") + `
- name: alice
  user:
    tokenFile: ` + filepath.Join(dir, "token") + `
- name: plugin
  user:
    exec: {apiVersion: client.authentication.k8s.io/v1, command: some-login}
`
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConsoleKubeconfigCurrentContext(t *testing.T) {
	o := consoleOptions{kubeconfig: writeKubeconfig(t)}
	kc, contexts, err := o.consoleKubeconfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(contexts) != 1 || contexts[0] != "kind-kurnik" || kc.CurrentContext != "kind-kurnik" {
		t.Fatalf("contexts %v, current %q", contexts, kc.CurrentContext)
	}
	if len(kc.Contexts) != 1 || len(kc.Clusters) != 1 || len(kc.AuthInfos) != 1 {
		t.Fatalf("copy holds more than the chosen context: %+v", kc)
	}
	if kc.Contexts["kind-kurnik"].Namespace != "" {
		t.Error("the context's namespace was kept")
	}
	cl, u := kc.Clusters["kind-kurnik"], kc.AuthInfos["admin"]
	if string(cl.CertificateAuthorityData) != "CA" || cl.CertificateAuthority != "" {
		t.Errorf("CA not read into the copy: %+v", cl)
	}
	if string(u.ClientCertificateData) != "CERT" || string(u.ClientKeyData) != "KEY" || u.ClientCertificate != "" {
		t.Errorf("client certificate not read into the copy: %+v", u)
	}
}

func TestConsoleKubeconfigSeveralContexts(t *testing.T) {
	o := consoleOptions{kubeconfig: writeKubeconfig(t), contexts: []string{"team-a-owner", "kind-kurnik"}}
	kc, _, err := o.consoleKubeconfig()
	if err != nil {
		t.Fatal(err)
	}
	if kc.CurrentContext != "team-a-owner" || len(kc.Contexts) != 2 || len(kc.AuthInfos) != 2 {
		t.Fatalf("got %+v", kc)
	}
	if u := kc.AuthInfos["alice"]; u.Token != "tok" || u.TokenFile != "" {
		t.Errorf("token file not read into the copy: %+v", u)
	}
}

func TestConsoleKubeconfigRefusals(t *testing.T) {
	path := writeKubeconfig(t)
	for ctx, want := range map[string]string{
		"cloud":   "credential plugin",
		"missing": `no context "missing"`,
	} {
		o := consoleOptions{kubeconfig: path, contexts: []string{ctx}}
		if _, _, err := o.consoleKubeconfig(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("context %s: got %v, want %q", ctx, err, want)
		}
	}
}

// fakeConsole stands in for Docker and records what was run.
func fakeConsole(t *testing.T, existing string, ready error) *[]string {
	t.Helper()
	var ran []string
	logs := consoleLogs
	consoleRun = func(name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return nil
	}
	consoleOutput = func(name string, args ...string) (string, error) {
		return existing, nil
	}
	consoleReady = func(port int, path string, _ time.Duration) error {
		ran = append(ran, fmt.Sprintf("ready %d%s", port, path))
		return ready
	}
	t.Setenv(consoleBaseURLEnv, "")
	consoleLogs = func(string) string { return "headlamp: boom" }
	t.Cleanup(func() {
		consoleRun, consoleOutput, consoleReady, consoleLogs = run, output, waitForConsole, logs
	})
	return &ran
}

func TestConsoleRun(t *testing.T) {
	ran := fakeConsole(t, "abc123\n", nil)
	o := consoleOptions{kubeconfig: writeKubeconfig(t), port: 4466, image: "kurnik-console:dev",
		name: "kurnik-console", dir: filepath.Join(t.TempDir(), "console")}
	if err := o.run(); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 3 || (*ran)[0] != "docker rm --force kurnik-console" {
		t.Fatalf("ran %q", *ran)
	}
	file := filepath.Join(o.dir, "kubeconfig")
	for _, want := range []string{"--network=host", "--volume " + file + ":/headlamp/kubeconfig:ro",
		"kurnik-console:dev -kubeconfig /headlamp/kubeconfig -listen-addr 127.0.0.1 -port 4466"} {
		if !strings.Contains((*ran)[1], want) {
			t.Errorf("docker run lacks %q: %s", want, (*ran)[1])
		}
	}
	// Other users of the machine see Docker's command line, not its
	// environment.
	path := os.Getenv(consoleBaseURLEnv)
	if !regexp.MustCompile(`^/[0-9a-f]{32}$`).MatchString(path) {
		t.Errorf("the console's path is %q, want 128 random bits", path)
	}
	if strings.Contains((*ran)[1], path) || !strings.Contains((*ran)[1], "--env "+consoleBaseURLEnv+" ") {
		t.Errorf("the path must reach Docker by the environment only: %s", (*ran)[1])
	}
	if want := "ready 4466" + path; (*ran)[2] != want {
		t.Errorf("got %q, want %q", (*ran)[2], want)
	}
	// A container that starts again could bind the port with a path that
	// another user learned in between.
	if strings.Contains((*ran)[1], "--restart") {
		t.Errorf("Docker restarts the console: %s", (*ran)[1])
	}
	fi, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("kubeconfig copy has mode %v", fi.Mode().Perm())
	}
	kc, err := clientcmd.LoadFromFile(file)
	if err != nil || kc.CurrentContext != "kind-kurnik" {
		t.Fatalf("copy: %v %+v", err, kc)
	}
}

func TestConsoleRunNotReady(t *testing.T) {
	ran := fakeConsole(t, "abc123\n", errors.New("connection refused"))
	o := consoleOptions{kubeconfig: writeKubeconfig(t), port: 4466, image: "i", name: "kurnik-console",
		dir: t.TempDir()}
	err := o.run()
	if err == nil || !strings.Contains(err.Error(), "headlamp: boom") {
		t.Fatalf("got %v, want the container's log", err)
	}
	if last := (*ran)[len(*ran)-1]; last != "docker rm --force kurnik-console" {
		t.Errorf("the container that does not answer stays; ran last: %s", last)
	}
	if strings.Contains(err.Error(), os.Getenv(consoleBaseURLEnv)) {
		t.Errorf("the error shows the console's path: %v", err)
	}
}

// TestWaitForConsole has a server on the console's port, first as this user's
// and then, by a made-up list of sockets, as another user's, which must not
// get the path.
func TestWaitForConsole(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	if err := waitForConsole(port, "/secret", time.Second); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "/secret/config" {
		t.Fatalf("asked %q", asked)
	}

	real := procNetTCP
	defer func() { procNetTCP = real }()
	line := func(addr, state string, uid int) string {
		return fmt.Sprintf("   0: %s:%04X 00000000:0000 %s 00000000:00000000 00:00000000 00000000 %5d        0 1 1\n",
			addr, port, state, uid)
	}
	me, other := os.Getuid(), os.Getuid()+1
	for name, c := range map[string]struct {
		sockets, want string
	}{
		"another user's":               {line("0100007F", "0A", other), "another user"},
		"another user's, everywhere":   {line("00000000", "0A", other), "another user"},
		"mine beside another user's":   {line("00000000", "0A", other) + line("0100007F", "0A", me), ""},
		"mine only on another address": {line("0A0200C0", "0A", me), "nothing listens"},
		"mine is only a connection":    {line("0100007F", "01", me), "nothing listens"},
		"none":                         {"", "nothing listens"},
	} {
		asked = nil
		procNetTCP = filepath.Join(t.TempDir(), "tcp")
		if err := os.WriteFile(procNetTCP, []byte("  sl  local_address\n"+c.sockets), 0o600); err != nil {
			t.Fatal(err)
		}
		err := waitForConsole(port, "/secret", 0)
		if c.want == "" && (err != nil || len(asked) != 1) {
			t.Errorf("%s: %v, asked %q", name, err, asked)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || len(asked) != 0) {
			t.Errorf("%s: got %v and asked %q, want %q and nothing asked", name, err, asked, c.want)
		}
	}
}

func TestConsoleStop(t *testing.T) {
	ran := fakeConsole(t, "", nil)
	o := consoleOptions{stop: true, name: "kurnik-console", dir: t.TempDir()}
	if err := o.run(); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Fatalf("removed a container that is not there: %q", *ran)
	}
}
