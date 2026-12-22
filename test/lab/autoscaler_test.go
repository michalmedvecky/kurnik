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
	"strings"
	"time"
)

const (
	burstPool   = "burst"
	burstLabel  = "node.cluster.x-k8s.io/pool"
	bounds      = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-"
	unneeded    = "cluster.x-k8s.io/autoscaling-options-scaledownunneededtime"
	capacityCPU = "capacity.cluster-autoscaler.kubernetes.io/cpu"
)

// Two pods of which one fits on a node of the pool: the second asks for more
// than the pool's maximum.
const burstYAML = `apiVersion: apps/v1
kind: Deployment
metadata: {name: burst}
spec:
  replicas: 2
  selector: {matchLabels: {app: burst}}
  template:
    metadata: {labels: {app: burst}}
    spec:
      nodeSelector: {node.cluster.x-k8s.io/pool: burst}
      terminationGracePeriodSeconds: 0
      containers:
      - {name: pause, image: registry.k8s.io/pause:3.10, resources: {requests: {cpu: 1200m}}}
`

// autoscalerCheck adds a pool with a minimum of 0 and a maximum of 1 to the
// running cluster and lets a workload scale it up and back down. The user
// sets nothing but the bounds, a label for the nodes and, to keep the test
// short, how long a node must be unneeded. The autoscaler takes no node away
// for 10 minutes after it added one, so this takes about a quarter of an hour.
func (l *lab) autoscalerCheck(cluster string, wl func(string, ...string) (string, error)) {
	t := l.t
	// Room for the pool: two machines (its maximum and one of a rollout) of
	// 2 vCPUs, 2 GiB and 20 GiB beside what the cluster reserves.
	l.must("", "patch", "tenant", l.tenant, "--type=merge", "-p", `{"spec":{"quota":{"vcpus":16,"memoryGiB":28,"diskGiB":250}}}`)
	pool, _ := json.Marshal([]any{map[string]any{"op": "add", "path": "/spec/topology/workers/machineDeployments/-",
		"value": map[string]any{"class": "worker", "name": burstPool,
			"metadata": map[string]any{
				"labels":      map[string]string{burstLabel: burstPool},
				"annotations": map[string]string{bounds + "min-size": "0", bounds + "max-size": "1"}},
			"variables": map[string]any{"overrides": []any{map[string]any{"name": "workerSize",
				"value": map[string]int{"vcpus": 2, "memoryGiB": 2, "diskGiB": 20}}}}}}})
	l.eventually("the pool is accepted", 2*time.Minute, func() string {
		if out, err := l.kubectl("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p", string(pool)); err != nil {
			return out // the raised quota may not be seen yet
		}
		return ""
	})
	selector := "cluster.x-k8s.io/cluster-name=" + cluster + ",topology.cluster.x-k8s.io/deployment-name=" + burstPool
	md := func(path string) string {
		return l.jsonpath("-n", l.ns, "get", "machinedeployment", "-l", selector, "-o", "jsonpath={.items[*]"+path+"}")
	}
	dotted := func(key string) string { return ".metadata.annotations." + strings.ReplaceAll(key, ".", `\.`) }
	autoscaler := cluster + "-autoscaler"
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("autoscaler log:\n%s", l.jsonpath("-n", l.ns, "logs", "deployment/"+autoscaler, "--tail=40"))
		}
	})
	// Rights it lacks show in its log only. It may start before its rights
	// reach the workload cluster, so what it lacked in its first minutes does
	// not count when a later line of the same kind is missing.
	seen := map[string]int{}
	lacksNoRight := func() {
		t.Helper()
		now := map[string]int{}
		log, err := l.kubectl("", "-n", l.ns, "logs", "deployment/"+autoscaler, "--tail=-1")
		if err != nil || log == "" {
			t.Errorf("reading the autoscaler's log: %v %.300s", err, log)
			return
		}
		for line := range strings.Lines(log) {
			if _, what, ok := strings.Cut(line, " cannot "); ok && strings.Contains(line, "forbidden") {
				now[strings.TrimSpace(what)]++
			}
		}
		t.Logf("refused to the autoscaler so far: %v", now)
		for what, n := range now {
			if before, ok := seen[what]; len(seen) > 0 && (!ok || n > before) {
				t.Errorf("the autoscaler cannot %s", what)
			}
		}
		seen = now
		seen["checked"] = 0
	}
	l.eventually("the pool starts at zero with its capacity", 3*time.Minute, func() string {
		if r, c := md(".spec.replicas"), md(dotted(capacityCPU)); r != "0" || c != "2" {
			return fmt.Sprintf("replicas %q, capacity %q", r, c)
		}
		return ""
	})
	l.must("", "-n", l.ns, "rollout", "status", "deployment/"+autoscaler, "--timeout=5m")

	// Up, to the maximum and not past it.
	if out, err := wl(burstYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("burst workload: %v\n%s", err, out)
	}
	l.eventually("the pool grew from zero", 5*time.Minute, func() string {
		if r := md(".spec.replicas"); r != "1" {
			return "replicas " + r
		}
		return ""
	})
	l.eventually("a pod runs on the new node", 15*time.Minute, func() string {
		out, _ := wl("", "get", "deployment", burstPool, "-o", "jsonpath={.status.readyReplicas}")
		if out != "1" {
			return "ready pods: " + out
		}
		return ""
	})

	lacksNoRight()
	// The pod and its restarts: another pod starts a log of its own.
	pod := func() string {
		return l.jsonpath("-n", l.ns, "get", "pods",
			"-l", "app.kubernetes.io/name=cluster-autoscaler,app.kubernetes.io/instance="+cluster,
			"-o", `jsonpath={range .items[*]}{.metadata.uid} restarts {.status.containerStatuses[*].restartCount}{"\n"}{end}`)
	}
	first := pod()
	if first == "" {
		t.Error("the autoscaler has no pod")
	}

	// A change of the topology leaves the autoscaler's size alone.
	path := ""
	for i, name := range strings.Fields(l.jsonpath("-n", l.ns, "get", "cluster", cluster,
		"-o", "jsonpath={.spec.topology.workers.machineDeployments[*].name}")) {
		if name == burstPool {
			path = fmt.Sprintf("/spec/topology/workers/machineDeployments/%d", i)
		}
	}
	if path == "" {
		t.Fatal("the cluster lost its pool " + burstPool)
	}
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p",
		`[{"op":"add","path":"`+path+`/metadata/annotations/`+strings.ReplaceAll(unneeded, "/", "~1")+`","value":"1m"}]`)
	l.eventually("the change reaches the pool", 3*time.Minute, func() string {
		if v := md(dotted(unneeded)); v != "1m" {
			return "annotation " + v
		}
		return ""
	})
	time.Sleep(time.Minute)
	if r, c := md(".spec.replicas"), md(dotted(capacityCPU)); r != "1" || c != "2" {
		t.Errorf("after a change of the topology and with a pod too many the pool has replicas %q, capacity %q; want 1 and 2", r, c)
	}
	// Its account cannot go past the maximum either.
	if out, err := l.kubectl("", "-n", l.ns, "scale", "machinedeployment", md(".metadata.name"), "--replicas=3",
		"--as=system:serviceaccount:"+l.ns+":kurnik-autoscaler"); err == nil || !strings.Contains(out, "[OverPoolMaximum]") {
		t.Errorf("scaling past the maximum as the autoscaler: %v %s", err, out)
	}

	// And back.
	if out, err := wl("", "delete", "deployment", burstPool); err != nil {
		t.Fatalf("deleting the burst workload: %v\n%s", err, out)
	}
	l.eventually("the pool is back at zero", 25*time.Minute, func() string {
		if r := md(".spec.replicas"); r != "0" {
			return "replicas " + r
		}
		return ""
	})
	l.eventually("its machines are gone", 10*time.Minute, func() string {
		return l.jsonpath("-n", l.ns, "get", "machines", "-l", selector, "-o", "name")
	})
	lacksNoRight()

	// A raised minimum adds a node with no pod waiting for one.
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p",
		`[{"op":"add","path":"`+path+`/metadata/annotations/`+strings.ReplaceAll(bounds+"min-size", "/", "~1")+`","value":"1"}]`)
	l.eventually("the pool grew to its minimum", 5*time.Minute, func() string {
		if r := md(".spec.replicas"); r != "1" {
			return "replicas " + r
		}
		return ""
	})

	lacksNoRight()
	if last := pod(); last != first {
		t.Errorf("the autoscaler was replaced or restarted, so its log is not whole: %q, was %q", last, first)
	}

	// Without the pool the autoscaler goes too.
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=json", "-p", `[{"op":"remove","path":"`+path+`"}]`)
	l.eventually("the pool and the autoscaler are removed", 5*time.Minute, func() string {
		return md(".metadata.name") + l.jsonpath("-n", l.ns, "get", "deployment,secret", "-o", "name", "--ignore-not-found",
			"--field-selector=metadata.name="+autoscaler)
	})
}
