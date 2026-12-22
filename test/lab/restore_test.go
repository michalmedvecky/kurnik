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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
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
	snapshots := func() []string {
		return strings.Fields(l.jsonpath("-n", l.ns, "get", "etcdsnapshots", "-o", "jsonpath={.items[*].metadata.uid}"))
	}
	hadSnapshots := snapshots()

	kurnik("backup", "--kind-cluster", kind, "--to", filepath.Join(dir, "backups"),
		"--recipient", id.Recipient().String())
	rotated := os.Getenv("KURNIK_LAB_RESTORE_ROTATION") == "1"
	var backedUp, rotatedTo string
	if rotated {
		backedUp = l.rotateTokenAway(proxmox.ComponentCSI)
		rotatedTo = l.tokenID(proxmox.ComponentCSI)
	}
	ports := func() string {
		out, err := exec.Command("docker", "inspect", "--format", "{{json .HostConfig.PortBindings}}",
			kind+"-control-plane").Output()
		if err != nil {
			t.Fatalf("docker inspect of the kind node: %v", err)
		}
		// The API server's port is random.
		var p map[string]any
		if err := json.Unmarshal(out, &p); err != nil {
			t.Fatal(err)
		}
		delete(p, "6443/tcp")
		b, _ := json.Marshal(p)
		return string(b)
	}
	published := ports()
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
	if got := ports(); got != published {
		t.Errorf("ports published after restore:\n%s\nbefore:\n%s", got, published)
	}

	if got := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}"); got != tenantUID {
		t.Fatalf("tenant UID after restore %q, before %q", got, tenantUID)
	}
	if got := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.metadata.uid}"); got != clusterUID {
		t.Fatalf("cluster UID after restore %q, before %q", got, clusterUID)
	}
	if rotated {
		// The restored Secret names the deleted token: a new one replaces it.
		l.eventually("a new CSI token for the one Proxmox no longer knows", 10*time.Minute, func() string {
			if id := l.tokenID(proxmox.ComponentCSI); id == "" || id == backedUp || id == rotatedTo {
				return "CSI token is still " + id
			}
			return ""
		})
		// The rotation's token, which the restored cluster never knew, is
		// an orphan and goes.
		px := l.proxmoxReader()
		l.eventually("the rotation's orphan token deleted", 5*time.Minute, func() string {
			if gone, err := tokenGone(px, rotatedTo); err != nil {
				return err.Error()
			} else if !gone {
				return rotatedTo + " still exists"
			}
			return ""
		})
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

	// The bundled store of backups started empty: the operator fills it again.
	if len(hadSnapshots) > 0 {
		l.eventually("a new backup of the cluster's etcd after the restore", 10*time.Minute, func() string {
			for _, uid := range snapshots() {
				if !slices.Contains(hadSnapshots, uid) {
					return ""
				}
			}
			return "no new snapshot"
		})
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

// tokenID is the tenant's current token of a component, from its status.
func (l *lab) tokenID(comp string) string {
	var tokens []struct{ Component, ID, Previous string }
	_ = json.Unmarshal([]byte(l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.proxmox.tokens}")), &tokens)
	for _, t := range tokens {
		if t.Component == comp {
			return t.ID
		}
	}
	return ""
}

// rotateTokenAway makes the operator rotate a component's token now, by
// dating its Secret back, and waits until the old token is deleted on
// Proxmox. It returns the old token's ID.
func (l *lab) rotateTokenAway(comp string) string {
	t := l.t
	t.Helper()
	old := l.tokenID(comp)
	if old == "" {
		t.Fatalf("the tenant's status names no %s token", comp)
	}
	l.must("", "-n", l.ns, "annotate", "secret", "proxmox-"+comp, "--overwrite",
		"kurnik.run/token-creation-time="+time.Now().AddDate(-1, 0, 0).UTC().Format(time.RFC3339))
	px := l.proxmoxReader()
	l.eventually("the old "+comp+" token deleted on Proxmox after a rotation", 40*time.Minute, func() string {
		if id := l.tokenID(comp); id == old {
			return "not rotated yet"
		}
		if gone, err := tokenGone(px, old); err != nil {
			return err.Error()
		} else if !gone {
			return old + " still exists (the operator keeps it for its grace time)"
		}
		return ""
	})
	return old
}

// tokenGone tells whether a token is no longer on Proxmox. A component
// user's token goes with its user, and Proxmox answers a token read of a
// user that is gone with a permission error, not "no such": the user is
// read first.
func tokenGone(px *proxmox.Client, id string) (bool, error) {
	user, name, _ := strings.Cut(id, "!")
	ctx := context.Background()
	err := px.Get(ctx, "/access/users/"+user, nil, nil)
	if proxmox.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	err = px.Get(ctx, "/access/users/"+user+"/token/"+name, nil, nil)
	if proxmox.IsNotFound(err) {
		return true, nil
	}
	return false, err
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
