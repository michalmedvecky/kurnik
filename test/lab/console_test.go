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
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// console says where the web console is served, KURNIK_LAB_CONSOLE, or "": then
// a test changes its cluster with kubectl and kurnik instead.
func console() string { return os.Getenv("KURNIK_LAB_CONSOLE") }

// inConsole makes a change on the cluster's page in the web console, as an
// owner of the tenant does: a browser presses the buttons
// (console/scripts/drive.mjs, which knows the actions). It returns once the
// platform has taken the change. The function it returns waits until the page
// shows no more progress, and reports what it showed.
func (l *lab) inConsole(cluster, action string, args ...string) (finished func()) {
	t := l.t
	t.Helper()
	context := os.Getenv("KURNIK_LAB_CONSOLE_CONTEXT")
	cmd := exec.CommandContext(t.Context(), "node", append([]string{"scripts/drive.mjs", context, l.ns, cluster, action},
		args...)...)
	cmd.Dir = "../../console"
	// The browser gives up well before go test does.
	cmd.Env = append(os.Environ(), "FOLLOW_MINUTES=45", "CONSOLE_URL="+console())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("the browser for the console: %v", err)
	}
	var shown []string
	var took time.Duration
	started, ended := make(chan struct{}), make(chan error, 1)
	begin := time.Now()
	go func() {
		var once sync.Once
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if lines.Text() == "started" {
				once.Do(func() { close(started) })
				continue
			}
			shown = append(shown, lines.Text())
		}
		_, _ = io.Copy(io.Discard, stdout)
		err := cmd.Wait()
		took = time.Since(begin).Round(time.Second)
		ended <- err
	}()
	select {
	case <-started:
	case err := <-ended:
		t.Fatalf("%s in the console did not start: %v\n%s", action, err, stderr.String())
	}
	waited := false
	t.Cleanup(func() {
		if !waited { // the test failed elsewhere; the context has stopped the browser
			t.Logf("the console, %s: %v; it showed %q", action, <-ended, shown)
		}
	})
	return func() {
		t.Helper()
		waited = true
		err := <-ended
		for _, line := range shown {
			t.Logf("the console: %.200s", line)
		}
		if err != nil {
			t.Errorf("the console, %s: %v\n%s", action, err, stderr.String())
			return
		}
		measured(t, "in the console, %s %s took %s", action, strings.Join(args, " "), took)
	}
}

// alertCheck checks that an owner sees in the web console what is wrong with a
// cluster: an alert on the metrics its own collector sends, which passes
// through managed monitoring's rules and read API. The platform's alerts have
// tests of their own; the soonest fires after 10 minutes, so a rule of the
// tenant that fires at once stands in for them.
func (l *lab) alertCheck(cluster string) {
	l.t.Helper()
	if l.jsonpath("-n", "kurnik-monitoring", "get", "configmap", "kurnik-monitoring-gateway",
		"--ignore-not-found", "-o", "jsonpath={.data.url}") == "" {
		l.t.Log("managed monitoring is not installed; alerts in the console not checked")
		return
	}
	const alert = "E2EClusterReports"
	tenant := l.tenant + "_" + l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	rule := fmt.Sprintf(`name: e2e-alert
interval: 15s
rules:
- alert: %s
  expr: count by (cluster) (kube_node_status_condition{cluster="%s", condition="Ready", status="true"} == 1) > 0
  labels: {severity: info}
  annotations: {summary: "{{ $value }} nodes are Ready"}
`, alert, cluster)
	const path = "/prometheus/config/v1/rules/e2e-alert"
	if code, out := l.mimirCall("POST", path, tenant, rule); code != 202 {
		l.t.Fatalf("the alert's rule: %d %s", code, out)
	}
	arrived := l.alertReceivers(cluster)
	l.inConsole(cluster, "alert", alert)()
	// The queries of the load are the console's own.
	l.inConsole(cluster, "load")()
	arrived("nodes are Ready")
	if code, out := l.mimirCall("DELETE", path, tenant, ""); code != 202 {
		l.t.Errorf("deleting the alert's rule: %d %s", code, out)
	}
}

// alertReceivers sends the tenant's alerts by e-mail, as an owner sets it up in
// the web console, to a mail server in the management cluster. The function it
// returns waits until a real alert has come there. A webhook may not reach the
// management cluster at all, so of that it checks the refusal; test/monitoring
// has one that arrives.
func (l *lab) alertReceivers(cluster string) (arrived func(text string)) {
	l.t.Helper()
	const own = "kurnik.run/e2e" // on the Secret of this test, which an earlier run may have left
	if out := l.jsonpath("-n", controller.SystemNamespace, "get", "secret", controller.AlertingSecret, "--ignore-not-found",
		"-o", "jsonpath={.metadata.name} {.metadata.labels}"); out != "" && !strings.Contains(out, own) {
		l.t.Log("the installation has settings for alerts, which this test does not touch; receivers not checked")
		return func(string) {}
	}
	sink := l.tenant + "-sink"
	host := "alerts." + sink + ".svc"
	script, err := os.ReadFile("../monitoring/smtp-sink.sh")
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() {
		if l.t.Failed() && os.Getenv("KURNIK_LAB_KEEP") != "" {
			return
		}
		_, _ = l.kubectl("", "delete", "namespace", sink, "--wait=false", "--ignore-not-found")
		_, _ = l.kubectl("", "-n", controller.SystemNamespace, "delete", "secret", controller.AlertingSecret, "--ignore-not-found")
	})
	l.must("", "create", "namespace", sink)
	l.must(string(script), "-n", sink, "create", "configmap", "mail", "--from-file=smtp-sink.sh=/dev/stdin")
	l.must(fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata: { name: alerts, namespace: %[1]s, labels: { app: alerts } }
spec:
  containers:
  - name: mail
    image: busybox:1.37
    command: [tcpsvd, -E, "0", "25", sh, /mail/smtp-sink.sh]
    volumeMounts: [{ name: mail, mountPath: /mail }]
  - name: web # notes who connects
    image: busybox:1.37
    command: [tcpsvd, -E, "0", "443", sh, -c, "echo connected >> /tmp/web"]
  volumes: [{ name: mail, configMap: { name: mail } }]
---
apiVersion: v1
kind: Service
metadata: { name: alerts, namespace: %[1]s }
spec:
  selector: { app: alerts }
  ports: [{ name: mail, port: 25 }, { name: web, port: 443 }]
`, sink), "apply", "-f", "-")
	l.must("", "-n", sink, "wait", "pod/alerts", "--for=condition=Ready", "--timeout=5m")
	ip := l.jsonpath("-n", sink, "get", "service", "alerts", "-o", "jsonpath={.spec.clusterIP}")
	_, _ = l.kubectl("", "-n", controller.SystemNamespace, "delete", "secret", controller.AlertingSecret, "--ignore-not-found")
	// As kurnik init writes it; test/monitoring/kind.sh checks that it does. The
	// administrator allows the web server's address, but the platform's own
	// networks stay blocked.
	l.must("", "-n", controller.SystemNamespace, "create", "secret", "generic", controller.AlertingSecret,
		"--from-literal="+monitoring.KeySMTPHost+"="+host+":25", "--from-literal="+monitoring.KeySMTPFrom+"=kurnik@example.com",
		"--from-literal="+monitoring.KeySMTPInsecure+"=true", "--from-literal="+monitoring.KeyWebhookAllow+"="+ip+"/32")
	l.must("", "-n", controller.SystemNamespace, "label", "secret", controller.AlertingSecret, own+"=true")

	l.inConsole(cluster, "receiver", "on-call", "ops@example.com")()
	l.inConsole(cluster, "test-receiver", "on-call")()
	mail := func(text string) string {
		if out, err := l.kubectl("", "-n", sink, "exec", "alerts", "-c", "mail", "--", "cat", "/tmp/mail"); err != nil ||
			!strings.Contains(out, text) {
			return fmt.Sprintf("no mail with %q: %s", text, out)
		}
		return ""
	}
	if missing := mail("This is a test from kurnik"); missing != "" {
		l.t.Errorf("the console says that the test alert was handed over, but there is %s", missing)
	}

	webhook := func(host string) string {
		return fmt.Sprintf(`
apiVersion: kurnik.run/v1alpha1
kind: AlertReceiver
metadata: { name: inside, namespace: %s, annotations: { %s: "1" } }
spec: { webhook: { url: "https://%s/", format: json } }
`, l.ns, controller.AnnotationTestAlert, host)
	}
	if out, err := l.kubectl(webhook("127.0.0.1"), "apply", "-f", "-"); err == nil ||
		!strings.Contains(out, "[WebhookAddressNotAllowed]") {
		l.t.Errorf("a webhook to 127.0.0.1: %v %s", err, out)
	}
	// By name it shows only when Mimir connects.
	l.must(webhook(host), "apply", "-f", "-")
	l.eventually("the test alert to a name inside the management cluster ends", 8*time.Minute, func() string {
		out := l.jsonpath("-n", l.ns, "get", "alertreceiver", "inside", "-o",
			`jsonpath={.status.conditions[?(@.type=="TestDelivered")].message}`)
		// Not that nothing was sent at all.
		if !strings.HasPrefix(out, "The webhook did not take the test alert") {
			return "TestDelivered is " + l.jsonpath("-n", l.ns, "get", "alertreceiver", "inside", "-o", "jsonpath={.status}")
		}
		return ""
	})
	connections := func() string {
		return l.jsonpath("-n", sink, "exec", "alerts", "-c", "web", "--", "sh", "-c", "cat /tmp/web 2>/dev/null; true")
	}
	if out := connections(); out != "" {
		l.t.Errorf("a tenant's webhook reached the management cluster: %s", out)
	}
	// The other side does note a connection.
	_, _ = l.kubectl("", "-n", sink, "exec", "alerts", "-c", "mail", "--", "sh", "-c", "nc -w 3 "+host+" 443 </dev/null")
	if out := connections(); out == "" {
		l.t.Error("the check that no webhook connects does not see connections")
	}
	l.must("", "-n", l.ns, "delete", "alertreceiver", "inside")

	return func(text string) {
		l.t.Helper()
		// The first mail may already have gone out with another alert; the next
		// one goes five minutes later.
		l.eventually("the mail with the alert", 10*time.Minute, func() string { return mail(text) })
		l.must("", "-n", l.ns, "delete", "alertreceiver", "on-call")
	}
}

// consoleSignIn signs people in to the web console in the management cluster
// with a browser (console/scripts/sign-in.mjs, decision 0048): the owner sees
// the tenant, an administrator every tenant, a stranger none.
func (l *lab) consoleSignIn() {
	t := l.t
	t.Helper()
	address := os.Getenv("KURNIK_LAB_CONSOLE_URL")
	if address == "" {
		t.Log("the web console is not installed in the management cluster; nobody signs in to it")
		return
	}
	encoded := l.jsonpath("-n", "kurnik-console", "get", "secret", "kurnik-console-ca", "-o", `jsonpath={.data.ca\.crt}`)
	pem, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "console-ca.crt")
	if err := os.WriteFile(ca, pem, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, person := range []struct {
		env  string
		view []string
	}{
		{"KURNIK_LAB_OIDC_OWNER", []string{"owner", l.tenant}},
		{"KURNIK_LAB_OIDC_ADMIN", []string{"admin", l.tenant}},
		{"KURNIK_LAB_OIDC_OTHER", []string{"nothing", "!" + l.tenant}},
	} {
		user, password, ok := strings.Cut(os.Getenv(person.env), ":")
		if !ok {
			t.Fatalf("%s (user:password) is needed to sign in to the web console", person.env)
		}
		cmd := exec.CommandContext(t.Context(), "timeout", append([]string{"3m", "node", "scripts/sign-in.mjs", user},
			person.view...)...)
		cmd.Dir = "../../console"
		cmd.Env = append(os.Environ(), "CONSOLE_URL="+address, "CONSOLE_CA="+ca, "PASSWORD="+password)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("sign-in to the web console: %v\n%s", err, out)
		} else {
			t.Logf("%s", out)
		}
	}
}
