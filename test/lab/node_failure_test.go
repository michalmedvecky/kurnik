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
	"crypto/rand"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// powerOffYAML is a pod that switches its node off at once, without a
// shutdown: the VM stays off, as after a crash. It is in kube-system because the
// other namespaces refuse privileged pods.
const powerOffYAML = `apiVersion: v1
kind: Pod
metadata: {name: power-off-%[1]s, namespace: kube-system}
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

// restartSilence is how long an address may not answer when the node that
// announces it restarts without a warning. Some requests go on to the pods of
// that node until Kubernetes sees that it is gone.
const restartSilence = 30 * time.Second

// workerRestartCheck restarts the worker that announces the address of service
// roll, at once as a crash does. Another worker must take the address over, and
// the first must not take it back before its network works.
func (l *lab) workerRestartCheck(roll string, wl func(args ...string) (string, error)) {
	t := l.t
	t.Helper()
	// One pod on each worker: with both on the node that restarts, nothing is
	// left that could answer, whoever announces the address.
	const spread = `{"spec": {"strategy": {"rollingUpdate": {"maxSurge": 0, "maxUnavailable": 1}},
		"template": {"spec": {"affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [
			{"topologyKey": "kubernetes.io/hostname", "labelSelector": {"matchLabels": {"app": "roll"}}}]}}}}}}`
	if out, err := wl("patch", "deployment", "roll", "-p", spread); err != nil {
		t.Fatalf("spreading the pods of roll: %v\n%s", err, out)
	}
	if out, err := wl("rollout", "status", "deploy/roll", "--timeout=5m"); err != nil {
		t.Fatalf("spreading the pods of roll: %v\n%s", err, out)
	}
	l.eventually("roll has a pod on each worker", 2*time.Minute, func() string {
		out, err := wl("get", "pods", "-l", "app=roll", "-o", "jsonpath={.items[*].spec.nodeName}")
		if on := strings.Fields(out); err != nil || len(on) != 2 || on[0] == on[1] {
			return out + " " + errText(err)
		}
		return ""
	})
	announcer := func() string {
		out, _ := wl("get", "servicel2statuses", "-A", "-o",
			`jsonpath={range .items[?(@.status.serviceName=="roll")]}{.status.node}{end}`)
		return out
	}
	node := announcer()
	boot := func() string {
		out, _ := wl("get", "node", node, "-o", "jsonpath={.status.nodeInfo.bootID}")
		return out
	}
	old := boot()
	if old == "" {
		t.Errorf("which node announces service roll: %q", node)
		return
	}
	file := t.TempDir() + "/restart.yaml"
	if msg := writeFile(file, strings.Replace(fmt.Sprintf(powerOffYAML, "restart", node), "echo o >", "echo b >", 1)); msg != "" {
		t.Fatal(msg)
	}
	stop, app := make(chan struct{}), make(chan []silence)
	go func() { app <- silencesOf(newConnections(), "http://"+roll, stop) }()
	if out, err := wl("apply", "-f", file); err != nil {
		t.Fatalf("restarting %s: %v\n%s", node, err, out)
	}
	l.eventually("node "+node+" has restarted", 10*time.Minute, func() string {
		ready, _ := wl("get", "node", node, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
		if now := boot(); now == "" || now == old || ready != "True" {
			return fmt.Sprintf("Ready is %s, boot %s, was %s", ready, now, old)
		}
		return ""
	})
	// The address may come back to it now.
	time.Sleep(2 * time.Minute)
	close(stop)
	silent := <-app
	measured(t, "a worker that announced an address restarted; the address was silent: %s; it is announced by the same node again: %t",
		silences(silent), announcer() == node)
	for _, s := range silent {
		if s.lasted() > restartSilence {
			t.Errorf("the application did not answer for %s when a worker restarted; want at most %s", s.lasted().Round(time.Second), restartSilence)
		}
	}
	_, _ = wl("delete", "--wait=false", "--ignore-not-found", "-f", file)
}

// nodeFailureCheck switches a control-plane node off, then the only worker.
// The class's health checks must replace both without help. Two control-plane
// nodes keep the API; the workload of the lost worker comes back on the new
// one with the data of its volume. roll and smoke are the addresses of the
// services of rollYAML and smokeYAML, marker is what markVolume wrote.
func (l *lab) nodeFailureCheck(cluster, roll, smoke, marker string, wl func(args ...string) (string, error)) {
	t := l.t
	t.Helper()
	before, _, err := l.machines(cluster)
	if err != nil {
		t.Fatal(err)
	}
	stdin := func(_ string, args ...string) (string, error) { return wl(args...) }
	// lose switches off the node that is preferred, if it is one of those.
	lose := func(what, selector, preferred string) time.Duration {
		t.Helper()
		machine, node := "", ""
		for line := range strings.Lines(l.jsonpath("-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster+","+selector,
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.nodeRef.name}{"\n"}{end}`)) {
			if f := strings.Fields(line); len(f) == 2 && (node == "" || f[1] == preferred) {
				machine, node = f[0], f[1]
			}
		}
		if node == "" {
			t.Fatalf("no %s to lose", what)
		}
		if preferred != "" && node != preferred {
			t.Errorf("%q, which should be lost, is no %s node", preferred, what)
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
	// The one that has the API's address, so that another must take it over.
	holder, err := wl("-n", "kube-system", "get", "lease", "plndr-cp-lock", "-o", "jsonpath={.spec.holderIdentity}")
	if err != nil {
		t.Errorf("who has the API's address: %v %s", err, holder)
	}
	took := lose("control-plane", "cluster.x-k8s.io/control-plane", holder)
	close(stop)
	appSilent, apiSilent := <-app, <-api
	measured(t, "a lost control-plane node was replaced in %s; silent meanwhile: API %s; application %s",
		took, silences(apiSilent), silences(appSilent))
	for _, s := range appSilent {
		if s.lasted() > maxSilence {
			t.Errorf("the application did not answer for %s although its node was not lost", s.lasted().Round(time.Second))
		}
	}
	l.explainAPISilences(apiSilent, 6*time.Second, wl)
	if os.Getenv("SPIKE_LOSS") != "" {
		return
	}
	for _, s := range apiSilent {
		if s.lasted() > time.Minute {
			t.Errorf("the API did not answer for %s with two of three control-plane nodes left", s.lasted().Round(time.Second))
		}
	}

	start := time.Now()
	took = lose("worker", "cluster.x-k8s.io/deployment-name", "")
	l.eventually("the workload of the lost worker is back with its data", 15*time.Minute, func() string {
		if _, err := httpGet("http://" + roll); err != nil {
			return err.Error()
		}
		return volumeKept(smoke, marker)
	})
	measured(t, "a lost worker was replaced in %s, its workload was back after %s", took, time.Since(start).Round(time.Second))
}

// markVolume writes something onto the volume of smokeYAML's pod that nothing
// writes again; the pod itself writes its page at every start.
func markVolume(t *testing.T, wl func(args ...string) (string, error)) string {
	t.Helper()
	marker := rand.Text()
	if out, err := wl("exec", "deploy/smoke", "--", "sh", "-c", "echo "+marker+" > /usr/share/nginx/html/marker && sync"); err != nil {
		t.Fatalf("writing to the volume: %v\n%s", err, out)
	}
	return marker
}

// volumeKept says what is wrong if the volume lacks the marker.
func volumeKept(address, marker string) string {
	body, err := httpGet("http://" + address + "/marker")
	if err != nil || strings.TrimSpace(body) != marker {
		return fmt.Sprintf("the volume's marker: %.100q %s", body, errText(err))
	}
	return ""
}
