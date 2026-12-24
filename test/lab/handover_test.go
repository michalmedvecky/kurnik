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
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxSilence is how long a LoadBalancer address may not answer while the
// node that announces it is replaced. Without the hand-over it was silent for
// 30 to 40 seconds (issue #176).
const maxSilence = 8 * time.Second

const rollYAML = `apiVersion: apps/v1
kind: Deployment
metadata: {name: roll}
spec:
  replicas: 2
  selector: {matchLabels: {app: roll}}
  template:
    metadata: {labels: {app: roll}}
    spec:
      containers:
      - name: web
        image: nginx:1.29
        readinessProbe: {httpGet: {port: 80}}
        # Out of the endpoints before it stops.
        lifecycle: {preStop: {sleep: {seconds: 5}}}
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: roll}
spec: {minAvailable: 1, selector: {matchLabels: {app: roll}}}
---
apiVersion: v1
kind: Service
metadata: {name: roll}
spec: {type: LoadBalancer, selector: {app: roll}, ports: [{port: 80}]}
`

// addressHandoverCheck replaces the cluster's only worker, which announces
// every LoadBalancer address, as an upgrade does: the new one first. An
// address with a second replica behind it must keep answering, and the
// workload of step 4 must come back on the new node.
func (l *lab) addressHandoverCheck(cluster, smoke string, wl func(string, ...string) (string, error)) {
	t := l.t
	if out, err := wl(rollYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("roll workload: %v\n%s", err, out)
	}
	var addr string
	l.eventually("the address of service roll answers", 5*time.Minute, func() string {
		if addr, _ = wl("", "get", "svc", "roll", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}"); addr == "" {
			return "no address"
		}
		if out, err := wl("", "rollout", "status", "deploy/roll", "--timeout=5s"); err != nil {
			return out
		}
		if _, err := httpGet("http://" + addr); err != nil {
			return err.Error()
		}
		return ""
	})
	selector := "cluster.x-k8s.io/cluster-name=" + cluster + ",cluster.x-k8s.io/deployment-name"
	old := l.jsonpath("-n", l.ns, "get", "machines", "-l", selector, "-o", "jsonpath={.items[*].metadata.name}")
	if old == "" || strings.Contains(old, " ") {
		t.Fatalf("want one worker before the rollout, got %q", old)
	}

	stop, done := make(chan struct{}), make(chan time.Duration)
	go func() { done <- longestSilence("http://"+addr, stop) }()
	pool := l.must("", "-n", l.ns, "get", "machinedeployments", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
		"-o", "name")
	l.must("", "-n", l.ns, "patch", strings.TrimSpace(pool), "--type=merge",
		"-p", `{"spec":{"rollout":{"after":"`+time.Now().UTC().Format(time.RFC3339)+`"}}}`)
	var settled time.Duration
	l.eventually("the worker is replaced", 20*time.Minute, func() string {
		if settled == 0 {
			settled = l.settledAfter(selector, old)
		}
		now := l.jsonpath("-n", l.ns, "get", "machines", "-l", selector,
			"-o", `jsonpath={range .items[*]}{.metadata.name}={.status.phase} {end}`)
		if strings.Contains(now, old) || !strings.HasSuffix(now, "=Running") || strings.Contains(now, " ") {
			return now
		}
		return ""
	})
	// What comes late, comes by then.
	time.Sleep(time.Minute)
	close(stop)
	l.networkAnswersCheck(wl)
	// Sooner than nodeSettle, or later than settleGiveUp, it goes without.
	t.Logf("the new worker took addresses %s after it was Ready", settled)
	if settled < 45*time.Second || settled >= 4*time.Minute {
		t.Error("the operator let the new worker take addresses without an answer from Cilium")
	}
	silent := <-done
	t.Logf("address %s: longest silence %s", addr, silent.Round(100*time.Millisecond))
	if silent > maxSilence {
		t.Errorf("address %s did not answer for %s while its node was replaced; want at most %s",
			addr, silent.Round(time.Second), maxSilence)
	}
	l.eventually("the workload with a volume is back on the new node", 10*time.Minute, func() string {
		body, err := httpGet("http://" + smoke)
		if err != nil || !strings.Contains(body, "kurnik-e2e") {
			return strings.TrimSpace(body) + " " + errText(err)
		}
		return ""
	})
	if out, err := wl(rollYAML, "delete", "--wait=true", "-f", "-"); err != nil {
		t.Errorf("deleting the roll workload: %v\n%s", err, out)
	}
}

// settledAfter is how long the node of the worker that is not old has been
// Ready, when the operator lets it take addresses; 0 before.
func (l *lab) settledAfter(selector, old string) time.Duration {
	out := l.jsonpath("-n", l.ns, "get", "machines", "-l", selector, "-o", `jsonpath={range .items[*]}{.metadata.name}=`+
		`{.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-settled}={.status.conditions[?(@.type=="NodeReady")].lastTransitionTime} {end}`)
	for _, m := range strings.Fields(out) {
		f := strings.Split(m, "=")
		if len(f) != 3 || f[0] == old {
			continue
		}
		// The label's value is the time at which the operator set it.
		at, err := strconv.ParseInt(f[1], 10, 64)
		if ready, notReady := time.Parse(time.RFC3339, f[2]); err == nil && notReady == nil {
			return time.Unix(at, 0).Sub(ready)
		}
	}
	return 0
}

// networkAnswersCheck asks the workers what the operator asks before it lets
// one take addresses (etcdsnapshot.NodeNetworkUp). When it never gets an
// answer the operator only waits longer, so nothing else would tell.
func (l *lab) networkAnswersCheck(wl func(string, ...string) (string, error)) {
	l.eventually("Cilium's health port on the workers answers through the API", 2*time.Minute, func() string {
		out, err := wl("", "get", "nodes", "-l", "!node-role.kubernetes.io/control-plane", "-o", "jsonpath={.items[*].metadata.name}")
		if err != nil || out == "" {
			return "nodes: " + out + " " + errText(err)
		}
		for _, node := range strings.Fields(out) {
			if out, err := wl("", "get", "--raw", "/api/v1/nodes/http:"+node+":4240/proxy/hello"); err != nil {
				return node + ": " + out + " " + errText(err)
			}
		}
		return ""
	})
}

// longestSilence asks url twice a second until stop is closed and returns
// the longest time between two answers.
func longestSilence(url string, stop <-chan struct{}) time.Duration {
	return longestSilenceOf(newConnections(), url, stop)
}

// newConnections is a client that connects anew for each request.
func newConnections() http.Client {
	return http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
}

func longestSilenceOf(c http.Client, url string, stop <-chan struct{}) time.Duration {
	longest := time.Duration(0)
	for _, s := range silencesOf(c, url, stop) {
		longest = max(longest, s.lasted())
	}
	return longest
}

// silence is a time in which an address did not answer.
type silence struct{ from, to time.Time }

func (s silence) lasted() time.Duration { return s.to.Sub(s.from) }

// silences names those of 3 seconds and more, with the times, to compare them
// with what else happened.
func silences(all []silence) string {
	var long []string
	for _, s := range all {
		if s.lasted() >= 3*time.Second {
			long = append(long, fmt.Sprintf("%s for %s", s.from.UTC().Format(time.TimeOnly), s.lasted().Round(time.Second)))
		}
	}
	if len(long) == 0 {
		return "never for 3s"
	}
	return strings.Join(long, ", ")
}

// silencesOf asks url twice a second until stop is closed and returns the
// times between two answers.
func silencesOf(c http.Client, url string, stop <-chan struct{}) (all []silence) {
	last := time.Now()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return append(all, silence{last, time.Now()})
		case <-tick.C:
			resp, err := c.Get(url)
			if err != nil {
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				now := time.Now()
				all = append(all, silence{last, now})
				last = now
			}
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
