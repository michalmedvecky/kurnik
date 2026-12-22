//go:build lab

package lab

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestAddressTrial is a trial for issue 197, never to be merged: how long an
// address is silent without the API and after its node died, with Cilium's
// announcements and with MetalLB's.
func TestAddressTrial(t *testing.T) {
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
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	const cluster = "app"
	l.must(l.clusterFile(cluster, 2), "apply", "-f", "-")
	kubectl := l.workload(cluster)
	wl := func(stdin string, args ...string) (string, error) {
		if stdin == "" {
			return kubectl(args...)
		}
		file := t.TempDir() + "/stdin.yaml"
		if msg := writeFile(file, stdin); msg != "" {
			return msg, fmt.Errorf("writing %s", file)
		}
		return kubectl(append(args, "-f", file)...)
	}
	try := func(stdin string, args ...string) {
		t.Helper()
		if out, err := wl(stdin, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	nodesReady := func() string {
		out, err := wl("", "get", "nodes", "-o", `jsonpath={range .items[*]}{.status.conditions[?(@.type=="Ready")].status} {end}`, "--request-timeout=5s")
		if err != nil || strings.TrimSpace(out) != "True True True" {
			return errText(err) + out
		}
		return ""
	}
	l.eventually("three nodes are Ready", 40*time.Minute, nodesReady)
	l.must("", "-n", l.ns, "patch", "cluster", cluster, "--type=merge", "-p", `{"spec":{"paused":true}}`)

	config := t.TempDir() + "/kubeconfig"
	raw := l.jsonpath("-n", l.ns, "get", "secret", cluster+"-kubeconfig", "-o", "jsonpath={.data.value}")
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, b, 0o600); err != nil {
		t.Fatal(err)
	}
	helm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("helm", append(args, "--kubeconfig", config, "--wait", "--timeout", "10m")...).CombinedOutput(); err != nil {
			t.Fatalf("helm %v: %v %s", args, err, out)
		}
	}
	pve := func(cmd string) string {
		t.Helper()
		out, err := exec.Command("ssh", "-q", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
			"-i", os.Getenv("WORK")+"/id_ed25519", "root@192.0.2.10", cmd).CombinedOutput()
		if err != nil {
			t.Logf("%s: %v %s", cmd, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	vms := map[string]string{} // by name
	for _, line := range strings.Split(pve(`qm list | awk '$1 >= 7100 && $3 == "running" {print $1, $2}'`), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			vms[f[1]] = f[0]
		}
	}
	control, _ := wl("", "get", "nodes", "-l", "node-role.kubernetes.io/control-plane", "-o", "jsonpath={.items[0].metadata.name}")
	t.Logf("VMs %v, control plane %s", vms, control)
	if vms[control] == "" {
		t.Fatal("no VM of the control plane")
	}

	addr := ""
	app := strings.Replace(rollYAML, "    spec:\n      containers:", `    spec:
      affinity:
        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
          - {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {app: roll}}}
      containers:`, 1)
	workload := func() {
		try(app, "apply")
		l.eventually("the address answers", 10*time.Minute, func() string {
			if out, err := wl("", "rollout", "status", "deploy/roll", "--timeout=5s"); err != nil {
				return out
			}
			addr, _ = wl("", "get", "svc", "roll", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
			if addr == "" {
				return "no address"
			}
			_, err := httpGet("http://" + addr)
			return errText(err)
		})
	}
	// announcer is the VM that the router sends the address to.
	announcer := func() string {
		_, _ = httpGet("http://" + addr)
		mac := strings.ToUpper(pve("ip neigh show to " + addr + " | grep -o '..:..:..:..:..:..' | head -1"))
		for name, id := range vms {
			if mac != "" && strings.Contains(strings.ToUpper(pve("qm config "+id+" | grep ^net0")), mac) {
				return name
			}
		}
		t.Fatalf("nobody announces %s (%q)", addr, mac)
		return ""
	}
	watch := func(what string, f func()) {
		stop, done := make(chan struct{}), make(chan []silence)
		go func() { done <- silencesOf(newConnections(), "http://"+addr, stop) }()
		time.Sleep(10 * time.Second)
		start := time.Now()
		f()
		time.Sleep(75 * time.Second)
		close(stop)
		all := <-done
		said := ""
		for _, s := range all {
			if s.lasted() >= 2*time.Second {
				said += fmt.Sprintf(" from %+ds for %ds,", int(s.from.Sub(start).Seconds()), int(s.lasted().Seconds()))
			}
		}
		measured(t, "%s: silent%s", what, strings.TrimSuffix(said+" (end)", ", (end)"))
	}
	guest := func(cmd string) string {
		return pve("qm guest exec " + vms[control] + " --timeout 60 -- bash -c '" + cmd + "'")
	}
	noAPI := func(who string, vm bool) {
		how := "API server and etcd stopped"
		if vm {
			how = "control-plane VM stopped"
		}
		watch(who+", "+how+" for 6 min, router forgets the address after 120 s and 240 s", func() {
			if vm {
				pve("qm stop " + vms[control])
			} else {
				t.Log(guest("mkdir -p /root/away && mv /etc/kubernetes/manifests/kube-apiserver.yaml /etc/kubernetes/manifests/etcd.yaml /root/away/"))
			}
			for range 2 {
				time.Sleep(2 * time.Minute)
				t.Log(pve("ip neigh show to " + addr + "; d=$(ip -o neigh show to " + addr + " | sed \"s/.* dev \\([^ ]*\\).*/\\1/\"); " +
					"ip neigh del " + addr + " dev $d; ip neigh show to " + addr))
			}
			time.Sleep(2 * time.Minute)
			t.Log(pve("ip neigh show to " + addr))
			if vm {
				pve("qm start " + vms[control])
			} else {
				t.Log(guest("mv /root/away/*.yaml /etc/kubernetes/manifests/"))
			}
			l.eventually("the nodes are Ready again", 15*time.Minute, nodesReady)
		})
	}
	deadNode := func(who string) {
		n := announcer()
		watch(who+", its node dies ("+n[len(n)-5:]+")", func() {
			pve("qm stop " + vms[n])
			time.Sleep(150 * time.Second)
			pve("qm start " + vms[n])
			l.eventually("the nodes are Ready again", 15*time.Minute, nodesReady)
		})
		l.eventually("both pods run", 10*time.Minute, func() string {
			out, err := wl("", "rollout", "status", "deploy/roll", "--timeout=5s")
			if err != nil {
				return out
			}
			return ""
		})
	}

	workload()
	noAPI("Cilium", false)
	noAPI("Cilium", true)
	deadNode("Cilium")

	try(app, "delete", "--wait=true")
	try("", "delete", "ciliuml2announcementpolicies,ciliumloadbalancerippools", "--all")
	helm("upgrade", "cilium", "cilium", "--repo", "https://helm.cilium.io/", "--version", "1.20.5", "-n", "kube-system",
		"--reuse-values", "--set", "l2announcements.enabled=false")
	helm("install", "metallb", "metallb", "--repo", "https://metallb.github.io/metallb", "--version", "0.16.2",
		"-n", "metallb-system", "--create-namespace", "--set", "frrk8s.enabled=false", "--set", "speaker.frr.enabled=false")
	pool := fmt.Sprintf(`apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata: {name: kurnik, namespace: metallb-system}
spec: {addresses: [%[1]s.200-%[1]s.219]}
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata: {name: kurnik, namespace: metallb-system}
spec:
  ipAddressPools: [kurnik]
  nodeSelectors:
  - matchExpressions:
    - {key: node-role.kubernetes.io/control-plane, operator: DoesNotExist}
    - {key: node.cluster.x-k8s.io/kurnik-leaving, operator: DoesNotExist}
`, l.subnet)
	l.eventually("MetalLB takes its pool", 5*time.Minute, func() string {
		out, err := wl(pool, "apply")
		if err != nil {
			return out
		}
		return ""
	})
	workload()
	out, _ := wl("", "top", "pod", "-n", "metallb-system", "--no-headers")
	pods, _ := wl("", "get", "pods", "-n", "metallb-system", "--no-headers")
	measured(t, "MetalLB pods: %s | %s", strings.Join(strings.Fields(out), " "), strings.Join(strings.Fields(pods), " "))
	noAPI("MetalLB", false)
	noAPI("MetalLB", true)
	deadNode("MetalLB")
	n := announcer()
	watch("MetalLB, its node dies while the API is away", func() {
		pve("qm stop " + vms[control])
		time.Sleep(90 * time.Second)
		pve("qm stop " + vms[n])
		time.Sleep(150 * time.Second)
		pve("qm start " + vms[control] + "; qm start " + vms[n])
		l.eventually("the nodes are Ready again", 15*time.Minute, nodesReady)
	})
}
