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
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// otherRemoteWrite is the owner's own endpoint the check sets; nothing
// needs to answer there (documentation address).
const otherRemoteWrite = "http://192.0.2.1:9/api/v1/write"

// monitoringChecks checks the cluster's metrics collector (contract
// monitoring.md, section 5) when managed monitoring is installed with an
// address: the agent scrapes the API server, writes to the gateway with the
// cluster's token without refusals, and a change of metricsRemoteWrite
// reaches the running agent.
func (l *lab) monitoringChecks(cluster string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	gw := l.jsonpath("-n", "kurnik-monitoring", "get", "configmap", "kurnik-monitoring-gateway",
		"--ignore-not-found", "-o", "jsonpath={.data.url}")
	if gw == "" {
		// Without --ignore-not-found, kubectl's NotFound message once
		// passed for an address (installation with --monitoring=false).
		l.t.Log("managed monitoring is not installed; collector checks skipped")
		return
	}
	// kurnik init writes both (contract monitoring.md); the operator
	// writes no credential without them.
	tls := l.jsonpath("-n", "kurnik-monitoring", "get", "secret", "kurnik-monitoring-gateway-tls",
		"--ignore-not-found", "-o", "jsonpath={.metadata.name}")
	if !strings.HasPrefix(gw, "https://") || tls == "" {
		l.t.Errorf("managed monitoring is incomplete: gateway address %q, TLS secret %q", gw, tls)
		return
	}
	agent := func(path string) string {
		out, err := wl("", "-n", "kurnik-monitoring", "exec", "deploy/kurnik-metrics", "-c", "prometheus", "--",
			"wget", "-qO-", "http://localhost:9090"+path)
		if err != nil {
			return ""
		}
		return out
	}
	l.eventually("the cluster's monitoring credential", 5*time.Minute, func() string {
		out, _ := wl("", "-n", "kurnik-monitoring", "get", "secret", "kurnik-monitoring",
			"-o", "go-template={{.data.url | base64decode}}")
		if strings.TrimSpace(out) != gw {
			return "credential url is " + out
		}
		return ""
	})
	l.eventually("the agent scrapes the API server and writes to the gateway", 10*time.Minute, func() string {
		var targets struct {
			Data struct {
				ActiveTargets []struct {
					ScrapePool string `json:"scrapePool"`
					Health     string `json:"health"`
				} `json:"activeTargets"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(agent("/api/v1/targets")), &targets)
		up, down := map[string]int{}, map[string]int{}
		for _, t := range targets.Data.ActiveTargets {
			if t.Health == "up" {
				up[t.ScrapePool]++
			} else {
				down[t.ScrapePool]++
			}
		}
		// The kubelet jobs verify each kubelet's serving certificate.
		for _, job := range []string{"kubelet", "cadvisor"} {
			if down[job] > 0 {
				return fmt.Sprintf("%d targets of job %s down (serving certificate not signed or not trusted?)", down[job], job)
			}
		}
		for _, job := range []string{"apiserver", "kubelet", "cadvisor", "node-exporter", "kube-state-metrics"} {
			if up[job] == 0 {
				return "no healthy target in job " + job
			}
		}
		// Set only after the gateway accepted a batch: a send that fails
		// on the network, TLS or a 5xx is retried and counts as sent.
		push := gw + "/api/v1/push"
		if ts := remoteCounter(agent("/metrics"), "prometheus_remote_storage_queue_highest_sent_timestamp_seconds",
			push); ts == 0 {
			return "the gateway accepted no samples at " + push
		}
		return ""
	})
	if failed := remoteCounter(agent("/metrics"), "prometheus_remote_storage_samples_failed_total",
		gw+"/api/v1/push"); failed > 0 {
		l.t.Errorf("the gateway refused %v samples of the cluster's agent", failed)
	}

	// A change of metricsRemoteWrite reaches the running agent.
	if strings.Contains(agent("/api/v1/status/config"), otherRemoteWrite) {
		l.t.Fatalf("the agent already writes to %s", otherRemoteWrite)
	}
	add := `[{"op":"add","path":"/spec/topology/variables/-","value":` +
		`{"name":"metricsRemoteWrite","value":{"url":"` + otherRemoteWrite + `"}}}]`
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p", add)
	l.eventually("the agent writes to the endpoint set in metricsRemoteWrite", 5*time.Minute, func() string {
		if !strings.Contains(agent("/api/v1/status/config"), otherRemoteWrite) {
			return "agent configuration lacks " + otherRemoteWrite
		}
		return ""
	})
	tenant := l.tenant + "_" + l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	// The operator reports the tenant's quota and its pools into its
	// metrics (contract section 7a), which the quota and pool alerts use.
	quota := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.spec.quota.vcpus}")
	l.eventually("the platform's figures reach the tenant's metrics", 5*time.Minute, func() string {
		for _, q := range []string{`kurnik_tenant_quota{job="kurnik-platform",resource="vcpus"}`,
			`kurnik_tenant_reserved{job="kurnik-platform",resource="vcpus"}`,
			`kurnik_pool_replicas{job="kurnik-platform",cluster="` + cluster + `"}`,
			// Both controllers, ccm and csi.
			`count(kurnik_cluster_controller_available{job="kurnik-platform",cluster="` + cluster + `"} == 1) == 2`,
			`kurnik_cluster_machines{job="kurnik-platform",cluster="` + cluster + `",phase="Running"}`} {
			code, out := l.mimirCall("GET", "/prometheus/api/v1/query?query="+url.QueryEscape(q), tenant, "")
			var res struct {
				Data struct {
					Result []struct {
						Value []any `json:"value"`
					} `json:"result"`
				} `json:"data"`
			}
			if code != 200 || json.Unmarshal([]byte(out), &res) != nil || len(res.Data.Result) == 0 ||
				len(res.Data.Result[0].Value) != 2 {
				return fmt.Sprintf("%s: %d %.200s", q, code, out)
			}
			if strings.HasPrefix(q, "kurnik_tenant_quota") && res.Data.Result[0].Value[1] != quota {
				return fmt.Sprintf("%s is %v, the Tenant's quota %s", q, res.Data.Result[0].Value[1], quota)
			}
		}
		return ""
	})
}

// mimirCall sends a request to Mimir as the platform does, from a pod in
// kurnik-system (the only namespace besides the gateway that reaches it),
// and returns the status and body.
func (l *lab) mimirCall(method, path, tenant, body string) (int, string) {
	l.t.Helper()
	pod := fmt.Sprintf("mimir-probe-%d", time.Now().UnixNano()%1000000)
	args := []string{"-s", "--max-time", "20", "-X", method, "-H", "X-Scope-OrgID: " + tenant,
		"-H", "X-Mimir-Ruler-Override-Namespace-Protection: kurnik-platform", "-w", "\n%{http_code}",
		"http://mimir.kurnik-monitoring.svc:9009" + path}
	if body != "" {
		args = append(args, "-H", "Content-Type: application/yaml", "--data-binary", body)
	}
	spec, _ := json.Marshal(map[string]any{"spec": map[string]any{
		"restartPolicy":   "Never",
		"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 100, "seccompProfile": map[string]any{"type": "RuntimeDefault"}},
		"containers": []any{map[string]any{"name": pod, "image": "curlimages/curl:8.11.1", "args": args,
			"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []string{"ALL"}}}}},
	}})
	l.must("", "-n", "kurnik-system", "run", pod, "--restart=Never", "--image=curlimages/curl:8.11.1",
		"--overrides="+string(spec))
	defer func() { _, _ = l.kubectl("", "-n", "kurnik-system", "delete", "pod", pod, "--wait=false") }()
	l.eventually("Mimir probe "+method+" "+path, 3*time.Minute, func() string {
		phase := l.jsonpath("-n", "kurnik-system", "get", "pod", pod, "-o", "jsonpath={.status.phase}")
		if phase != "Succeeded" && phase != "Failed" {
			return "pod is " + phase
		}
		return ""
	})
	out := strings.TrimSpace(l.must("", "-n", "kurnik-system", "logs", pod))
	i := strings.LastIndex(out, "\n")
	code, _ := strconv.Atoi(out[i+1:])
	return code, out[:max(i, 0)]
}

// monitoringData puts rules and an Alertmanager configuration into the
// tenant's Mimir and returns a check, for after the tenant is gone, that
// they and the tenant's blocks were deleted (contract monitoring.md,
// section 6).
func (l *lab) monitoringData() func() {
	l.t.Helper()
	if _, err := l.kubectl("", "get", "namespace", "kurnik-monitoring"); err != nil {
		l.t.Log("managed monitoring is not installed; tenant data deletion not checked")
		return func() {}
	}
	tenant := l.tenant + "_" + l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	// The platform's default alerts are there (contract section 7). After
	// `kurnik restore` Mimir starts empty, and the operator, which may find
	// it not up yet, writes them again a minute later.
	l.eventually("the platform's default alerts are in Mimir", 3*time.Minute, func() string {
		code, out := l.mimirCall("GET", "/prometheus/config/v1/rules/kurnik-platform", tenant, "")
		if code != 200 || !strings.Contains(out, monitoring.PlatformRuleGroup) {
			return fmt.Sprintf("the tenant's platform rules lack %s: %d %.200s", monitoring.PlatformRuleGroup, code, out)
		}
		return ""
	})
	// ... and Mimir's ruler evaluates them without errors.
	l.eventually("the platform rules evaluate", 5*time.Minute, func() string {
		code, out := l.mimirCall("GET", "/prometheus/api/v1/rules", tenant, "")
		var res struct {
			Data struct {
				Groups []struct {
					Name  string
					Rules []struct{ Name, Health, LastError string }
				}
			}
		}
		if code != 200 || json.Unmarshal([]byte(out), &res) != nil {
			return fmt.Sprintf("rules API: %d %.200s", code, out)
		}
		for _, g := range res.Data.Groups {
			if g.Name != monitoring.PlatformRuleGroup {
				continue
			}
			for _, rule := range g.Rules {
				if rule.Health != "ok" || rule.LastError != "" {
					return fmt.Sprintf("rule %s: health %q %s", rule.Name, rule.Health, rule.LastError)
				}
			}
			return ""
		}
		return "group " + monitoring.PlatformRuleGroup + " not evaluated yet"
	})
	group := "name: e2e\nrules:\n- record: e2e:up\n  expr: vector(1)\n"
	for _, ns := range []string{"team", "kurnik-platform"} {
		if code, out := l.mimirCall("POST", "/prometheus/config/v1/rules/"+ns, tenant, group); code != 202 {
			l.t.Fatalf("rule group in %s: %d %s", ns, code, out)
		}
	}
	am := "alertmanager_config: |\n  route: {receiver: e2e}\n  receivers: [{name: e2e}]\n"
	if code, out := l.mimirCall("POST", "/api/v1/alerts", tenant, am); code != 201 {
		l.t.Fatalf("Alertmanager configuration: %d %s", code, out)
	}
	return func() {
		l.t.Helper()
		if code, out := l.mimirCall("GET", "/prometheus/config/v1/rules", tenant, ""); code != 404 &&
			(code != 200 || strings.TrimSpace(out) != "{}") {
			l.t.Errorf("rule groups of the deleted tenant: %d %s", code, out)
		}
		if code, out := l.mimirCall("GET", "/api/v1/alerts", tenant, ""); code != 404 {
			l.t.Errorf("Alertmanager configuration of the deleted tenant: %d %s", code, out)
		}
		if code, out := l.mimirCall("GET", "/compactor/delete_tenant_status", tenant, ""); code != 200 ||
			!strings.Contains(out, tenant) {
			l.t.Errorf("deletion status of the deleted tenant: %d %s", code, out)
		}
		if out := l.jsonpath("get", "events", "-A", "--field-selector", "involvedObject.kind=Tenant,involvedObject.name="+
			l.tenant+",reason=MonitoringDataDeleted", "-o", "name"); out == "" {
			l.t.Errorf("no MonitoringDataDeleted event for tenant %s", l.tenant)
		}
	}
}

// remoteCounter sums a remote-storage metric of one remote-write URL in
// Prometheus text exposition.
func remoteCounter(metrics, name, url string) float64 {
	sum := 0.0
	s := bufio.NewScanner(strings.NewReader(metrics))
	s.Buffer(make([]byte, 1<<20), 1<<20)
	for s.Scan() {
		line := s.Text()
		if !strings.HasPrefix(line, name+"{") || !strings.Contains(line, `url="`+url+`"`) {
			continue
		}
		f := strings.Fields(line)
		if v, err := strconv.ParseFloat(f[len(f)-1], 64); err == nil {
			sum += v
		}
	}
	return sum
}
