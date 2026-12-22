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
	"os/exec"
	"slices"
	"strings"
	"time"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
)

// etcdRestoreCheck takes the cluster back to a snapshot of its etcd (decision
// 0039) with kurnik cluster restore: what was deleted since then is back, what
// was made is gone, the worker and its volume are untouched. The program
// kurnik has to be on PATH.
func (l *lab) etcdRestoreCheck(cluster string, wl func(stdin string, args ...string) (string, error)) {
	t := l.t
	t.Helper()
	if l.jsonpath("-n", "kurnik-system", "get", "secret", "kurnik-etcd-store", "--ignore-not-found", "-o", "name") == "" {
		t.Log("the installation has no store for backups; the restore is skipped")
		return
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := wl("", args...)
		if err != nil {
			t.Fatalf("kubectl %s in cluster %s: %v\n%s", strings.Join(args, " "), cluster, err, out)
		}
		return out
	}
	snapshots := func() (list []kurnikv1.EtcdSnapshot) {
		var l2 kurnikv1.EtcdSnapshotList
		if err := json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "etcdsnapshots", "-o", "json")), &l2); err == nil {
			list = slices.DeleteFunc(l2.Items, func(s kurnikv1.EtcdSnapshot) bool { return s.Spec.ClusterName != cluster })
		}
		return list
	}

	// The first snapshot is of an empty cluster. When the store has none, the
	// next one is due at once.
	must("create", "configmap", "deleted-later")
	bucket, _, stop := l.etcdStore()
	stored, err := bucket.List(t.Context(), etcdarchive.InstallationPrefix(
		l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation", "-o", "jsonpath={.data.id}")), false)
	for _, o := range stored {
		if s, ok := etcdarchive.ParseKey(o.Key, o.Size); ok && s.Tenant == l.tenant && s.Cluster == cluster && err == nil {
			err = bucket.Delete(t.Context(), o.Key)
		}
	}
	stop()
	if err != nil {
		t.Fatalf("emptying the store: %v", err)
	}
	emptied := time.Now()
	l.must("", "-n", l.ns, "annotate", "cluster", cluster, "--overwrite", "kurnik.run/etcd-backup-every-hours=24")
	snapshot := ""
	l.eventually("a new snapshot", 5*time.Minute, func() string {
		for _, s := range snapshots() {
			if s.Spec.Time.After(emptied.Add(-time.Second)) {
				snapshot = s.Name
				return ""
			}
		}
		return "none yet"
	})

	must("create", "configmap", "made-later")
	must("delete", "configmap", "deleted-later")
	before, _, err := l.machines(cluster)
	if err != nil {
		t.Fatal(err)
	}
	controlPlane := func() string {
		return l.jsonpath("-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster+",cluster.x-k8s.io/control-plane",
			"-o", "jsonpath={.items[*].metadata.name}")
	}
	oldControlPlane := controlPlane()

	// The owner is told what is lost, and may do it.
	out, err := l.kubectl("", "-n", l.ns, "annotate", "cluster", cluster, "kurnik.run/etcd-restore-snapshot="+snapshot,
		"--dry-run=server", "--as", "e2e-owner", "--as-group", l.owners)
	if err == nil || !strings.Contains(out, "[EtcdRestore]") || !strings.Contains(out, "To confirm") {
		t.Errorf("a restore without a confirmation: %v\n%s", err, out)
	}

	address := must("get", "svc", "smoke", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
	endpoint := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
	done, app, api := make(chan struct{}), make(chan time.Duration), make(chan time.Duration)
	go func() { app <- longestSilence("http://"+address, done) }()
	go func() { api <- longestAPISilence("https://"+endpoint+":6443/readyz", done) }()
	restore := func(snapshot string) {
		t.Helper()
		start := time.Now()
		b, err := exec.CommandContext(t.Context(), "timeout", "30m", "kurnik", "cluster", "restore", cluster, "--tenant", l.tenant,
			"--snapshot", snapshot, "--yes", "--context", l.context).CombinedOutput()
		t.Logf("kurnik cluster restore took %s:\n%s", time.Since(start).Round(time.Second), b)
		if err != nil {
			t.Fatalf("kurnik cluster restore: %v", err)
		}
	}
	restore(snapshot)

	if out := must("get", "configmaps", "-o", "name"); !strings.Contains(out, "configmap/deleted-later") || strings.Contains(out, "made-later") {
		t.Errorf("the cluster did not go back to the snapshot; it has %s", out)
	}
	settled := func() string {
		machines, all, err := l.machines(cluster)
		if err != nil || !all || len(machines) != len(before) {
			return "machines " + strings.Join(machines, " ") + " " + errText(err)
		}
		nodes, err := wl("", "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}={range .status.conditions[?(@.type=="Ready")]}{.status}{end} {end}`)
		if ready := strings.Fields(nodes); err != nil || len(ready) != len(machines) || strings.Count(nodes, "=True") != len(ready) {
			return nodes + " " + errText(err)
		}
		return ""
	}
	l.eventually("every node is Ready and has a machine", 20*time.Minute, settled)
	after, _, _ := l.machines(cluster)
	if controlPlane() == oldControlPlane {
		t.Errorf("the control plane %s was not replaced", oldControlPlane)
	}
	for _, m := range before {
		if !strings.Contains(oldControlPlane, m) && !slices.Contains(after, m) {
			t.Errorf("worker %s was replaced", m)
		}
	}
	l.eventually("the workload answers with the data of its volume", 10*time.Minute, func() string {
		body, err := httpGet("http://" + address)
		if err != nil || !strings.Contains(body, "kurnik-e2e") {
			return strings.TrimSpace(body) + " " + errText(err)
		}
		return ""
	})
	close(done)
	t.Logf("longest silence during the restore: application %s, API %s", (<-app).Round(time.Second), (<-api).Round(time.Second))

	saved := slices.IndexFunc(snapshots(), func(s kurnikv1.EtcdSnapshot) bool { return s.Spec.Reason == etcdarchive.ReasonRestore })
	if saved < 0 {
		t.Fatal("there is no snapshot of the state before the restore")
	}
	present := snapshots()[saved].Name
	if left := l.jsonpath("-n", "kurnik-monitoring-credentials", "get", "secrets", "-l", "kurnik.run/etcd-restore-download", "-o", "name"); left != "" {
		t.Errorf("the gateway still has the download %s", left)
	}
	newPod := func() string {
		if out, err := wl("", "rollout", "restart", "deploy/smoke"); err != nil {
			return out
		}
		out, err := wl("", "rollout", "status", "deploy/smoke", "--timeout=4m")
		if err != nil {
			return out
		}
		return ""
	}
	l.eventually("a pod starts in the restored cluster", 5*time.Minute, newPod)

	// And back again. The kubelet and the controllers have now seen a higher
	// revision than either snapshot has; a pod starts only if they still see
	// every change.
	restore(present)
	if out := must("get", "configmaps", "-o", "name"); strings.Contains(out, "configmap/deleted-later") || !strings.Contains(out, "made-later") {
		t.Errorf("the cluster did not go back to its state before the restore; it has %s", out)
	}
	l.eventually("every node is Ready after the second restore", 20*time.Minute, settled)
	l.eventually("a pod starts after the second restore", 5*time.Minute, newPod)
}
