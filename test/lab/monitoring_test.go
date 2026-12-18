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
	"strconv"
	"strings"
	"time"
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
		"-o", "jsonpath={.data.url}")
	if gw == "" {
		l.t.Log("managed monitoring is not installed with an address; collector checks skipped")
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
		up := map[string]int{}
		for _, t := range targets.Data.ActiveTargets {
			if t.Health == "up" {
				up[t.ScrapePool]++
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
}

// monitoringDataDeleted checks, after the tenant is gone, that Mimir
// deleted its data (contract monitoring.md, section 6).
func (l *lab) monitoringDataDeleted() {
	l.t.Helper()
	if _, err := l.kubectl("", "get", "namespace", "kurnik-monitoring"); err != nil {
		return
	}
	out := l.jsonpath("get", "events", "-A", "--field-selector",
		"involvedObject.kind=Tenant,involvedObject.name="+l.tenant+",reason=MonitoringDataDeleted", "-o", "name")
	if out == "" {
		l.t.Errorf("no MonitoringDataDeleted event for tenant %s", l.tenant)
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
