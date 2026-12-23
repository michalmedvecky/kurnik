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
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
)

// TestEtcdRestore backs up and restores the etcd of a cluster with
// KURNIK_LAB_CONTROL_PLANES control-plane nodes (decision 0039): first while
// it works, then after most of its etcd members have lost their data, which is
// what a restore is for.
func TestEtcdRestore(t *testing.T) {
	if os.Getenv("KURNIK_LAB_ETCD_RESTORE") != "1" {
		t.Skip("set KURNIK_LAB_ETCD_RESTORE=1; the lifecycle test restores a cluster with one control-plane node")
	}
	l := newLab(t)
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 24, memoryGiB: 48, diskGiB: 400, clusters: 1}
  owners: ["group:%[5]s"]
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
      loadBalancerAddresses: [%[3]s.200-%[3]s.219]
    snat: true
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage, l.owners), "apply", "-f", "-")
	if os.Getenv("KURNIK_LAB_KEEP") == "" {
		t.Cleanup(l.deleteTenant)
	}
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	start := time.Now()
	for n := 1; time.Since(start) < 75*time.Minute; n++ {
		l.createOnce(fmt.Sprintf("a%d", n))
	}
}

// createOnce makes a cluster, waits for its address and deletes it.
func (l *lab) createOnce(cluster string) {
	t := l.t
	l.must(l.clusterFile(cluster, 1), "apply", "-f", "-")
	kubectl := l.workload(cluster)
	file := t.TempDir() + "/smoke.yaml"
	if msg := writeFile(file, smokeYAML); msg != "" {
		t.Fatal(msg)
	}
	l.eventually("the API takes the workload", 25*time.Minute, func() string {
		out, err := kubectl("apply", "-f", file)
		if err != nil {
			return out
		}
		return ""
	})
	l.eventually("all machines run", 40*time.Minute, func() string {
		m, all, err := l.machines(cluster)
		if err != nil || !all || len(m) != controlPlanes(t)+1 {
			return fmt.Sprintf("machines %v (%v)", m, err)
		}
		return ""
	})
	running, missing := time.Now(), "?"
	for time.Since(running) < 15*time.Minute && missing != "" {
		addr, _ := kubectl("get", "svc", "smoke", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
		_, err := httpGet("http://" + addr)
		if missing = errText(err); missing != "" {
			time.Sleep(5 * time.Second)
		}
	}
	if missing != "" {
		show := func(title string, args ...string) {
			out, err := kubectl(args...)
			var keep []string
			for line := range strings.Lines(out + errText(err)) {
				if strings.Contains(line, "start reconcile") || strings.Contains(line, "end reconcile") {
					continue
				}
				keep = append(keep, line[:min(len(line), 330)])
			}
			text := strings.Join(keep, "")
			if len(text) > 60000 {
				text = text[:30000] + "\n...\n" + text[len(text)-30000:]
			}
			fmt.Printf("\n::error title=%s::%s\n", title, strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(text))
		}
		worker := l.jsonpath("-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster+",!cluster.x-k8s.io/control-plane",
			"-o", "jsonpath={.items[0].status.nodeRef.name}")
		speaker, _ := kubectl("-n", "metallb-system", "get", "pods", "--field-selector", "spec.nodeName="+worker, "-o", "jsonpath={.items[0].metadata.name}")
		show("speaker", "-n", "metallb-system", "logs", speaker)
		show("speaker before", "-n", "metallb-system", "logs", "--previous", speaker)
		show("metallb", "-n", "metallb-system", "get", "pods,l2advertisements,ipaddresspools,servicel2statuses,configurationstates,events", "-o", "yaml")
		show("workload", "get", "pods,svc,endpointslices,pvc,events", "-o", "wide")
		show("nodes", "get", "nodes", "-o", "yaml")
		show("neighbours", "get", "pods", "-A", "-o", "wide")
		t.Fatalf("%s: no answer in 15m0s: %s", cluster, missing)
	}
	measured(t, "%s answered %s after its machines ran", cluster, time.Since(running).Round(time.Second))
	l.must("", "-n", l.ns, "delete", "cluster", cluster, "--wait=true", "--timeout=15m")
}

// loseEtcdYAML is a pod that takes etcd's data away from one node, as a
// broken disk does. It waits first: the pods of all nodes have to start while
// the API still works, also when they have to pull the image.
const loseEtcdYAML = `---
apiVersion: v1
kind: Pod
metadata: {name: lose-etcd-%d, namespace: kube-system, labels: {app: lose-etcd}}
spec:
  nodeName: %s
  restartPolicy: Never
  tolerations: [{operator: Exists}]
  containers:
  - name: lose
    image: nginx:1.29
    command: ["/bin/sh", "-c", "sleep 180; rm /manifests/etcd.yaml; rm -rf /etcd/member; sleep 15; rm -rf /etcd/member"]
    volumeMounts: [{name: etcd, mountPath: /etcd}, {name: manifests, mountPath: /manifests}]
  volumes:
  - {name: etcd, hostPath: {path: /var/lib/etcd, type: Directory}}
  - {name: manifests, hostPath: {path: /etc/kubernetes/manifests, type: Directory}}
`

// etcdLossCheck takes most of the cluster's etcd members away for good, so
// that its API is dead, and brings the cluster back from its newest snapshot.
func (l *lab) etcdLossCheck(cluster string, wl func(stdin string, args ...string) (string, error)) {
	t := l.t
	t.Helper()
	snapshots := func() []kurnikv1.EtcdSnapshot {
		var list kurnikv1.EtcdSnapshotList
		if err := json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "etcdsnapshots", "-o", "json")), &list); err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(list.Items, func(s kurnikv1.EtcdSnapshot) bool { return s.Spec.ClusterName != cluster })
	}
	address, err := wl("", "get", "svc", "smoke", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
	if err != nil || address == "" {
		t.Fatalf("the workload's address: %v %q", err, address)
	}
	// Not kubectl wait: that waits in vain for a pod which goes just then.
	l.eventually("the workload has one pod, no old one from before the restores", 5*time.Minute, func() string {
		pods, err := wl("", "get", "pods", "-l", "app=smoke", "-o",
			`jsonpath={range .items[*]}{.metadata.name} {.status.phase} {.metadata.deletionTimestamp}{"\n"}{end}`)
		if f := strings.Fields(pods); err != nil || len(f) != 2 || f[1] != "Running" {
			return errText(err) + " " + pods
		}
		return ""
	})
	// Taken only now: a snapshot from before the pod was replaced brings the old
	// pod back, and then the application restarts whatever its address does.
	newest := l.freshSnapshot(cluster)
	podNow := func() string {
		out, err := wl("", "get", "pods", "-l", "app=smoke", "-o",
			`jsonpath={range .items[*]}{.metadata.name} on {.spec.nodeName}, running since {.status.containerStatuses[0].state.running.startedAt}; {end}`)
		return out + errText(err)
	}
	podBefore := podNow()
	if out, err := wl("", "create", "configmap", "after-the-snapshot"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	nodes, err := wl("", "get", "nodes", "-l", "node-role.kubernetes.io/control-plane", "-o", "jsonpath={.items[*].metadata.name}")
	names := strings.Fields(nodes)
	if err != nil || len(names) != controlPlanes(t) {
		t.Fatalf("control-plane nodes: %v %s", err, nodes)
	}
	lost := names[:len(names)/2+1]
	pods := ""
	for i, n := range lost {
		pods += fmt.Sprintf(loseEtcdYAML, i, n)
	}
	if out, err := wl(pods, "apply"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := wl("", "-n", "kube-system", "wait", "pod", "-l", "app=lose-etcd", "--for=condition=Ready", "--timeout=170s"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	endpoint := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
	stop, app, api := make(chan struct{}), make(chan []silence), make(chan []silence)
	go func() { app <- silencesOf(newConnections(), "http://"+address, stop) }()
	go func() { api <- silencesOf(apiConnections(), "https://"+endpoint+":6443/readyz", stop) }()
	silent := 0
	l.eventually("the API is dead", 10*time.Minute, func() string {
		if _, err := wl("", "get", "namespace", "default", "--request-timeout=5s"); err == nil {
			silent = 0
			return "it still answers"
		}
		if silent++; silent < 4 {
			return "it may come back"
		}
		return ""
	})
	t.Logf("etcd is gone from %s", strings.Join(lost, ", "))

	start := time.Now()
	b, err := exec.CommandContext(t.Context(), "timeout", "40m", "kurnik", "cluster", "restore", cluster, "--tenant", l.tenant,
		"--snapshot", newest, "--yes", "--context", l.context).CombinedOutput()
	t.Logf("kurnik cluster restore took %s:\n%s", time.Since(start).Round(time.Second), b)
	if err != nil {
		t.Fatalf("kurnik cluster restore of a cluster without etcd: %v", err)
	}
	measured(t, "a cluster with %d of %d etcd members lost was back in %s", len(lost), len(names), time.Since(start).Round(time.Second))
	for _, s := range snapshots() {
		if s.Spec.Reason == etcdarchive.ReasonRestore && s.Spec.Time.After(start) {
			t.Errorf("snapshot %s of a dead etcd", s.Name)
		}
	}
	if out, err := wl("", "get", "configmaps", "-o", "name"); err != nil || strings.Contains(out, "after-the-snapshot") {
		t.Errorf("the cluster is not as it was at the snapshot: %v %s", err, out)
	}
	l.eventually("every node is Ready and has a machine", 20*time.Minute, func() string {
		return l.nodesAndMachines(cluster, len(names)+1, wl)
	})
	close(stop)
	appSilent := <-app
	measured(t, "silent from the loss to the end of the restore: API %s; application %s", silences(<-api), silences(appSilent))
	for _, s := range appSilent {
		if s.lasted() > maxSilence {
			t.Errorf("the application did not answer for %s from %s on although its node was not touched\nits pod before: %s\nits pod now: %s",
				s.lasted().Round(time.Second), s.from.UTC().Format(time.TimeOnly), podBefore, podNow())
		}
	}
	l.eventually("a pod starts with the data of its volume", 10*time.Minute, func() string {
		if out, err := wl("", "rollout", "restart", "deploy/smoke"); err != nil {
			return out
		}
		if out, err := wl("", "rollout", "status", "deploy/smoke", "--timeout=4m"); err != nil {
			return out
		}
		body, err := httpGet("http://" + address)
		if err != nil || !strings.Contains(body, "kurnik-e2e") {
			return strings.TrimSpace(body) + " " + errText(err)
		}
		return ""
	})
}

// nodesAndMachines says what is missing until the cluster has want machines,
// all Running, and as many nodes, all Ready.
func (l *lab) nodesAndMachines(cluster string, want int, wl func(stdin string, args ...string) (string, error)) string {
	machines, all, err := l.machines(cluster)
	if err != nil || !all || len(machines) != want {
		return "machines " + strings.Join(machines, " ") + " " + errText(err)
	}
	nodes, err := wl("", "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}={range .status.conditions[?(@.type=="Ready")]}{.status}{end} {end}`)
	if ready := strings.Fields(nodes); err != nil || len(ready) != want || strings.Count(nodes, "=True") != want {
		return nodes + " " + errText(err)
	}
	return ""
}
