//go:build lab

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

package lab

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// signInChecks signs in at the installation's identity provider as an owner
// of the tenant and as a stranger, and uses their tokens on the workload
// cluster: the owner is its administrator, the stranger is known by name and
// may do nothing (decision 0025).
func (l *lab) signInChecks(cluster, issuer string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	owner, other := os.Getenv("KURNIK_LAB_OIDC_OWNER"), os.Getenv("KURNIK_LAB_OIDC_OTHER")
	if owner == "" && other == "" {
		t.Log("no users of the identity provider given (KURNIK_LAB_OIDC_OWNER, KURNIK_LAB_OIDC_OTHER): sign-in not checked")
		return
	}
	if owner == "" || other == "" {
		t.Fatal("set both KURNIK_LAB_OIDC_OWNER and KURNIK_LAB_OIDC_OTHER, or neither")
	}
	asOwner := l.signedIn(issuer, owner, wl)
	l.eventually("an owner signs in to the cluster as its administrator", 3*time.Minute, func() string {
		out, err := asOwner("auth", "can-i", "*", "*", "--all-namespaces")
		if err != nil || !strings.HasSuffix(out, "yes") {
			return fmt.Sprintf("can-i: %v %.300s", err, out)
		}
		return ""
	})
	asOther := l.signedIn(issuer, other, wl)
	name, _, _ := strings.Cut(other, ":")
	if out, err := asOther("auth", "whoami", "-o", "jsonpath={.status.userInfo.username}"); err != nil || out != "oidc:"+name {
		t.Errorf("the stranger is %q in the cluster, want %q (%v)", out, "oidc:"+name, err)
	}
	// Forbidden, not only an error: the token is accepted, the request is not.
	if out, err := asOther("get", "nodes"); err == nil || !strings.Contains(out, "Forbidden") {
		t.Errorf("a user outside the owners' group lists nodes: %v %.300s", err, out)
	}
	if all := os.Getenv("KURNIK_LAB_OIDC_CLIENT"); all != l.oidcClient {
		// The tenant has a client of its own: a token for another is no good.
		mine := l.oidcClient
		l.oidcClient = all
		asAnother := l.signedIn(issuer, owner, wl)
		l.oidcClient = mine
		if out, err := asAnother("get", "nodes"); err == nil || !refusedToken(out) {
			t.Errorf("a token for another client than the tenant's: %v %.300s", err, out)
		}
	}
	l.kubeconfigChecks(cluster, owner)
}

// signedIn signs a user in at the identity provider and returns a kubectl
// that acts on the workload cluster as this user.
func (l *lab) signedIn(issuer, user string, wl func(string, ...string) (string, error)) func(...string) (string, error) {
	t := l.t
	t.Helper()
	ca := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation", "-o", "jsonpath={.data.oidcCA}")
	field := func(path string) string {
		out, err := wl("", "config", "view", "--raw", "-o", "jsonpath="+path)
		if err != nil || out == "" {
			t.Fatalf("workload kubeconfig has no %s: %v", path, err)
		}
		return out
	}
	// A kubeconfig with the token only: a client certificate in the same
	// kubeconfig would win over the token.
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if msg := writeFile(kubeconfig, fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]
users: [{name: u, user: {token: %q}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`, field("{.clusters[0].cluster.server}"), field("{.clusters[0].cluster.certificate-authority-data}"),
		l.idToken(issuer, ca, user))); msg != "" {
		t.Fatal(msg)
	}
	return func(args ...string) (string, error) {
		out, err := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
}

// kubeconfigChecks uses the files that kurnik kubeconfig writes for a
// cluster: the owner signs in with kubelogin, and the administrator's certificate
// works and ends (decision 0040).
func (l *lab) kubeconfigChecks(cluster, owner string) {
	t := l.t
	t.Helper()
	dir := t.TempDir()
	write := func(name string, options ...string) string {
		path := filepath.Join(dir, name)
		if out, err := exec.Command("kurnik", append([]string{"kubeconfig", cluster, "--tenant", l.tenant,
			"--context", l.context, "--output", path}, options...)...).CombinedOutput(); err != nil {
			t.Fatalf("kurnik kubeconfig %v: %v %s", options, err, out)
		}
		return path
	}
	use := func(path string, args ...string) (string, error) {
		out, err := exec.Command("kubectl", append([]string{"--kubeconfig", path}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}

	path := write("owner")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// There is no browser here, so the plugin gets the password grant, and
	// the client's secret, which that grant needs.
	user, password, _ := strings.Cut(owner, ":")
	_, secret, _ := strings.Cut(l.oidcClient, ":")
	const after = "      - get-token\n"
	if strings.Count(string(b), after) != 1 {
		t.Fatalf("no %q in the kubeconfig", after)
	}
	if msg := writeFile(path, strings.Replace(string(b), after, after+fmt.Sprintf(`      - --grant-type=password
      - %q
      - %q
      - %q
      - %q
`, "--username="+user, "--password="+password, "--oidc-client-secret="+secret, "--token-cache-dir="+dir), 1)); msg != "" {
		t.Fatal(msg)
	}
	if out, err := use(path, "auth", "can-i", "*", "*", "--all-namespaces"); err != nil || !strings.HasSuffix(out, "yes") {
		t.Errorf("the owner with the kubeconfig of kurnik: %v %.300s", err, out)
	}

	// The same, asked by kurnik itself; the plugin on PATH adds the password.
	plugin, err := exec.LookPath("kubectl-oidc_login")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\" --grant-type=password '--username=%s' '--password=%s' "+
		"'--oidc-client-secret=%s' '--token-cache-dir=%s'\n", plugin, user, password, secret, dir)
	if err := errors.Join(os.Mkdir(bin, 0o700),
		os.WriteFile(filepath.Join(bin, "kubectl-oidc_login"), []byte(script), 0o700)); err != nil {
		t.Fatal(err)
	}
	check := exec.Command("kurnik", "kubeconfig", cluster, "--tenant", l.tenant, "--context", l.context,
		"--output", filepath.Join(dir, "checked"), "--check")
	check.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if out, err := check.CombinedOutput(); err != nil || !strings.Contains(string(out), "oidc:"+user) {
		t.Errorf("kurnik kubeconfig --check: %v %s", err, out)
	}

	path = write("admin", "--admin", "--lifetime", "1m")
	if out, err := use(path, "get", "nodes"); err != nil {
		t.Errorf("the administrator's certificate: %v %.300s", err, out)
	}
	l.eventually("the administrator's certificate ends", 3*time.Minute, func() string {
		out, err := use(path, "get", "nodes")
		if err == nil || !strings.Contains(out, "Unauthorized") {
			return fmt.Sprintf("get nodes: %v %.300s", err, out)
		}
		return ""
	})
}

// refusedToken tells whether the API server did not take the token at all.
func refusedToken(out string) bool {
	return strings.Contains(out, "Unauthorized") || strings.Contains(out, "provide credentials") ||
		strings.Contains(out, "must be logged in")
}

// oidcMark says who chose the cluster's identity provider.
func (l *lab) oidcMark(cluster string) string {
	return l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", `jsonpath={.metadata.annotations.kurnik\.run/oidc}`)
}

// hostedTokenLimitCheck lowers the limit on a token's life of the hosted
// cluster below what the provider gives. The API server reads its new file by
// itself, so no pod is made again.
func (l *lab) hostedTokenLimitCheck(issuer string) {
	l.t.Helper()
	owner := os.Getenv("KURNIK_LAB_OIDC_OWNER")
	if owner == "" {
		return
	}
	access := func(key string) string {
		return l.jsonpath("-n", l.ns, "get", "configmap", "app-access", "-o", "jsonpath={.data."+key+"}")
	}
	token := l.idToken(issuer, access("oidcCA"), owner)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(access(`ca\.crt`)))
	c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	set := func(minutes, want string) {
		l.t.Helper()
		start := time.Now()
		l.must("", "-n", l.ns, "patch", "cluster", "app", "--type=json", "-p", l.oidcPatch("app", "maxTokenLifetimeMinutes", minutes))
		l.eventually("a token of a day gets "+want+" with a limit of "+minutes+" minutes", 5*time.Minute, func() string {
			req, err := http.NewRequest(http.MethodGet, access("server")+"/api/v1/nodes", nil)
			if err != nil {
				return err.Error()
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := c.Do(req)
			if err != nil {
				return err.Error()
			}
			_ = resp.Body.Close()
			if !strings.HasPrefix(resp.Status, want) {
				return resp.Status
			}
			return ""
		})
		l.t.Logf("measured: a limit of %s minutes took %s to reach the hosted API server", minutes, time.Since(start).Round(time.Second))
	}
	set("60", "401")
	set("1440", "200")
	if mark := l.oidcMark("app"); mark != "platform" {
		l.t.Errorf("an administrator's change took the mark of the platform's provider away: %q", mark)
	}
}

// idToken signs a user ("name:password") in with the password grant and
// returns the ID token.
func (l *lab) idToken(issuer, ca, user string) string {
	l.t.Helper()
	roots := x509.NewCertPool()
	if ca == "" || !roots.AppendCertsFromPEM([]byte(ca)) {
		roots = nil // the system's
	}
	c := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	read := func(resp *http.Response, err error, into any) {
		l.t.Helper()
		if err != nil {
			l.t.Fatalf("identity provider: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || json.Unmarshal(b, into) != nil {
			// Only an error's body: a good one holds the token.
			if resp.StatusCode == http.StatusOK {
				b = nil
			}
			l.t.Fatalf("identity provider: %s: %s %v %.300s", resp.Request.URL, resp.Status, err, b)
		}
	}
	var discovery struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	resp, err := c.Get(issuer + "/.well-known/openid-configuration")
	read(resp, err, &discovery)
	id, secret, _ := strings.Cut(l.oidcClient, ":")
	name, password, _ := strings.Cut(user, ":")
	req, err := http.NewRequest(http.MethodPost, discovery.TokenEndpoint, strings.NewReader(url.Values{
		"grant_type": {"password"}, "username": {name}, "password": {password},
		"scope": {"openid email groups"}}.Encode()))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(id, secret)
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	resp, err = c.Do(req)
	read(resp, err, &tokens)
	if tokens.IDToken == "" {
		l.t.Fatalf("the identity provider gave %s no ID token", name)
	}
	return tokens.IDToken
}
