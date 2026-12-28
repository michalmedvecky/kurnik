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
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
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
	l.inConsole(cluster, "alert", alert)()
	// The queries of the load are the console's own; both charts are read alike.
	l.inConsole(cluster, "load", "% now")()
	if code, out := l.mimirCall("DELETE", path, tenant, ""); code != 202 {
		l.t.Errorf("deleting the alert's rule: %d %s", code, out)
	}
}
