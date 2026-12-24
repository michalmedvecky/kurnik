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
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// keepSmokeVolume leaves a mark on the smoke workload's volume and retains it,
// as an owner who is about to delete the cluster. It returns the disk.
func (l *lab) keepSmokeVolume(cluster string, wl func(string, ...string) (string, error)) string {
	l.t.Helper()
	if out, err := wl("", "exec", "deploy/smoke", "--", "sh", "-c", "echo from-"+cluster+" > /usr/share/nginx/html/kept && sync"); err != nil {
		l.t.Fatalf("writing to the volume: %v %s", err, out)
	}
	pv, _ := wl("", "get", "pvc", "smoke", "-o", "jsonpath={.spec.volumeName}")
	handle, _ := wl("", "get", "pv", pv, "-o", "jsonpath={.spec.csi.volumeHandle}")
	disk := l.retain(pv, handle, wl)
	l.must("", "-n", l.ns, "annotate", "cluster", cluster, controller.AnnotationDeleteRetained+"=true")
	return disk
}

const reusePod = `apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: smoke}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: v1
kind: Pod
metadata: {name: reuse}
spec:
  terminationGracePeriodSeconds: 1
  containers: [{name: c, image: nginx:1.29, volumeMounts: [{name: v, mountPath: /data}]}]
  volumes: [{name: v, persistentVolumeClaim: {claimName: smoke}}]
`

// reuseCheck gives the disk of a deleted cluster to a new one (decision 0045):
// a claim of the old name finds the old data. The disk leaves only when no pod
// uses it, comes back, and goes with the new cluster when that one says Delete.
func (l *lab) reuseCheck(disk string) {
	l.t.Helper()
	const next = "next"
	l.must(strings.Replace(fmt.Sprintf(hostedYAML, next, l.ns, nodeOS()), "replicas: 2", "replicas: 1", 1), "apply", "-f", "-")
	kubeconfig := filepath.Join(l.t.TempDir(), "next.kubeconfig")
	l.eventually("the next cluster's kubeconfig", 10*time.Minute, func() string {
		v := l.jsonpath("-n", l.ns, "get", "secret", next+"-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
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
	owner := []string{"--as=e2e-owner", "--as-group=" + l.owners, "-n", l.ns}
	give := func(cluster string) {
		l.t.Helper()
		l.must("", append(owner, "patch", "retainedvolume", diskName(disk), "--type=merge", "-p",
			fmt.Sprintf(`{"spec":{"clusterName":%q}}`, cluster))...)
	}
	// says waits for the cluster that has the disk and the condition's reason.
	says := func(want string, timeout time.Duration) {
		l.t.Helper()
		l.eventually("the retained volume says "+want, timeout, func() string {
			out, err := l.kubectl("", append(owner, "get", "retainedvolume", diskName(disk), "-o",
				`jsonpath={.status.clusterName}/{.status.conditions[?(@.type=="Ready")].reason}: {.status.conditions[?(@.type=="Ready")].message}`)...)
			if err != nil || !strings.HasPrefix(out, want+":") {
				return fmt.Sprintf("%q, %v", out, err)
			}
			return ""
		})
	}
	reads := func() {
		l.t.Helper()
		l.eventually("a pod of the next cluster reads the data", 10*time.Minute, func() string {
			out, err := wl("", "exec", "reuse", "--", "cat", "/data/kept")
			if err != nil || strings.TrimSpace(out) != "from-app" {
				events, _ := wl("", "get", "events", "--field-selector=involvedObject.name=reuse", "-o", "jsonpath={.items[*].message}")
				return fmt.Sprintf("%.200q %v; %.500s", out, err, events)
			}
			return ""
		})
	}

	give(next)
	says(next+"/InCluster", 20*time.Minute)
	l.eventually("the next cluster's worker is Ready", 25*time.Minute, func() string {
		out, err := wl("", "get", "nodes", "--no-headers")
		if err != nil || strings.Count(out, " Ready ") != 1 {
			return fmt.Sprintf("%v %.300s", err, out)
		}
		return ""
	})
	// The default StorageClass comes with the add-ons, and the claim needs it.
	l.eventually("the next cluster takes the claim", 10*time.Minute, func() string {
		if out, err := wl("", "get", "storageclass", "kurnik-default"); err != nil {
			return out
		}
		if out, err := wl(reusePod, "apply", "-f", "-"); err != nil {
			return out
		}
		return ""
	})
	reads()

	give("")
	says(next+"/InUse", 7*time.Minute)
	if out, err := wl("", "delete", "pod", "reuse", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Fatalf("deleting the pod: %v %s", err, out)
	}
	says("/Retained", 5*time.Minute)
	give(next)
	says(next+"/InCluster", 3*time.Minute)
	if out, err := wl(reusePod, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("the pod again: %v %s", err, out)
	}
	reads()

	pv, _ := wl("", "get", "pvc", "smoke", "-o", "jsonpath={.spec.volumeName}")
	out, err := l.kubectl("", append(owner, "delete", "cluster", next, "--wait=false")...)
	if err == nil || !strings.Contains(out, "[RetainedVolumes]") || !strings.Contains(out, disk) {
		l.t.Errorf("deleting the cluster that took over %s: %v\n%s", disk, err, out)
	}
	if out, err := wl("", "patch", "pv", pv, "-p", `{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`); err != nil {
		l.t.Fatalf("%v %s", err, out)
	}
	l.must("", append(owner, "delete", "cluster", next, "--wait=true", "--timeout=15m")...)
	l.must("", "-n", l.ns, "wait", "--for=delete", "retainedvolume/"+diskName(disk), "--timeout=10m")
	if l.onProxmox(disk) {
		l.t.Errorf("volume %s is still on Proxmox although its last cluster said Delete", disk)
	}
}
