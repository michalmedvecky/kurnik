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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
)

// restoreCheck destroys the management cluster and makes it again from a
// backup (decision 0034, spec section 11), when KURNIK_LAB_RESTORE=1 and
// the context is a kind cluster: kurnik backup to a directory, kind delete
// cluster, kurnik restore. Then the tenant and its cluster are back, the
// workload's load balancer still answers, and the restored controllers
// still act on Proxmox: a new volume is provisioned and attached. The
// steps after this one (deleting the cluster and the tenant, with their
// checks on Proxmox) run against the restored cluster too. It needs the
// kurnik binary on PATH.
func (l *lab) restoreCheck(cluster, lb string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	if os.Getenv("KURNIK_LAB_RESTORE") != "1" {
		t.Log("management cluster restore skipped (KURNIK_LAB_RESTORE is not 1)")
		return
	}
	kind, ok := strings.CutPrefix(l.context, "kind-")
	if !ok {
		t.Fatalf("KURNIK_LAB_RESTORE needs a kind context, not %s", l.context)
	}
	dir := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	key := writeFile(filepath.Join(dir, "key.txt"), id.String()+"\n")
	if key != "" {
		t.Fatal(key)
	}
	kurnik := func(args ...string) {
		t.Helper()
		start := time.Now()
		out, err := exec.Command("kurnik", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("kurnik %s: %v\n%s", args[0], err, out)
		}
		t.Logf("kurnik %s took %s:\n%s", args[0], time.Since(start).Round(time.Second), out)
	}
	tenantUID := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	clusterUID := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.metadata.uid}")

	kurnik("backup", "--kind-cluster", kind, "--to", filepath.Join(dir, "backups"),
		"--recipient", id.Recipient().String())
	if out, err := exec.Command("kind", "delete", "cluster", "--name", kind).CombinedOutput(); err != nil {
		t.Fatalf("kind delete cluster: %v\n%s", err, out)
	}
	t.Log("management cluster deleted")
	// The workload cluster does not need the management cluster to serve.
	if body, err := httpGet("http://" + lb); err != nil || !strings.Contains(body, "kurnik-e2e") {
		t.Errorf("the workload stopped serving without the management cluster: %v %q", err, body)
	}
	kurnik("restore", "--from", filepath.Join(dir, "backups")+"/", "--identity", filepath.Join(dir, "key.txt"),
		"--pki-dir", filepath.Join(dir, "pki"), "--yes")

	if got := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}"); got != tenantUID {
		t.Fatalf("tenant UID after restore %q, before %q", got, tenantUID)
	}
	if got := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.metadata.uid}"); got != clusterUID {
		t.Fatalf("cluster UID after restore %q, before %q", got, clusterUID)
	}
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=10m")
	l.eventually("machines Running after restore", 10*time.Minute, func() string {
		phases := l.jsonpath("-n", l.ns, "get", "machines", "-o", "jsonpath={.items[*].status.phase}")
		for _, p := range strings.Fields(phases) {
			if p != "Running" {
				return "machine phases: " + phases
			}
		}
		if phases == "" {
			return "no machines"
		}
		return ""
	})
	if body, err := httpGet("http://" + lb); err != nil || !strings.Contains(body, "kurnik-e2e") {
		t.Errorf("load balancer after restore: %v %q", err, body)
	}

	// The CSI controller in the restored management cluster provisions
	// and attaches a new volume on Proxmox.
	if out, err := wl(afterRestoreYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("volume after restore: %v\n%s", err, out)
	}
	l.eventually("a new volume works after the restore", 10*time.Minute, func() string {
		out, _ := wl("", "get", "pod", "after-restore", "-o", "jsonpath={.status.phase}")
		if out != "Succeeded" {
			pvc, _ := wl("", "get", "pvc", "after-restore", "-o", "jsonpath={.status.phase}")
			return "pod " + out + ", claim " + pvc
		}
		return ""
	})
	if out, err := wl("", "delete", "pod,pvc", "after-restore", "--wait=true", "--timeout=5m"); err != nil {
		t.Errorf("deleting the volume after restore: %v\n%s", err, out)
	}
}

const afterRestoreYAML = `apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: after-restore}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: v1
kind: Pod
metadata: {name: after-restore}
spec:
  restartPolicy: Never
  containers:
  - name: write
    image: busybox:1.37
    command: ["sh", "-c", "echo restored > /data/x && cat /data/x"]
    volumeMounts: [{name: data, mountPath: /data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: after-restore}}]
`
