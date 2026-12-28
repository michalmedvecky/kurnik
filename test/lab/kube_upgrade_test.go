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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// upgradeAPIGap is how long the API of a cluster with one control-plane node
// may be silent while that node is replaced.
const upgradeAPIGap = 2 * time.Minute

// upgradeTo is the Kubernetes version to upgrade to, KURNIK_LAB_UPGRADE_TO,
// for which the installation has node templates; empty without one.
func upgradeTo() string { return os.Getenv("KURNIK_LAB_UPGRADE_TO") }

// TestKubernetesUpgrade upgrades a running cluster of the newest class to
// KURNIK_LAB_UPGRADE_TO: every node is replaced by one from the template of
// that version, control plane first. The tenant's work must live through it.
// With KURNIK_LAB_MIXED_OS=1 the cluster then gets a pool of nodes with the
// other operating system; without it, the cluster goes back to the snapshot
// that kurnik took before the upgrade.
func TestKubernetesUpgrade(t *testing.T) {
	to := upgradeTo()
	if to == "" || os.Getenv("KURNIK_LAB_HOSTED") == "1" {
		t.Skip("KURNIK_LAB_UPGRADE_TO is not set, or for the hosted cluster's test")
	}
	l := newLab(t)
	ctx := context.Background()
	px := l.proxmoxReader()
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 20, memoryGiB: 48, diskGiB: 330, clusters: 1}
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
	t.Cleanup(func() {
		if os.Getenv("KURNIK_LAB_KEEP") == "" {
			l.deleteAllClusters()
			_, _ = l.kubectl("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
		}
	})
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	pool := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.proxmox.pool}")
	l.must(l.clusterFile("app", 1), "apply", "-f", "-")
	kubeconfig := filepath.Join(t.TempDir(), "app.kubeconfig")
	l.eventually("workload kubeconfig", 20*time.Minute, func() string {
		v := l.jsonpath("-n", l.ns, "get", "secret", "app-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
		if !strings.Contains(v, "apiVersion") {
			return "no kubeconfig yet"
		}
		return writeFile(kubeconfig, v)
	})
	wl := func(stdin string, args ...string) (string, error) {
		cmd := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	from := l.jsonpath("-n", l.ns, "get", "cluster", "app", "-o", "jsonpath={.spec.topology.version}")
	if from == to {
		t.Fatalf("the test's cluster is at %s already", to)
	}
	l.nodesAt(from, 2, nil, 25*time.Minute, wl)
	old, _ := wl("", "get", "nodes", "-o", "name")
	// etcd 3.7, which Kubernetes 1.37 brings, joins members of 3.6.11 or later.
	etcd := func() string {
		out, _ := wl("", "-n", "kube-system", "get", "pods", "-l", "component=etcd", "-o", "jsonpath={.items[*].spec.containers[0].image}")
		return out
	}
	if strings.HasPrefix(from, "v1.36.") && strings.HasPrefix(to, "v1.37.") && !strings.HasSuffix(etcd(), "etcd:3.6.17-0") {
		t.Errorf("etcd before the upgrade is %q, want 3.6.17-0", etcd())
	}

	// A page on a volume, with something only this test wrote, and an
	// address with two replicas behind it.
	if out, err := wl(smokeYAML+"---\n"+rollYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("workload: %v\n%s", err, out)
	}
	var smoke, roll string
	l.eventually("both LoadBalancer addresses answer", 10*time.Minute, func() string {
		for name, addr := range map[string]*string{"smoke": &smoke, "roll": &roll} {
			*addr, _ = wl("", "get", "svc", name, "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
			if *addr == "" {
				return "no address for " + name
			}
			if _, err := httpGet("http://" + *addr); err != nil {
				// A pod that waits for its volume and an address that no node
				// announces look the same from here.
				pods, _ := wl("", "get", "pods,pvc", "--no-headers")
				announced, _ := wl("", "get", "servicel2statuses", "-A", "--no-headers") // classes with MetalLB only
				events, _ := wl("", "get", "events", "--field-selector", "type=Warning", "--sort-by=.lastTimestamp", "--no-headers")
				return fmt.Sprintf("%s: %v\n%s\n%s\n%s", name, err, pods, announced, events[max(0, len(events)-1000):])
			}
		}
		out, err := wl("", "rollout", "status", "deploy/roll", "--timeout=5s")
		if err != nil {
			return out
		}
		return ""
	})
	if out, err := wl("", "exec", "deploy/smoke", "--", "sh", "-c", "echo "+l.tenant+" > /usr/share/nginx/html/kept && sync"); err != nil {
		t.Fatalf("writing to the volume: %v %s", err, out)
	}

	// The address is watched in two parts, because they fail for different
	// reasons: its node must go on announcing it without an API, and the
	// worker that announces it goes later.
	watch := func(what string) func() {
		stop, silent := make(chan struct{}), make(chan time.Duration, 1)
		go func() { silent <- longestSilence("http://"+roll, stop) }()
		return func() {
			close(stop)
			gap := <-silent
			measured(t, "a LoadBalancer address was silent for at most %s while the %s was replaced", gap.Round(100*time.Millisecond), what)
			if gap > maxSilence {
				t.Errorf("address %s did not answer for %s while the %s was replaced; want at most %s", roll, gap, what, maxSilence)
			}
		}
	}
	const controlPlane = "node-role.kubernetes.io/control-plane"
	oldControlPlane, err := wl("", "get", "nodes", "-l", controlPlane, "-o", "name")
	if err != nil || strings.Count(oldControlPlane, "node/") != 1 {
		t.Fatalf("want one control-plane node: %v %s", err, oldControlPlane)
	}
	if out, err := wl("", "create", "configmap", "before-upgrade"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	upgradeShown := func() {}
	if console() != "" {
		l.scheduleCheck("app")
		l.alertCheck("app")
	}
	watched := watch("control-plane node")
	start := time.Now()
	gapWithin(t, "upgrade from "+from+" to "+to, upgradeAPIGap, wl, func() {
		// As an owner does it: the version alone.
		if console() != "" {
			upgradeShown = l.inConsole("app", "upgrade", to)
		} else {
			l.must("", "-n", l.ns, "patch", "cluster", "app", "--type=merge", "-p",
				`{"spec":{"topology":{"version":"`+to+`"}}}`, "--as=e2e-owner", "--as-group="+l.owners)
		}
		l.eventually("the control-plane node is replaced", 25*time.Minute, func() string {
			out, err := wl("", "get", "nodes", "-l", controlPlane, "-o", "name")
			if err != nil || strings.Count(out, "node/") != 1 || out == oldControlPlane {
				return fmt.Sprintf("%v %s", err, out)
			}
			return ""
		})
		watched()
		watched = watch("worker")
		l.nodesAt(to, 2, strings.Fields(old), 25*time.Minute, wl)
	})
	measured(t, "upgrade of a control-plane node and a worker took %s", time.Since(start).Round(time.Second))
	watched()
	upgradeShown()
	if strings.HasPrefix(to, "v1.37.") && !strings.Contains(etcd(), "etcd:3.7.") {
		t.Errorf("etcd after the upgrade is %q, want 3.7", etcd())
	}
	l.upgradedWorkChecks(smoke, wl)
	if m, err := poolMembers(ctx, px, pool); err != nil || len(m) != 2 {
		t.Errorf("%d VMs in the pool after the upgrade, want 2: %+v %v", len(m), m, err)
	}

	if os.Getenv("KURNIK_LAB_MIXED_OS") == "1" {
		l.mixedPoolCheck(to, wl)
	} else {
		l.upgradeRestoreCheck(to, smoke, wl)
	}
	var kept string
	if console() != "" {
		// Its owner agrees that a volume stays.
		pv, err := wl("", "get", "pvc", "smoke", "-o", "jsonpath={.spec.volumeName}")
		if err != nil {
			t.Fatalf("the volume's claim: %v %s", err, pv)
		}
		handle, err := wl("", "get", "pv", pv, "-o", "jsonpath={.spec.csi.volumeHandle}")
		if err != nil {
			t.Fatalf("the volume: %v %s", err, handle)
		}
		disk := l.retain(pv, handle, wl)
		kept = disk
		// The dialog asks once, and on a slow machine the cluster may not answer.
		l.eventually("kurnik names the volume", 5*time.Minute, func() string {
			out, _ := l.kubectl("", "-n", l.ns, "delete", "cluster", "app", "--dry-run=server")
			if !strings.Contains(out, "[RetainedVolumes]") || !strings.Contains(out, disk) {
				return out
			}
			return ""
		})
		l.inConsole("app", "delete", disk)()
		l.must("", "-n", l.ns, "wait", "cluster/app", "--for=delete", "--timeout=15m")
	} else {
		l.must("", "-n", l.ns, "delete", "cluster", "app", "--wait=true", "--timeout=15m")
	}
	l.policiesWereRead("app")
	if left, err := poolMembers(ctx, px, pool); err != nil || len(left) > 0 {
		t.Errorf("pool %s after the cluster is gone: %+v %v", pool, left, err)
	}
	if kept != "" {
		// A tenant with retained volumes is not deleted.
		l.must("", "delete", "tenant", l.tenant, "--wait=false")
		l.eventually("the tenant's deletion waits for the volume", 2*time.Minute, func() string {
			out := l.jsonpath("get", "tenant", l.tenant, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].message}`)
			if !strings.Contains(out, diskName(kept)) {
				return out
			}
			return ""
		})
		l.deleteRetained(kept)
	}
	l.must("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
}

// nodesAt waits until the cluster has exactly n nodes, all Ready with a
// kubelet of the version, and none of the old ones ("node/NAME").
func (l *lab) nodesAt(version string, n int, old []string, timeout time.Duration, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	l.eventually(fmt.Sprintf("%d nodes at %s", n, version), timeout, func() string {
		out, err := wl("", "get", "nodes", "-o", `jsonpath={range .items[*]}node/{.metadata.name} `+
			`{.status.nodeInfo.kubeletVersion} {.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}`)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if err != nil || len(lines) != n || strings.Count(out, " "+version+" True") != n {
			return fmt.Sprintf("%v %s; machines: %s", err, strings.Join(lines, ", "), l.jsonpath("-n", l.ns, "get", "machines",
				"-o", `jsonpath={range .items[*]}{.metadata.name} {.spec.version} {.status.phase}, {end}`))
		}
		for _, o := range old {
			for _, line := range lines {
				if strings.HasPrefix(line, o+" ") {
					return "still there: " + o
				}
			}
		}
		return ""
	})
}

// upgradedWorkChecks looks at the tenant's work after its nodes were
// replaced: the volume with its data, and the paths through the API server.
func (l *lab) upgradedWorkChecks(smoke string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	l.eventually("the volume and its data are on a new node", 10*time.Minute, func() string {
		body, err := httpGet("http://" + smoke + "/kept")
		if err != nil || strings.TrimSpace(body) != l.tenant {
			return strings.TrimSpace(body) + " " + errText(err)
		}
		return ""
	})
	l.eventually("kubectl top and logs after the upgrade", 10*time.Minute, func() string {
		out, err := wl("", "top", "nodes", "--no-headers")
		nodes, _ := wl("", "get", "nodes", "-o", "name")
		if err != nil || strings.Contains(out, "<unknown>") || strings.Count(out, "\n") != strings.Count(nodes, "\n") {
			return fmt.Sprintf("%v %.200s", err, out)
		}
		if out, err := wl("", "logs", "deploy/smoke", "--tail=1"); err != nil {
			return fmt.Sprintf("logs: %v %.200s", err, out)
		}
		return ""
	})
}

// scheduleCheck changes the cluster's backup schedule in the console, and back
// to the platform's own.
func (l *lab) scheduleCheck(cluster string) {
	l.t.Helper()
	for _, c := range []struct{ hours, keep, says string }{
		{"12", "14", "One is taken every 12 h and 14 are kept"},
		{"6", "28", "One is taken every 6 h and 28 are kept"},
	} {
		l.inConsole(cluster, "schedule", c.hours, c.keep)()
		l.eventually("the operator takes the schedule "+c.hours+" h, "+c.keep, 15*time.Minute, func() string {
			if got := l.condition(cluster, controller.ConditionEtcdBackup); !strings.Contains(got, c.says) {
				return got
			}
			return ""
		})
	}
	if left := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.metadata.annotations}"); strings.Contains(left, "etcd-backup-") {
		l.t.Errorf("annotations are left though the schedule is the platform's: %s", left)
	}
}

// condition returns "<status> <reason>: <message>" of a cluster's condition.
func (l *lab) condition(cluster, kind string) string {
	return l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o",
		`jsonpath={range .status.conditions[?(@.type=="`+kind+`")]}{.status} {.reason}: {.message}{end}`)
}

// upgradeRestoreCheck restores the upgraded cluster from the snapshot that was
// taken before the upgrade, so of the older version: the new version's nodes
// read it, and the nodes it names, which are gone, do not come back. The
// installation must have a store for backups.
func (l *lab) upgradeRestoreCheck(version, smoke string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	var list kurnikv1.EtcdSnapshotList
	if err := json.Unmarshal([]byte(l.must("", "-n", l.ns, "get", "etcdsnapshots", "-o", "json")), &list); err != nil {
		t.Fatal(err)
	}
	snapshot := ""
	for _, s := range list.Items {
		if s.Spec.Reason == "before-"+version && s.Spec.KubernetesVersion != version {
			snapshot = s.Name
		}
	}
	if snapshot == "" {
		t.Fatalf("no snapshot from before the upgrade among %d", len(list.Items))
	}
	if out, err := wl("", "create", "configmap", "after-upgrade"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	start := time.Now()
	if console() != "" {
		l.inConsole("app", "restore", snapshot)()
		if got := l.condition("app", controller.ConditionEtcdRestore); !strings.HasPrefix(got, "True ") {
			t.Fatalf("condition %s after the restore: %s", controller.ConditionEtcdRestore, got)
		}
	} else {
		out, err := exec.CommandContext(t.Context(), "timeout", "30m", "kurnik", "cluster", "restore", "app", "--tenant", l.tenant,
			"--snapshot", snapshot, "--yes", "--context", l.context).CombinedOutput()
		t.Logf("kurnik cluster restore:\n%s", out)
		if err != nil {
			t.Fatalf("kurnik cluster restore: %v", err)
		}
	}
	l.nodesAt(version, 2, nil, 25*time.Minute, wl)
	measured(t, "back to the snapshot from before the upgrade, on %s, took %s", version, time.Since(start).Round(time.Second))
	maps, err := wl("", "get", "configmaps", "-o", "name")
	if err != nil || !strings.Contains(maps, "/before-upgrade") || strings.Contains(maps, "/after-upgrade") {
		t.Errorf("the cluster did not go back to the snapshot: %v %s", err, maps)
	}
	l.upgradedWorkChecks(smoke, wl)
}

// mixedPoolCheck adds a pool of the other operating system, and has a pod
// there reach a service whose pods run on the first system's nodes.
func (l *lab) mixedPoolCheck(version string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	other := map[string]string{"ubuntu": "flatcar", "flatcar": "ubuntu"}[nodeOS()]
	before, _ := wl("", "get", "nodes", "-o", "name")
	l.must("", "-n", l.ns, "patch", "cluster", "app", "--type=json", "-p", `[{"op":"add",
		"path":"/spec/topology/workers/machineDeployments/-","value":{"class":"worker","name":"other","replicas":1,
		"variables":{"overrides":[{"name":"nodeOS","value":"`+other+`"}]}}}]`)
	l.nodesAt(version, 3, nil, 25*time.Minute, wl)
	node := ""
	out, _ := wl("", "get", "nodes", "-o", "name")
	for _, n := range strings.Fields(out) {
		if !strings.Contains(before, n+"\n") {
			node = strings.TrimPrefix(n, "node/")
		}
	}
	system, err := wl("", "get", "node", node, "-o", "jsonpath={.status.nodeInfo.osImage}")
	if want := map[string]string{"ubuntu": "Ubuntu ", "flatcar": "Flatcar "}[other]; err != nil || !strings.HasPrefix(system, want) {
		t.Fatalf("node %s of the new pool runs %q (%v), want %s", node, system, err, other)
	}
	l.eventually("a pod on the "+other+" node reaches the "+nodeOS()+" node's", 5*time.Minute, func() string {
		_, _ = wl("", "delete", "pod", "across", "--ignore-not-found", "--wait=true")
		out, err := wl("", "run", "across", "--image=busybox:1.37", "--restart=Never", "--rm", "-i", "--quiet",
			"--pod-running-timeout=2m", `--overrides={"spec":{"nodeName":"`+node+`"}}`,
			"--command", "--", "wget", "-T", "5", "-qO-", "http://roll")
		if err != nil || !strings.Contains(out, "nginx") {
			return fmt.Sprintf("%v %.200s", err, out)
		}
		return ""
	})
	t.Logf("%s and %s nodes work in one cluster", nodeOS(), other)
}
