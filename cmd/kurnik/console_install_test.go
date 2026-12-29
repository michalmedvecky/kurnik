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
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const testAPIServer = `apiVersion: v1
kind: Pod
metadata:
  annotations:
    kubeadm.kubernetes.io/kube-apiserver.advertise-address.endpoint: 192.0.2.1:6443
  name: kube-apiserver
  namespace: kube-system
spec:
  containers:
  - command:
    - kube-apiserver
    - --advertise-address=192.0.2.1
    image: registry.k8s.io/kube-apiserver:v1.37.0
    name: kube-apiserver
    volumeMounts:
    - mountPath: /etc/kubernetes/pki
      name: k8s-certs
      readOnly: true
  hostNetwork: true
  volumes:
  - hostPath:
      path: /etc/kubernetes/pki
      type: DirectoryOrCreate
    name: k8s-certs
`

func TestAPIServerManifest(t *testing.T) {
	parse := func(b []byte) (p corev1.Pod) {
		t.Helper()
		if err := yaml.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	out, changed, err := authenticated([]byte(testAPIServer), "")
	if err != nil || changed || string(out) != testAPIServer {
		t.Fatalf("nothing to remove, but changed %t, %v:\n%s", changed, err, out)
	}
	on, changed, err := authenticated([]byte(testAPIServer), "one")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if out, changed, err := authenticated(on, "one"); err != nil || changed || !bytes.Equal(out, on) {
		t.Fatalf("the same file restarts the API server again: %t, %v", changed, err)
	}
	// Another file replaces the first, and nothing appears twice.
	two, changed, err := authenticated(on, "two")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	p := parse(two)
	c := p.Spec.Containers[0]
	if p.Annotations[annotationAuthentication] != "two" || len(c.Command) != 3 || len(c.VolumeMounts) != 2 ||
		len(p.Spec.Volumes) != 2 || c.Command[2] != "--authentication-config=/etc/kubernetes/kurnik/authentication.yaml" {
		t.Errorf("manifest with the second file:\n%s", two)
	}
	off, changed, err := authenticated(two, "")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	want, _ := yaml.Marshal(parse([]byte(testAPIServer)))
	if !bytes.Equal(off, want) {
		t.Errorf("removed, but the manifest is\n%s\nwant\n%s", off, want)
	}
	for _, flag := range []string{"--oidc-issuer-url=https://id.example.com", "--authentication-config=/etc/other.yaml"} {
		foreign := strings.Replace(testAPIServer, "    image:", "    - "+flag+"\n    image:", 1)
		if _, _, err := authenticated([]byte(foreign), "one"); err == nil {
			t.Errorf("%s: another sign-in was replaced", flag)
		}
		if _, changed, err := authenticated([]byte(foreign), ""); err != nil || changed {
			t.Errorf("%s: uninstall changed it: %t, %v", flag, changed, err)
		}
	}
}

func TestAPIServerReady(t *testing.T) {
	const pod = `{"metadata":{"annotations":{"kurnik.run/authentication":"one"}},
		"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	if err := apiServerReady([]byte(pod), "one"); err != nil {
		t.Error(err)
	}
	if apiServerReady([]byte(pod), "two") == nil {
		t.Error("the pod of the old manifest counts as the new one")
	}
	if apiServerReady([]byte(strings.Replace(pod, "True", "False", 1)), "one") == nil {
		t.Error("a pod that is not ready counts as ready")
	}
}

func TestConsoleOptions(t *testing.T) {
	for name, tc := range map[string]struct {
		o  consoleInstall
		ok bool
	}{
		"nothing":        {consoleInstall{}, true},
		"address":        {consoleInstall{url: "https://192.0.2.1:30444"}, true},
		"last slash":     {consoleInstall{url: "https://console.example.com/"}, true},
		"http":           {consoleInstall{url: "http://192.0.2.1:30444"}, false},
		"path":           {consoleInstall{url: "https://example.com/console"}, false},
		"no scheme":      {consoleInstall{url: "console.example.com"}, false},
		"group":          {consoleInstall{adminGroup: "platform"}, true},
		"group prefix":   {consoleInstall{adminGroup: "group:platform"}, false},
		"certificate":    {consoleInstall{certFile: "a.crt"}, false},
		"back to ours":   {consoleInstall{certFile: "none"}, true},
		"missing files":  {consoleInstall{certFile: "none.crt", keyFile: "none.key"}, false},
		"user and query": {consoleInstall{url: "https://a@example.com/?x=1"}, false},
	} {
		if err := tc.o.validate(); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A later run keeps what it does not name.
	o := consoleInstall{clientID: "other"}
	o.fill(map[string]string{controller.KeyConsoleURL: "https://192.0.2.1:30444",
		controller.KeyConsoleClientID: "console", controller.KeyConsoleAdminGroup: "platform"})
	if o.url != "https://192.0.2.1:30444" || o.clientID != "other" || o.adminGroup != "platform" {
		t.Errorf("filled: %+v", o)
	}
	// kurnik init without options keeps the console, and refuses to give its
	// client to the clusters before it writes anything.
	none := consoleInstall{image: defaultConsoleImage()}
	installed := map[string]string{controller.KeyConsoleURL: "https://192.0.2.1:30444",
		controller.KeyConsoleClientID: "console", controller.KeyOIDCClientID: "kubernetes"}
	if none.wanted(nil) || !none.wanted(installed) || !(consoleInstall{url: "https://192.0.2.1"}).wanted(nil) {
		t.Error("the console is wanted without an option or an earlier run, or not with one")
	}
	if none.ownClient(installed, "") != nil || none.ownClient(installed, "other") != nil ||
		none.ownClient(installed, "console") == nil {
		t.Error("the clusters' new client ID is not compared with the console's")
	}

	o = consoleInstall{url: "https://console.example.com/"}
	o.fill(nil)
	if o.url != "https://console.example.com" || o.clientID != defaultConsoleClient {
		t.Errorf("filled from nothing: %+v", o)
	}
}

func TestConsoleSettings(t *testing.T) {
	data := map[string]string{controller.KeyOIDCIssuerURL: "https://id.example.com",
		controller.KeyOIDCScopes: "email groups"}
	s := string(consoleSettings("https://192.0.2.1:30444", "kurnik-console", data))
	for _, want := range []string{"HEADLAMP_CONFIG_OIDC_CALLBACK_URL: https://192.0.2.1:30444/oidc-callback",
		"HEADLAMP_CONFIG_OIDC_SCOPES: email,groups", "HEADLAMP_CONFIG_OIDC_CLIENT_ID: kurnik-console"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing in\n%s", want, s)
		}
	}
	if strings.Contains(s, "CA_FILE") {
		t.Errorf("a CA file without a CA:\n%s", s)
	}
	data[controller.KeyOIDCCA] = "PEM"
	s = string(consoleSettings("https://192.0.2.1:30444", "kurnik-console", data))
	if !strings.Contains(s, "CA_FILE: /provider/ca.crt") ||
		!strings.Contains(s, "name: kurnik-console-provider-ca") {
		t.Errorf("the provider's CA is missing in\n%s", s)
	}
}

func TestConsoleOverlay(t *testing.T) {
	o := consoleInstall{url: "https://192.0.2.1:30444", image: "registry.example.com:5000/console:v1"}
	b, err := o.overlay(false, []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"newName: registry.example.com:5000/console", "newTag: v1",
		"/spec/ipAddresses", "192.0.2.1"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%q is missing in\n%s", want, b)
		}
	}
	o.url = "https://console.example.com"
	own, err := o.overlay(true, []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(own), consoleOwnTLS) || !strings.Contains(string(own), "/spec/dnsNames/-") ||
		strings.Contains(string(b), consoleOwnTLS) {
		t.Errorf("overlay with a certificate and a name:\n%s", own)
	}
}

func TestClientOfCluster(t *testing.T) {
	const list = `{"items":[{"metadata":{"namespace":"tenant-a","name":"web"},"spec":{"topology":{"variables":[
		{"name":"other","value":1},
		{"name":"oidc","value":{"issuerURL":"https://id.example.com","clientID":"kubernetes"}}]}}}]}`
	for _, tc := range []struct{ issuer, client, want string }{
		{"https://id.example.com", "kubernetes", "tenant-a/web"},
		{"https://id.example.com", "kurnik-console", ""},
		{"https://other.example.com", "kubernetes", ""},
	} {
		if got, err := clusterWithClient([]byte(list), tc.issuer, tc.client); err != nil || got != tc.want {
			t.Errorf("%s at %s: %q, %v", tc.client, tc.issuer, got, err)
		}
	}
}

func TestProviderNamesItself(t *testing.T) {
	const answer = `{"issuer":"https://id.example.com/"}`
	if err := checkIssuer([]byte(answer), "https://id.example.com/"); err != nil {
		t.Error(err)
	}
	if checkIssuer([]byte(answer), "https://id.example.com") == nil || checkIssuer([]byte("<html>"), "x") == nil {
		t.Error("another issuer passed")
	}
}

// TestSignInGoesBack breaks the API server of a real kind cluster, the one
// KURNIK_TEST_KIND names: with a file it cannot read, it has to run again with
// the sign-in it had. console/scripts/check-console-install runs it.
func TestSignInGoesBack(t *testing.T) {
	name := os.Getenv("KURNIK_TEST_KIND")
	if name == "" {
		t.Skip("set KURNIK_TEST_KIND to a kind cluster whose API server may restart")
	}
	k := kindCluster(name)
	read := func() string {
		out, err := k.exec("cat " + apiServerManifest + "; cat " + authenticationFile)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := read()
	signInWait = 90 * time.Second
	err := k.setAuthentication([]byte("kind: Nonsense\n"))
	if err == nil || !strings.Contains(err.Error(), "It runs with the sign-in it had before") {
		t.Fatalf("a broken file: %v", err)
	}
	if after := read(); after != before {
		t.Errorf("the node has\n%s\nwant\n%s", after, before)
	}
	if _, err := k.kubectl("get", "--raw", "/readyz"); err != nil {
		t.Error(err)
	}
}
