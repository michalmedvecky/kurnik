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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// spikeOIDCClass gives a class release the API server's authentication file
// instead of the --oidc-* flags.
func (l *lab) spikeOIDCClass(class string) string {
	b, err := os.ReadFile("../spike/oidc-patch.yaml")
	if err != nil {
		l.t.Fatal(err)
	}
	from := strings.Index(class, "  - name: oidc\n    description:")
	to := strings.Index(class, "  - name: etcd-version\n")
	const id = "          clientID: { type: string, minLength: 1 }\n"
	if from < 0 || to < from || !strings.Contains(class, id) {
		l.t.Fatal("the class looks different")
	}
	class = class[:from] + string(b) + class[to:]
	return strings.Replace(class, id, id+
		"          maxTokenLifetimeMinutes: { type: integer, minimum: 5, maximum: 1440 }\n", 1)
}

// spikeOIDC runs on a cluster that has moved from flags to the file.
func (l *lab) spikeOIDC(cluster string) {
	t := l.t
	run := func(args ...string) (string, error) {
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	kcp := func(path string) string {
		return l.jsonpath("-n", l.ns, "get", "kubeadmcontrolplane", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
			"-o", "jsonpath="+path)
	}
	args := kcp("{.items[0].spec.kubeadmConfigSpec.clusterConfiguration.apiServer.extraArgs}")
	if strings.Contains(args, "oidc-") || !strings.Contains(args, "authentication-config") {
		t.Errorf("API server arguments after the move: %s", args)
	}
	if mark := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o",
		`jsonpath={.metadata.annotations.kurnik\.run/oidc}`); mark != "platform" {
		t.Errorf("the move took the provider's mark away: %q", mark)
	}
	context := os.Getenv("KURNIK_LAB_CONTEXT")
	dir := t.TempDir()
	file := func(name string, more ...string) string {
		path := filepath.Join(dir, name)
		if out, err := run(append([]string{"kurnik", "kubeconfig", cluster, "--tenant", l.tenant, "--context", context,
			"--output", path}, more...)...); err != nil {
			t.Fatalf("kurnik kubeconfig: %v %s", err, out)
		} else if out != "" {
			t.Log(out)
		}
		return path
	}

	// The owner, through the kubeconfig kurnik writes and the real kubelogin.
	owner := file("owner")
	b, err := os.ReadFile(owner)
	if err != nil {
		t.Fatal(err)
	}
	user, password, _ := strings.Cut(os.Getenv("KURNIK_LAB_OIDC_OWNER"), ":")
	_, secret, _ := strings.Cut(os.Getenv("KURNIK_LAB_OIDC_CLIENT"), ":")
	const last = "      - --oidc-extra-scope=email\n"
	if !strings.Contains(string(b), last) {
		t.Fatalf("no %q in the kubeconfig", last)
	}
	// This provider's client has a secret, and there is no browser.
	if msg := writeFile(owner, strings.Replace(string(b), last, last+"      - --oidc-client-secret="+secret+
		"\n      - --grant-type=password\n      - --username="+user+"\n      - --password="+password+
		"\n      - --token-cache-dir="+dir+"\n", 1)); msg != "" {
		t.Fatal(msg)
	}
	l.eventually("spike: the owner signs in with kurnik's kubeconfig", 3*time.Minute, func() string {
		out, err := run("kubectl", "--kubeconfig", owner, "auth", "can-i", "*", "*", "--all-namespaces")
		if err != nil || !strings.HasSuffix(out, "yes") {
			return fmt.Sprintf("%v %.300s", err, out)
		}
		return ""
	})

	// The administrator's certificate works and ends.
	admin := file("admin", "--admin", "--lifetime", "1m")
	until := time.Now().Add(time.Minute)
	if out, err := run("kubectl", "--kubeconfig", admin, "auth", "whoami", "-o",
		"jsonpath={.status.userInfo.username} {.status.userInfo.groups}"); err != nil || !strings.Contains(out, "system:masters") {
		t.Errorf("the administrator's certificate: %v %s", err, out)
	} else {
		t.Logf("measured: administrator is %s", out)
	}
	time.Sleep(time.Until(until) + 90*time.Second) // clocks of runner and node
	if out, err := run("kubectl", "--kubeconfig", admin, "get", "nodes"); err == nil || !strings.Contains(out, "Unauthorized") {
		t.Errorf("the administrator's certificate outlives its lifetime: %v %s", err, out)
	}

	// A limit of an hour refuses this provider's tokens, which live a day.
	n := -1
	names := strings.Fields(l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.topology.variables[*].name}"))
	for i, name := range names {
		if name == "oidc" {
			n = i
		}
	}
	if n < 0 {
		t.Fatalf("no variable oidc in %v", names)
	}
	before, _, _ := l.machines(cluster)
	start := time.Now()
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p",
		fmt.Sprintf(`[{"op":"add","path":"/spec/topology/variables/%d/value/maxTokenLifetimeMinutes","value":60}]`, n))
	l.eventually("spike: a token that lives a day is refused", 20*time.Minute, func() string {
		out, err := run("kubectl", "--kubeconfig", owner, "get", "nodes")
		if err == nil || !(strings.Contains(out, "Unauthorized") || strings.Contains(out, "provide credentials")) {
			return fmt.Sprintf("%v %.200s", err, out)
		}
		return ""
	})
	l.eventually("spike: one new control-plane machine", 15*time.Minute, func() string {
		m, all, err := l.machines(cluster)
		if err != nil || !all || len(m) != len(before) {
			return fmt.Sprintf("machines %v, were %v (%v)", m, before, err)
		}
		return ""
	})
	after, _, _ := l.machines(cluster)
	t.Logf("measured: a new limit took %s; machines %v, were %v", time.Since(start).Round(time.Second), after, before)
	admin = file("admin2", "--admin", "--lifetime", "5m")
	if out, err := run("kubectl", "--kubeconfig", admin, "get", "nodes"); err != nil {
		t.Errorf("the administrator after the change: %v %s", err, out)
	}
}
