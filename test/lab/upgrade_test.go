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
	"slices"
	"strings"
	"testing"
	"time"
)

// TestInstallationUpgrade checks that kurnik init on an installation with a
// running cluster leaves that cluster alone (decision 0033): its class
// release and add-on set stay as they were, no machine is replaced, and the
// cluster keeps working. It runs in two phases, from the checkout of the
// new version, around its kurnik init:
//
//	KURNIK_LAB_UPGRADE=before go test -tags=lab ./test/lab/ -run TestInstallationUpgrade -timeout 40m -v
//	kurnik init ...                       # the new version, same flags as before
//	KURNIK_LAB_UPGRADE=after  go test -tags=lab ./test/lab/ -run TestInstallationUpgrade -timeout 20m -v
//
// "before" runs against the installation still on the old version: it
// creates tenant e2e-upgrade with one cluster of the oldest class release
// and records what must not change. "after" checks it and deletes the
// tenant (unless KURNIK_LAB_KEEP is set). Same KURNIK_LAB_* variables as
// the lifecycle test; run them before it, not at the same time.
func TestInstallationUpgrade(t *testing.T) {
	phase := os.Getenv("KURNIK_LAB_UPGRADE")
	if phase != "before" && phase != "after" {
		t.Skip("set KURNIK_LAB_UPGRADE=before or after (see the comment of TestInstallationUpgrade)")
	}
	l := newLab(t)
	l.tenant, l.ns = "e2e-upgrade", "tenant-e2e-upgrade"
	if phase == "before" {
		l.upgradeBefore()
		return
	}
	l.upgradeAfter()
}

const (
	oldestClass = "standard-v0.1.0"
	// The newest release that takes clusters of the oldest one.
	oldestMovesTo = "standard-v0.6.0"
	newestClass   = "standard-v0.8.0"
	upgradeRecord = "kurnik-lab-upgrade"
	upgradeName   = "old"
)

// classObjects are the kinds a class release is made of, in kurnik-system.
var classObjects = []string{
	"clusterclasses.cluster.x-k8s.io",
	"kubeadmcontrolplanetemplates.controlplane.cluster.x-k8s.io",
	"kubeadmconfigtemplates.bootstrap.cluster.x-k8s.io",
	"proxmoxclustertemplates.infrastructure.cluster.x-k8s.io",
	"proxmoxmachinetemplates.infrastructure.cluster.x-k8s.io",
}

func (l *lab) upgradeBefore() {
	t := l.t
	if out, _ := l.kubectl("", "get", "tenant", l.tenant, "--ignore-not-found", "-o", "name"); strings.TrimSpace(out) != "" {
		t.Fatalf("tenant %s is left from an earlier run; delete it first", l.tenant)
	}
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 12, memoryGiB: 24, diskGiB: 200, clusters: 1}
  owners: ["group:%[1]s-owners"]
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
      loadBalancerAddresses: [%[3]s.200-%[3]s.219]
    snat: true
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage), "apply", "-f", "-")
	ok := false
	t.Cleanup(func() {
		if !ok && os.Getenv("KURNIK_LAB_KEEP") == "" {
			l.deleteTenant()
		}
	})
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	l.must(strings.Replace(fmt.Sprintf(clusterYAML, upgradeName, l.ns, 1, 1), newestClass, oldestClass, 1), "apply", "-f", "-")
	wl := l.workload(upgradeName)
	l.eventually("two nodes Ready", 25*time.Minute, func() string {
		out, _ := wl("get", "nodes", "--no-headers")
		if n := strings.Count(out, " Ready "); n < 2 {
			return fmt.Sprintf("%d nodes Ready", n)
		}
		return ""
	})
	l.eventually("machines Running", 10*time.Minute, func() string {
		if m, all, err := l.machines(upgradeName); err != nil || !all {
			return fmt.Sprintf("machines %v not all Running (%v)", m, err)
		}
		return ""
	})
	machines, _, err := l.machines(upgradeName)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := json.Marshal(l.classVersions(oldestClass))
	if err != nil {
		t.Fatal(err)
	}
	l.must(fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata: {name: %s, namespace: %s}
data:
  machines: %q
  classVersions: %q
`, upgradeRecord, l.ns, strings.Join(machines, ","), versions), "apply", "-f", "-")
	ok = true
	t.Logf("recorded %d machines and %s objects; now run kurnik init of the new version, then KURNIK_LAB_UPGRADE=after",
		len(machines), oldestClass)
}

func (l *lab) upgradeAfter() {
	t := l.t
	if os.Getenv("KURNIK_LAB_KEEP") == "" {
		t.Cleanup(l.deleteTenant)
	}
	recorded := l.jsonpath("-n", l.ns, "get", "configmap", upgradeRecord, "-o", "jsonpath={.data.machines}")
	if recorded == "" {
		t.Fatalf("no record in configmap %s/%s: run KURNIK_LAB_UPGRADE=before first", l.ns, upgradeRecord)
	}
	wantMachines := strings.Split(recorded, ",")
	var wantVersions map[string]string
	if err := json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "configmap", upgradeRecord,
		"-o", "jsonpath={.data.classVersions}")), &wantVersions); err != nil {
		t.Fatal(err)
	}

	// 1. The old class release is as it was: kurnik init applied the same
	// files, so no object of it got a new generation (status writes do not
	// count).
	got := l.classVersions(oldestClass)
	for obj, v := range wantVersions {
		if got[obj] != v {
			t.Errorf("%s changed in the upgrade (generation %s, was %s): a released class must not change",
				obj, got[obj], v)
		}
	}
	// The new release came with the upgrade.
	if _, err := l.kubectl("", "-n", "kurnik-system", "get", "clusterclass", newestClass); err != nil {
		t.Errorf("class %s is not installed after the upgrade", newestClass)
	}

	// 2. No machine is replaced, for five minutes after the upgrade: the
	// operator's restart and any change it writes into the cluster would
	// roll it within that time.
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		have, all, err := l.machines(upgradeName)
		if err != nil {
			t.Logf("reading machines (retried): %v", err)
			time.Sleep(15 * time.Second)
			continue
		}
		if !slices.Equal(have, wantMachines) || !all {
			t.Fatalf("machines of cluster %s changed after the upgrade: %v, were %v (all Running: %v)",
				upgradeName, have, wantMachines, all)
		}
		time.Sleep(15 * time.Second)
	}
	var kurnikVar struct {
		Network map[string]any `json:"network"`
	}
	_ = json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "cluster", upgradeName,
		"-o", `jsonpath={.spec.topology.variables[?(@.name=="kurnik")].value}`)), &kurnikVar)
	if _, found := kurnikVar.Network["nodePrefixes"]; found || kurnikVar.Network == nil {
		t.Errorf("variable kurnik of a %s cluster: network %v; want it without nodePrefixes", oldestClass, kurnikVar.Network)
	}

	// 3. It still works: nodes Ready and measured.
	wl := l.workload(upgradeName)
	l.eventually("nodes Ready and measured", 5*time.Minute, func() string {
		out, _ := wl("top", "nodes", "--no-headers")
		if n := strings.Count(strings.TrimSpace(out), "\n") + 1; strings.TrimSpace(out) == "" || n < 2 ||
			strings.Contains(out, "<unknown>") {
			return "kubectl top nodes: " + out
		}
		return ""
	})

	// 4. Its owner can move it to a newer release (decision 0038), but not
	// straight to the newest, which does not take it. TestClassMove moves a
	// cluster; here the webhook only says what it would do.
	move := func(to string) (string, error) {
		return l.kubectl("", "-n", l.ns, "patch", "cluster", upgradeName, "--type=merge", "--dry-run=server",
			"-p", `{"spec":{"topology":{"classRef":{"name":"`+to+`"}}}}`)
	}
	if out, err := move(oldestMovesTo); err != nil {
		t.Errorf("cluster %s cannot move to %s: %s", upgradeName, oldestMovesTo, out)
	}
	if out, err := move(newestClass); err == nil || !refusesMove(out, "[ClassChange]") {
		t.Errorf("a move of cluster %s to %s was not refused: %v %s", upgradeName, newestClass, err, out)
	}
}

// machines returns the sorted names of a cluster's machines and whether
// all of them are Running and none is being deleted.
func (l *lab) machines(cluster string) ([]string, bool, error) {
	out, err := l.kubectl("", "-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
		"-o", `go-template={{range .items}}{{.metadata.name}} {{.status.phase}}{{with .metadata.deletionTimestamp}} deleting{{end}}{{"\n"}}{{end}}`)
	if err != nil {
		return nil, false, fmt.Errorf("kubectl get machines: %w: %s", err, out)
	}
	var names []string
	all := true
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		names = append(names, f[0])
		if len(f) != 2 || f[1] != "Running" {
			all = false
		}
	}
	slices.Sort(names)
	return names, all && len(names) > 0, nil
}

// classVersions maps every object of a class release to its generation,
// which only a change of its spec raises.
func (l *lab) classVersions(release string) map[string]string {
	versions := map[string]string{}
	for _, kind := range classObjects {
		out := l.must("", "-n", "kurnik-system", "get", kind,
			"-o", `go-template={{range .items}}{{.metadata.name}} {{.metadata.generation}}{{"\n"}}{{end}}`)
		for line := range strings.SplitSeq(out, "\n") {
			name, rv, ok := strings.Cut(strings.TrimSpace(line), " ")
			if ok && (name == release || strings.HasPrefix(name, release+"-")) {
				versions[kind+"/"+name] = rv
			}
		}
	}
	if len(versions) < len(classObjects) {
		l.t.Fatalf("class release %s is not complete in kurnik-system: %v", release, versions)
	}
	return versions
}

// workload waits for a cluster's kubeconfig and returns a kubectl for it.
func (l *lab) workload(cluster string) func(args ...string) (string, error) {
	kubeconfig := filepath.Join(l.t.TempDir(), cluster+".kubeconfig")
	l.eventually(cluster+" kubeconfig", 20*time.Minute, func() string {
		v := l.jsonpath("-n", l.ns, "get", "secret", cluster+"-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
		if !strings.Contains(v, "apiVersion") {
			return "no kubeconfig yet"
		}
		return writeFile(kubeconfig, v)
	})
	wl := func(args ...string) (string, error) {
		out, err := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...).CombinedOutput()
		return string(out), err
	}
	l.t.Cleanup(func() {
		if l.t.Failed() {
			l.logAddressState(cluster, wl)
		}
	})
	return wl
}

// logAddressState logs what a LoadBalancer address needs to answer: machines
// and nodes that may announce it, the add-ons, MetalLB's speakers and a pod
// behind the service. Short, and a message for each line: CI shows only so much
// of a failure (test/nested/results.sh, annotate.sh).
func (l *lab) logAddressState(cluster string, wl func(args ...string) (string, error)) {
	show := func(lines, width int, out string) {
		all := strings.Split(strings.TrimSpace(out), "\n")
		for _, line := range all[max(0, len(all)-lines):] {
			line = strings.Join(strings.Fields(line), " ")
			l.t.Log(line[:min(len(line), width)])
		}
	}
	inCluster := func(lines, width int, args ...string) {
		out, err := wl(append(args, "--request-timeout=10s")...)
		show(lines, width, out+errText(err))
	}
	const columns = `custom-columns=N:.metadata.name,S:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-settled,` +
		`L:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-leaving`
	show(4, 100, "machine, settled, leaving:\n"+l.jsonpath("-n", l.ns, "get", "machines", "-l",
		"cluster.x-k8s.io/cluster-name="+cluster+",!cluster.x-k8s.io/control-plane", "--no-headers", "-o", columns))
	show(3, 200, "add-ons not deployed:\n"+l.jsonpath("-n", l.ns, "get", "helmreleaseproxies", "-o",
		`jsonpath={range .items[?(@.status.status!="deployed")]}{.spec.releaseName} {.status.status} {.status.conditions[0].message}{"\n"}{end}`))
	inCluster(3, 100, "get", "nodes", "-l", "!node-role.kubernetes.io/control-plane", "--no-headers", "-o", columns)
	inCluster(6, 110, "-n", "metallb-system", "get", "pods,l2advertisements,servicel2statuses", "--no-headers")
	inCluster(3, 130, "get", "pods,endpointslices", "-l", "app=smoke", "--no-headers", "-o", "wide")
	out, _ := wl("-n", "metallb-system", "logs", "-l", "app.kubernetes.io/component=speaker", "--prefix", "--tail=300", "--request-timeout=20s")
	show(4, 280, strings.Join(slices.DeleteFunc(strings.Split(out, "\n"), func(line string) bool {
		return !strings.Contains(line, `"level":"error"`) && !strings.Contains(line, `"level":"warn"`)
	}), "\n"))
	// A pod may wait for a volume that its node does not see (#260).
	inCluster(3, 180, "get", "volumeattachments", "--no-headers", "-o",
		"custom-columns=N:.spec.nodeName,V:.spec.source.persistentVolumeName,A:.status.attached,M:.status.attachmentMetadata")
	inCluster(3, 280, "get", "events", "--field-selector", "type=Warning", "--sort-by=.lastTimestamp", "--no-headers",
		"-o", "custom-columns=O:.involvedObject.name,R:.reason,M:.message")
	// Last: without the management cluster it ends the test.
	show(4, 160, "volumes on VMs:\n"+l.volumesOnVMs())
}

// volumesOnVMs lists the disks that Proxmox has attached to the tenant's
// VMs beside their own, with a change that is still pending.
func (l *lab) volumesOnVMs() string {
	px := l.proxmoxReader()
	res, err := px.Resources(context.Background())
	if err != nil {
		return err.Error()
	}
	var out strings.Builder
	for _, vm := range res.VMs {
		if !strings.Contains(vm.Pool, l.tenant) {
			continue
		}
		var conf []struct {
			Key            string
			Value, Pending any
			Delete         int
		}
		path := fmt.Sprintf("/nodes/%s/qemu/%d/pending", vm.Node, vm.VMID)
		if err := px.Get(context.Background(), path, nil, &conf); err != nil {
			fmt.Fprintf(&out, "%d: %v\n", vm.VMID, err)
			continue
		}
		for _, c := range conf {
			if strings.HasPrefix(c.Key, "scsi") && strings.Contains(fmt.Sprint(c.Value, c.Pending), "-pvc-") {
				fmt.Fprintf(&out, "%d %s: %v, pending %v, delete %d\n", vm.VMID, c.Key, c.Value, c.Pending, c.Delete)
			}
		}
	}
	return out.String()
}

func (l *lab) deleteTenant() {
	l.deleteAllClusters()
	_, _ = l.kubectl("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
}
