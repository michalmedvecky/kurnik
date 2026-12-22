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
	"slices"
	"strings"
	"time"
)

// powerOffYAML is a pod that switches its node off at once, without a
// shutdown: the VM stays off, as after a crash.
const powerOffYAML = `apiVersion: v1
kind: Pod
metadata: {name: power-off-%[1]s}
spec:
  nodeName: %[2]s
  restartPolicy: Never
  tolerations: [{operator: Exists}]
  containers:
  - name: power-off
    image: nginx:1.29
    command: ["/bin/sh", "-c", "sleep 5; echo o > /proc/sysrq-trigger; sleep 600"]
    securityContext: {privileged: true}
`

// nodeFailureCheck switches a control-plane node off, then the only worker.
// The class's health checks must replace both without help. Two control-plane
// nodes keep the API; the workload of the lost worker comes back on the new
// one with the data of its volume. roll and smoke are the addresses of the
// services of rollYAML and smokeYAML.
func (l *lab) nodeFailureCheck(cluster, roll, smoke string, wl func(args ...string) (string, error)) {
	t := l.t
	t.Helper()
	before, _, err := l.machines(cluster)
	if err != nil {
		t.Fatal(err)
	}
	stdin := func(_ string, args ...string) (string, error) { return wl(args...) }
	lose := func(what, selector string) time.Duration {
		t.Helper()
		machine, node, _ := strings.Cut(l.jsonpath("-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster+","+selector,
			"-o", "jsonpath={.items[0].metadata.name} {.items[0].status.nodeRef.name}"), " ")
		if machine == "" || node == "" {
			t.Fatalf("no %s to lose: %q on node %q", what, machine, node)
		}
		file := t.TempDir() + "/power-off.yaml"
		if msg := writeFile(file, fmt.Sprintf(powerOffYAML, what, node)); msg != "" {
			t.Fatal(msg)
		}
		if out, err := wl("apply", "-f", file); err != nil {
			t.Fatalf("switching %s off: %v\n%s", node, err, out)
		}
		start := time.Now()
		l.eventually("node "+node+" is lost", 5*time.Minute, func() string {
			ready, err := wl("get", "node", node, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
			if err != nil || ready != "Unknown" {
				return "Ready is " + ready + " " + errText(err)
			}
			return ""
		})
		l.eventually("the lost "+what+" node is replaced", 25*time.Minute, func() string {
			if now, _, err := l.machines(cluster); err != nil || slices.Contains(now, machine) {
				return fmt.Sprintf("machines %v %s", now, errText(err))
			}
			return l.nodesAndMachines(cluster, len(before), stdin)
		})
		return time.Since(start).Round(time.Second)
	}

	endpoint := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
	stop, app, api := make(chan struct{}), make(chan []silence), make(chan []silence)
	go func() { app <- silencesOf(newConnections(), "http://"+roll, stop) }()
	go func() { api <- silencesOf(apiConnections(), "https://"+endpoint+":6443/readyz", stop) }()
	took := lose("control-plane", "cluster.x-k8s.io/control-plane")
	close(stop)
	appSilent, apiSilent := <-app, <-api
	measured(t, "a lost control-plane node was replaced in %s; silent meanwhile: API %s; application %s",
		took, silences(apiSilent), silences(appSilent))
	for _, s := range appSilent {
		if s.lasted() > maxSilence {
			t.Errorf("the application did not answer for %s although its node was not lost", s.lasted().Round(time.Second))
		}
	}
	for _, s := range apiSilent {
		if s.lasted() > time.Minute {
			t.Errorf("the API did not answer for %s with two of three control-plane nodes left", s.lasted().Round(time.Second))
		}
	}

	start := time.Now()
	took = lose("worker", "cluster.x-k8s.io/deployment-name")
	l.eventually("the workload of the lost worker is back with its data", 15*time.Minute, func() string {
		if _, err := httpGet("http://" + roll); err != nil {
			return err.Error()
		}
		body, err := httpGet("http://" + smoke)
		if err != nil || !strings.Contains(body, "kurnik-e2e") {
			return strings.TrimSpace(body) + " " + errText(err)
		}
		return ""
	})
	measured(t, "a lost worker was replaced in %s, its workload was back after %s", took, time.Since(start).Round(time.Second))
}
