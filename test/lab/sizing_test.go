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
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMonitoringSizing measures what managed monitoring costs on a real
// installation, for docs/monitoring-sizing.md. It is opt-in, and changes
// nothing but short-lived pods in kurnik-monitoring and, with load, a
// tenant and a Deployment in kurnik-system of its own. The tenant uses
// KURNIK_LAB_SUBNET: run it alone, not next to the other lab tests.
//
//	KURNIK_LAB_SIZING=1 go test -tags=lab ./test/lab/ -run TestMonitoringSizing -timeout 90m -v
//
// Part 1 reads every tenant with monitoring on: per cluster its nodes,
// active series and samples per second, and the collector's memory in the
// workload cluster (when the cluster's kubeconfig Secret is readable). Part
// 2 reads the management side: CPU and memory of Mimir, the object store
// and the gateway, and the bytes on their volumes. Part 3, only with
// KURNIK_LAB_SIZING_LOAD (comma-separated active series, e.g.
// 50000,100000), creates tenant e2e-sizing, pushes that many synthetic
// series every 60 s into its Mimir tenant with avalanche, holds each step
// KURNIK_LAB_SIZING_HOLD (default 8m) and reads part 2 again. A step that
// would take Mimir past the series it is sized for (kurnik init
// --monitoring-series) is not run: Mimir would run out of memory and every
// tenant's metrics would pause while it restarts. Then it
// deletes the tenant, whose finalizer deletes its data in Mimir. The
// figures are logged and written as tab-separated lines to
// KURNIK_LAB_SIZING_OUT (default sizing.tsv).
func TestMonitoringSizing(t *testing.T) {
	if os.Getenv("KURNIK_LAB_SIZING") == "" {
		t.Skip("set KURNIK_LAB_SIZING=1 (see the comment of TestMonitoringSizing)")
	}
	l := newLab(t)
	if l.jsonpath("-n", "kurnik-monitoring", "get", "deploy", "mimir", "--ignore-not-found", "-o", "name") == "" {
		t.Skip("managed monitoring is not installed")
	}
	path := os.Getenv("KURNIK_LAB_SIZING_OUT")
	if path == "" {
		path = "sizing.tsv"
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	record := func(fields ...any) {
		parts := make([]string, len(fields))
		for i, v := range fields {
			parts[i] = fmt.Sprint(v)
		}
		line := strings.Join(parts, "\t")
		t.Log(line)
		_, _ = fmt.Fprintln(f, line)
	}

	// 1. Real clusters.
	record("cluster", "tenant", "cluster", "nodes", "active_series", "samples_per_s", "agent_mem_mib", "ksm_mem_mib",
		"node_exporter_mem_mib_per_node")
	for _, tn := range l.monitoredTenants() {
		series := l.promVector(tn.id, `count by (cluster) ({__name__=~".+"})`)
		for cluster, n := range series {
			nodes := l.jsonpath("-n", "tenant-"+tn.name, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
				"--no-headers", "-o", "name")
			agent, ksm, nodeExp := l.collectorMemory("tenant-"+tn.name, cluster)
			// The collector scrapes every 60 s.
			record("cluster", tn.name, cluster, len(strings.Fields(nodes)), n, n/60, agent, ksm, nodeExp)
		}
	}

	// 2. The management side as it is.
	record("management", "load_series", "pod", "cpu_millicores", "mem_mib", "volume_mib")
	l.recordManagement(record, 0)

	// 3. Synthetic load.
	load := os.Getenv("KURNIK_LAB_SIZING_LOAD")
	if load == "" {
		return
	}
	hold := 8 * time.Minute
	if h := os.Getenv("KURNIK_LAB_SIZING_HOLD"); h != "" {
		if hold, err = time.ParseDuration(h); err != nil {
			t.Fatal(err)
		}
	}
	l.tenant, l.ns = "e2e-sizing", "tenant-e2e-sizing"
	var steps []int
	most := 0
	for s := range strings.SplitSeq(load, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 1000 {
			t.Fatalf("KURNIK_LAB_SIZING_LOAD: %q is not a series count of at least 1000", s)
		}
		steps = append(steps, n)
		most = max(most, n)
	}
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 1, memoryGiB: 1, diskGiB: 1, clusters: 0, metrics: {activeSeries: %[5]d, samplesPerSecond: %[6]d}}
  owners: ["group:%[1]s-owners"]
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage, most*2, most), "apply", "-f", "-")
	t.Cleanup(func() {
		// The load stops before the tenant goes: a last push after the
		// finalizer deleted the tenant's data would leave series behind.
		_, _ = l.kubectl("", "-n", "kurnik-system", "delete", "deploy", "kurnik-sizing-load", "--ignore-not-found")
		_, _ = l.kubectl("", "-n", "kurnik-system", "wait", "--for=delete", "pod", "-l", "app=kurnik-sizing-load",
			"--timeout=2m")
		if os.Getenv("KURNIK_LAB_KEEP") == "" {
			_, _ = l.kubectl("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
		}
	})
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	id := l.tenant + "_" + l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	l.eventually("Mimir limits of "+id, 3*time.Minute, func() string {
		if !strings.Contains(l.jsonpath("-n", "kurnik-monitoring", "get", "configmap", "kurnik-mimir-limits",
			"-o", "jsonpath={.data.runtime\\.yaml}"), id) {
			return "not in kurnik-mimir-limits yet"
		}
		return ""
	})
	capacity, _ := strconv.Atoi(l.jsonpath("-n", "kurnik-monitoring", "get", "deploy", "mimir",
		"-o", `jsonpath={.spec.template.metadata.annotations.kurnik\.run/monitoring-series}`))
	if capacity == 0 {
		capacity = 200000 // the default of kurnik init
	}
	loaded := 0
	for _, n := range steps {
		if dl, ok := t.Deadline(); ok && time.Until(dl) < hold+10*time.Minute {
			t.Logf("not enough time left for the step of %d series; stopping", n)
			break
		}
		others := mimirSeries(l.mimirMetrics()) - loaded
		if others+n > capacity {
			t.Logf("step of %d series skipped: with the %d series of the other tenants Mimir would hold more than "+
				"the %d it is sized for (kurnik init --monitoring-series)", n, others, capacity)
			break
		}
		l.sizingLoad(id, n)
		loaded = n
		start := time.Now()
		l.eventually(fmt.Sprintf("%d series in Mimir", n), 5*time.Minute, func() string {
			if got := tenantSeries(l.mimirMetrics(), id); got < n*95/100 {
				return fmt.Sprintf("%d series", got)
			}
			return ""
		})
		time.Sleep(time.Until(start.Add(hold)))
		l.recordManagement(record, n)
	}
}

type monitoredTenant struct{ name, id string }

// monitoredTenants lists the tenants with managed monitoring on.
func (l *lab) monitoredTenants() []monitoredTenant {
	var list struct {
		Items []struct {
			Metadata struct{ Name, UID string }
			Spec     struct {
				Quota struct {
					Metrics struct{ ActiveSeries *int64 }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(l.must("", "get", "tenants", "-o", "json")), &list); err != nil {
		l.t.Fatal(err)
	}
	var out []monitoredTenant
	for _, t := range list.Items {
		if s := t.Spec.Quota.Metrics.ActiveSeries; s != nil && *s > 0 {
			out = append(out, monitoredTenant{t.Metadata.Name, t.Metadata.Name + "_" + t.Metadata.UID})
		}
	}
	return out
}

// mimirMetrics reads Mimir's own metrics.
func (l *lab) mimirMetrics() string {
	code, body := l.mimirCall("GET", "/metrics", "-", "")
	if code != 200 {
		return ""
	}
	return body
}

// mimirSeries is the series Mimir holds in memory, of all tenants.
func mimirSeries(metrics string) int {
	for line := range strings.SplitSeq(metrics, "\n") {
		if v, ok := strings.CutPrefix(line, "cortex_ingester_memory_series "); ok {
			f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return int(f)
		}
	}
	return 0
}

// tenantSeries is a tenant's active series in Mimir.
func tenantSeries(metrics, id string) int {
	for line := range strings.SplitSeq(metrics, "\n") {
		name, labels, v, ok := parseSample(line)
		if ok && name == "cortex_ingester_active_series" && labels["user"] == id {
			return int(v)
		}
	}
	return 0
}

// promVector runs an instant query in a tenant's Mimir and returns the
// value per cluster label ("" for a result without one).
func (l *lab) promVector(tenant, query string) map[string]int {
	code, body := l.mimirCall("GET", "/prometheus/api/v1/query?query="+url.QueryEscape(query), tenant, "")
	if code != 200 {
		l.t.Errorf("query %s for %s: HTTP %d %s", query, tenant, code, body)
		return nil
	}
	var res struct {
		Data struct {
			Result []struct {
				Metric map[string]string
				Value  []any
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		l.t.Errorf("query %s: %v", query, err)
		return nil
	}
	out := map[string]int{}
	for _, r := range res.Data.Result {
		if len(r.Value) == 2 {
			s, _ := r.Value[1].(string)
			v, _ := strconv.ParseFloat(s, 64)
			out[r.Metric["cluster"]] = int(v + 0.5)
		}
	}
	return out
}

// collectorMemory returns the memory in MiB of a workload cluster's
// Prometheus agent, kube-state-metrics, and node-exporter per node, or
// "-" when the cluster cannot be read.
func (l *lab) collectorMemory(ns, cluster string) (agent, ksm, nodeExporter string) {
	agent, ksm, nodeExporter = "-", "-", "-"
	kubeconfig := l.jsonpath("-n", ns, "get", "secret", cluster+"-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
	if !strings.Contains(kubeconfig, "apiVersion") {
		return
	}
	file := l.t.TempDir() + "/kubeconfig"
	if msg := writeFile(file, kubeconfig); msg != "" {
		return
	}
	kubectl := func(args ...string) (string, error) { return runKubectl(file, args...) }
	pods, err := podResources(kubectl, "kurnik-monitoring", 0)
	if err != nil {
		l.t.Logf("cluster %s: %v", cluster, err)
		return
	}
	var nodeExp, nodes int
	for name, r := range pods {
		switch {
		case strings.Contains(name, "node-exporter"):
			nodeExp += r.memMiB
			nodes++
		case strings.Contains(name, "kube-state-metrics"):
			ksm = strconv.Itoa(r.memMiB)
		case strings.HasPrefix(name, "kurnik-metrics-"):
			agent = strconv.Itoa(r.memMiB)
		}
	}
	if nodes > 0 {
		nodeExporter = strconv.Itoa(nodeExp / nodes)
	}
	return
}

// recordManagement records CPU and memory of the monitoring pods on the
// management cluster and the bytes on Mimir's and the object store's
// volumes.
func (l *lab) recordManagement(record func(...any), load int) {
	pods, err := podResources(func(args ...string) (string, error) { return l.kubectl("", args...) },
		"kurnik-monitoring", 30*time.Second)
	if err != nil {
		l.t.Errorf("resources of kurnik-monitoring: %v", err)
		return
	}
	for name, r := range pods {
		volume := "-"
		switch {
		case strings.HasPrefix(name, "mimir-"):
			volume = l.volumeMiB("mimir-data", name, 10001)
		case strings.HasPrefix(name, "seaweedfs-"):
			volume = l.volumeMiB("seaweedfs-data", name, 10002)
		}
		record("management", load, name, r.cpuMillicores, r.memMiB, volume)
	}
}

type podResource struct{ memMiB, cpuMillicores int }

// podResources reads every node's kubelet resource metrics (no
// metrics-server needed; the management cluster has none) and returns per
// pod of the namespace its working-set memory and, when window > 0, its
// CPU over that window.
func podResources(kubectl func(...string) (string, error), ns string, window time.Duration) (map[string]podResource, error) {
	nodesOut, err := kubectl("get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil, fmt.Errorf("listing nodes: %v %s", err, nodesOut)
	}
	nodes := strings.Fields(nodesOut)
	read := func() (map[string]float64, map[string]float64, error) {
		mem, cpu := map[string]float64{}, map[string]float64{}
		for _, n := range nodes {
			out, err := kubectl("get", "--raw", "/api/v1/nodes/"+n+"/proxy/metrics/resource")
			if err != nil {
				return nil, nil, fmt.Errorf("resource metrics of node %s: %v", n, err)
			}
			for line := range strings.SplitSeq(out, "\n") {
				name, labels, value, ok := parseSample(line)
				if !ok || labels["namespace"] != ns || labels["container"] == "" {
					continue
				}
				switch name {
				case "container_memory_working_set_bytes":
					mem[labels["pod"]] += value
				case "container_cpu_usage_seconds_total":
					cpu[labels["pod"]] += value
				}
			}
		}
		return mem, cpu, nil
	}
	mem, cpu0, err := read()
	if err != nil {
		return nil, err
	}
	out := map[string]podResource{}
	for pod, m := range mem {
		out[pod] = podResource{memMiB: int(m / (1 << 20))}
	}
	if window > 0 {
		time.Sleep(window)
		_, cpu1, err := read()
		if err != nil {
			return nil, err
		}
		for pod, r := range out {
			r.cpuMillicores = int((cpu1[pod] - cpu0[pod]) / window.Seconds() * 1000)
			out[pod] = r
		}
	}
	return out, nil
}

// parseSample reads one line of the Prometheus text format.
func parseSample(line string) (name string, labels map[string]string, value float64, ok bool) {
	if line == "" || strings.HasPrefix(line, "#") {
		return "", nil, 0, false
	}
	open, end := strings.IndexByte(line, '{'), strings.LastIndexByte(line, '}')
	if open < 0 || end < open {
		return "", nil, 0, false
	}
	name, labels = line[:open], map[string]string{}
	for kv := range strings.SplitSeq(line[open+1:end], ",") {
		k, v, found := strings.Cut(kv, "=")
		if found {
			labels[k] = strings.Trim(v, `"`)
		}
	}
	f := strings.Fields(line[end+1:])
	if len(f) == 0 {
		return "", nil, 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return name, labels, v, err == nil
}

// volumeMiB measures a PersistentVolumeClaim of kurnik-monitoring with du,
// from a pod on the node of the pod that uses it, as the user that owns
// the files (the namespace enforces the restricted pod security level).
func (l *lab) volumeMiB(claim, user string, uid int) string {
	node := l.jsonpath("-n", "kurnik-monitoring", "get", "pod", user, "-o", "jsonpath={.spec.nodeName}")
	pod := fmt.Sprintf("kurnik-sizing-du-%d", time.Now().UnixNano()%1000000)
	spec, _ := json.Marshal(map[string]any{"spec": map[string]any{
		"nodeName": node, "restartPolicy": "Never",
		"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": uid, "runAsGroup": uid,
			"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
		"containers": []any{map[string]any{"name": "du", "image": "busybox:1.37", "command": []string{"du", "-sm", "/v"},
			"volumeMounts":    []any{map[string]any{"name": "v", "mountPath": "/v", "readOnly": true}},
			"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []string{"ALL"}}}}},
		"volumes": []any{map[string]any{"name": "v", "persistentVolumeClaim": map[string]any{"claimName": claim, "readOnly": true}}},
	}})
	if out, err := l.kubectl("", "-n", "kurnik-monitoring", "run", pod, "--restart=Never", "--image=busybox:1.37",
		"--overrides="+string(spec)); err != nil {
		l.t.Logf("measuring %s: %v %s", claim, err, out)
		return "-"
	}
	defer func() { _, _ = l.kubectl("", "-n", "kurnik-monitoring", "delete", "pod", pod, "--wait=false") }()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if p := l.jsonpath("-n", "kurnik-monitoring", "get", "pod", pod, "-o", "jsonpath={.status.phase}"); p == "Succeeded" || p == "Failed" {
			break
		}
		time.Sleep(3 * time.Second)
	}
	// du's total is the last line; errors about single files come before it.
	logs := l.jsonpath("-n", "kurnik-monitoring", "logs", pod)
	f := strings.Fields(logs[strings.LastIndex(logs, "\n")+1:])
	if len(f) != 2 || f[1] != "/v" {
		l.t.Logf("measuring %s: du printed %q", claim, logs)
		return "-"
	}
	return f[0]
}

// sizingLoad runs (or resizes) avalanche in kurnik-system, the namespace
// besides the gateway that reaches Mimir, pushing n gauges every 60 s, like
// a collector, into the Mimir tenant id.
func (l *lab) sizingLoad(id string, n int) {
	l.must(fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata: {name: kurnik-sizing-load, namespace: kurnik-system}
spec:
  replicas: 1
  selector: {matchLabels: {app: kurnik-sizing-load}}
  template:
    metadata: {labels: {app: kurnik-sizing-load}}
    spec:
      automountServiceAccountToken: false
      securityContext: {runAsNonRoot: true, runAsUser: 65534, seccompProfile: {type: RuntimeDefault}}
      containers:
      - name: avalanche
        image: quay.io/prometheuscommunity/avalanche:v0.7.0
        args: [--gauge-metric-count=%[2]d, --series-count=1000, --label-count=10, --series-interval=0,
          --metric-interval=0, --value-interval=60, --remote-url=http://mimir.kurnik-monitoring.svc:9009/api/v1/push,
          --remote-tenant=%[1]s, --remote-write-interval=60s, --remote-requests-count=-1, --remote-batch-size=2000,
          --remote-concurrency-limit=8, --no-remote-out-of-order]
        securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
`, id, n/1000), "apply", "-f", "-")
	l.must("", "-n", "kurnik-system", "rollout", "status", "deploy/kurnik-sizing-load", "--timeout=5m")
}

func runKubectl(kubeconfig string, args ...string) (string, error) {
	out, err := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...).CombinedOutput()
	return string(out), err
}

func TestSizingParseSample(t *testing.T) {
	name, labels, v, ok := parseSample(`container_memory_working_set_bytes{container="mimir",namespace="kurnik-monitoring",pod="mimir-7d9",} 5.36870912e+08 1766224000000`)
	if !ok || name != "container_memory_working_set_bytes" || labels["pod"] != "mimir-7d9" || v != 536870912 {
		t.Fatalf("got %q %v %v %v", name, labels, v, ok)
	}
	if _, _, _, ok := parseSample("# HELP x y"); ok {
		t.Fatal("a comment parsed as a sample")
	}
}

func TestSizingMimirSeries(t *testing.T) {
	m := "# HELP x\ncortex_ingester_memory_series 1234\ncortex_ingester_active_series{user=\"a_1\"} 77\n"
	if mimirSeries(m) != 1234 || tenantSeries(m, "a_1") != 77 || tenantSeries(m, "b") != 0 {
		t.Fatalf("%d %d", mimirSeries(m), tenantSeries(m, "a_1"))
	}
}
