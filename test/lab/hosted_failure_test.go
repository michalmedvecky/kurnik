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
	"sync"
	"testing"
	"time"
)

// What the hosted cluster's checks may take on the CI runner. The numbers
// measured are logged as "measured: ...", for issue 159.
const (
	podLossGap  = 30 * time.Second
	etcdLossGap = 3 * time.Minute
	upgradeGap  = 30 * time.Second
	loadObjects = 1500
	loadReaders = 8
)

// probe asks the cluster's API every half second until stop is called, which
// returns the longest time without an answer and how many requests failed.
func probe(wl func(string, ...string) (string, error)) (stop func() (longest time.Duration, failed int)) {
	done, finished := make(chan struct{}), make(chan struct{})
	longest, failed := time.Duration(0), 0
	go func() {
		defer close(finished)
		last := time.Now()
		for {
			// A read from etcd, not only a sign of life.
			_, err := wl("", "get", "configmap", "kube-root-ca.crt", "-n", "default", "-o", "name", "--request-timeout=3s")
			if now := time.Now(); err == nil {
				longest, last = max(longest, now.Sub(last)), now
			} else {
				failed++
			}
			select {
			case <-done:
				longest = max(longest, time.Since(last))
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() (time.Duration, int) {
		close(done)
		<-finished
		return longest, failed
	}
}

func measured(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("measured: "+format, args...)
}

// gapWithin runs f with the probe on and checks the API's longest silence.
func gapWithin(t *testing.T, what string, limit time.Duration, wl func(string, ...string) (string, error), f func()) {
	t.Helper()
	stop := probe(wl)
	stopped := false
	defer func() { // f may end the test
		if !stopped {
			stop()
		}
	}()
	f()
	time.Sleep(10 * time.Second)
	gap, failed := stop()
	stopped = true
	measured(t, "%s: the API was silent for at most %s, %d requests failed", what, gap.Round(100*time.Millisecond), failed)
	if gap > limit {
		t.Errorf("%s: the API was silent for %s, more than %s", what, gap, limit)
	}
}

// hostedReady waits until two replicas and the etcd are ready, none of them
// one of the pods named in old, which were deleted.
func (l *lab) hostedReady(old string) {
	l.t.Helper()
	l.eventually("hosted control plane whole again", 10*time.Minute, func() string {
		out := l.jsonpath("-n", l.ns, "get", "pods", "-l", "kamaji.clastix.io/name", "-o",
			`jsonpath={range .items[*]}{.metadata.uid} {.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}`) + "\n" +
			l.jsonpath("-n", l.ns, "get", "pods", "-l", "app.kubernetes.io/name=etcd", "-o",
				`jsonpath={range .items[*]}{.metadata.uid} {.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}`)
		if strings.Count(out, " True") != 3 || strings.Contains(out, "False") || old != "" && strings.Contains(out, old) {
			return out
		}
		return ""
	})
}

// hostedLossChecks deletes a control plane pod by force, then the only etcd member,
// without grace, and measures how long the API is away. What was written
// before must still be there.
func (l *lab) hostedLossChecks(wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	if out, err := wl("", "create", "configmap", "before-loss"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, c := range []struct {
		what, selector string
		limit          time.Duration
	}{
		{"deletion of a control plane pod", "kamaji.clastix.io/name", podLossGap},
		{"deletion of the etcd pod", "app.kubernetes.io/name=etcd", etcdLossGap},
	} {
		l.hostedReady("")
		name, uid, _ := strings.Cut(l.jsonpath("-n", l.ns, "get", "pods", "-l", c.selector, "-o",
			"jsonpath={.items[0].metadata.name} {.items[0].metadata.uid}"), " ")
		gapWithin(t, c.what, c.limit, wl, func() {
			l.must("", "-n", l.ns, "delete", "pod", name, "--grace-period=0", "--force")
			l.hostedReady(uid)
		})
	}
	l.hostedStopCheck(wl)
	if out, err := wl("", "get", "configmap", "before-loss"); err != nil {
		t.Errorf("written before the loss, gone after it: %v %s", err, out)
	}
}

// hostedStopCheck stops a control plane pod in the ordinary way, as an upgrade
// does. Pods reach the API through the Service kubernetes, whose endpoint must
// stay: a server that is asked to stop, unlike one that is killed, takes its
// address out of there, and both share one.
func (l *lab) hostedStopCheck(wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	l.hostedReady("")
	name, uid, _ := strings.Cut(l.jsonpath("-n", l.ns, "get", "pods", "-l", "kamaji.clastix.io/name", "-o",
		"jsonpath={.items[0].metadata.name} {.items[0].metadata.uid}"), " ")
	stop, result := make(chan struct{}), make(chan [2]int, 1)
	end := sync.OnceFunc(func() { close(stop) })
	defer end()
	go func() {
		asked, empty := 0, 0
		for {
			// Without an answer the API is away for this moment, which is not the question.
			out, err := wl("", "-n", "default", "get", "endpointslice", "kubernetes", "--request-timeout=2s",
				"-o", "jsonpath={.endpoints[*].addresses[*]}")
			if err == nil {
				asked++
				if out == "" {
					empty++
				}
			}
			select {
			case <-stop:
				result <- [2]int{asked, empty}
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	l.must("", "-n", l.ns, "delete", "pod", name)
	l.hostedReady(uid)
	time.Sleep(15 * time.Second)
	end()
	r := <-result
	measured(t, "stop of a control plane pod: the endpoint of the Service kubernetes was missing in %d of %d reads", r[1], r[0])
	if r[1] > 0 || r[0] < 20 {
		t.Errorf("pods cannot reach the API while the Service kubernetes has no endpoint: missing in %d of %d reads", r[1], r[0])
	}
}

// hostedLoadCheck fills the cluster with objects of about 10 KiB and lists
// them all from several clients at once, and measures what the control plane
// takes from the management host. Its limits must hold: nothing is killed.
func (l *lab) hostedLoadCheck(wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	l.hostedReady("")
	idle := l.hostedMemory()
	restarts := l.hostedRestarts()
	if out, err := wl("", "create", "namespace", "load"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	pad := strings.Repeat("kurnik load ", 850)
	start := time.Now()
	const batch = 100
	for from := 0; from < loadObjects; from += batch {
		var b strings.Builder
		for i := from; i < from+batch; i++ {
			fmt.Fprintf(&b, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: load-%d, namespace: load}\ndata: {pad: %q}\n---\n", i, pad)
		}
		if out, err := wl(b.String(), "create", "-f", "-"); err != nil {
			t.Fatalf("load: %v %.300s", err, out)
		}
	}
	measured(t, "%d ConfigMaps of 10 KiB written in %s", loadObjects, time.Since(start).Round(time.Second))
	busy := map[string]int64{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	lists, failed := 0, 0
	until := time.Now().Add(time.Minute)
	for range loadReaders {
		wg.Go(func() {
			for time.Now().Before(until) {
				_, err := wl("", "get", "--raw", "/api/v1/namespaces/load/configmaps")
				mu.Lock()
				lists++
				if err != nil {
					failed++
				}
				mu.Unlock()
			}
		})
	}
	for time.Now().Before(until) {
		for k, v := range l.hostedMemory() {
			busy[k] = max(busy[k], v)
		}
		time.Sleep(5 * time.Second)
	}
	wg.Wait()
	for _, k := range []string{"control plane", "etcd"} {
		measured(t, "%s memory, all its pods: %d MiB before, %d MiB at most under load", k, idle[k]>>20, busy[k]>>20)
		if idle[k] == 0 || busy[k] == 0 {
			t.Errorf("no memory numbers of the %s", k)
		}
	}
	measured(t, "%d clients listed 15 MiB %d times in a minute, %d failed", loadReaders, lists, failed)
	if failed > lists/20 {
		t.Errorf("%d of %d lists failed", failed, lists)
	}
	if now := l.hostedRestarts(); now != restarts {
		t.Errorf("containers of the control plane restarted under load: %s, before %s", now, restarts)
	}
	if out, err := wl("", "delete", "namespace", "load", "--timeout=5m"); err != nil {
		t.Errorf("%v %s", err, out)
	}
}

// hostedRestarts lists the pods of the control plane and their restarts.
func (l *lab) hostedRestarts() string {
	const format = `jsonpath={range .items[*]}{.metadata.name}:{.status.containerStatuses[*].restartCount} {end}`
	return l.jsonpath("-n", l.ns, "get", "pods", "-l", "kamaji.clastix.io/name", "-o", format) + " " +
		l.jsonpath("-n", l.ns, "get", "pods", "-l", "app.kubernetes.io/name=etcd", "-o", format)
}

// hostedMemory is the working set of the control plane's pods and of the
// etcd, from the management cluster's kubelet.
func (l *lab) hostedMemory() map[string]int64 {
	node := l.jsonpath("get", "nodes", "-o", "jsonpath={.items[0].metadata.name}")
	out, err := l.kubectl("", "get", "--raw", "/api/v1/nodes/"+node+"/proxy/stats/summary")
	var stats struct {
		Pods []struct {
			PodRef struct{ Name, Namespace string }
			Memory struct{ WorkingSetBytes int64 }
		}
	}
	if err != nil || json.Unmarshal([]byte(out), &stats) != nil {
		return nil
	}
	sum := map[string]int64{}
	for _, p := range stats.Pods {
		switch {
		case p.PodRef.Namespace != l.ns:
		case strings.HasSuffix(p.PodRef.Name, "-etcd-0"):
			sum["etcd"] += p.Memory.WorkingSetBytes
		case strings.HasPrefix(p.PodRef.Name, "app-cp-"):
			sum["control plane"] += p.Memory.WorkingSetBytes
		}
	}
	return sum
}

// hostedUpgradeCheck upgrades the control plane to a newer version while the
// pool stays, as Cluster API's defer-upgrade allows. Nodes and the
// LoadBalancer must not notice. Then the pool follows, when the installation
// has node templates of that version (KURNIK_LAB_UPGRADE_TO).
func (l *lab) hostedUpgradeCheck(lb string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	to := upgradeTo()
	if to == "" {
		to = "v1.36.8"
	}
	l.hostedReady("")
	start := time.Now()
	gapWithin(t, "upgrade of the control plane to "+to, upgradeGap, wl, func() {
		l.must("", "-n", l.ns, "patch", "cluster", "app", "--type=json", "-p", `[
			{"op":"add","path":"/spec/topology/workers/machineDeployments/0/metadata","value":
				{"annotations":{"topology.cluster.x-k8s.io/defer-upgrade":""}}},
			{"op":"replace","path":"/spec/topology/version","value":"`+to+`"}]`)
		l.eventually("hosted control plane at "+to, 10*time.Minute, func() string {
			out, err := wl("", "get", "--raw", "/version")
			images := l.jsonpath("-n", l.ns, "get", "pods", "-l", "kamaji.clastix.io/name", "-o", "jsonpath={.items[*].spec.containers[*].image}")
			if err != nil || !strings.Contains(out, `"`+to+`"`) || strings.Contains(images, "v1.36.7") {
				return fmt.Sprintf("%v %s", err, images)
			}
			return ""
		})
		l.hostedReady("")
	})
	measured(t, "upgrade of the control plane took %s", time.Since(start).Round(time.Second))
	// Logs need the Konnectivity agents connected to the new replicas.
	l.eventually("nodes, LoadBalancer and kubectl logs after the upgrade", 3*time.Minute, func() string {
		if out, err := wl("", "get", "nodes", "--no-headers"); err != nil || strings.Count(out, " Ready ") != 2 || strings.Count(out, "v1.36.7") != 2 {
			return fmt.Sprintf("nodes: %v %s", err, out)
		}
		if body, err := httpGet("http://" + lb); err != nil || !strings.Contains(body, "kurnik-e2e") {
			return fmt.Sprintf("LoadBalancer: %v %q", err, body)
		}
		if out, err := wl("", "logs", "deploy/smoke", "--tail=1"); err != nil {
			return fmt.Sprintf("logs: %v %s", err, out)
		}
		return ""
	})
	if upgradeTo() == "" {
		return
	}
	old, _ := wl("", "get", "nodes", "-o", "name")
	if out, err := wl("", "exec", "deploy/smoke", "--", "sh", "-c", "echo "+l.tenant+" > /usr/share/nginx/html/kept && sync"); err != nil {
		t.Fatalf("writing to the volume: %v %s", err, out)
	}
	start = time.Now()
	gapWithin(t, "upgrade of two workers to "+to, upgradeGap, wl, func() {
		l.must("", "-n", l.ns, "patch", "cluster", "app", "--type=json", "-p",
			`[{"op":"remove","path":"/spec/topology/workers/machineDeployments/0/metadata"}]`)
		l.nodesAt(to, 2, strings.Fields(old), 30*time.Minute, wl)
	})
	measured(t, "upgrade of two workers took %s", time.Since(start).Round(time.Second))
	l.upgradedWorkChecks(lb, wl)
}
