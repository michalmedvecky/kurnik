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

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const hostedYAML = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: %s, namespace: %s}
spec:
  topology:
    classRef: {name: SPIKECLASS, namespace: kurnik-system}
    version: v1.36.7
    workers:
      machineDeployments:
      - {class: worker, name: pool-1, replicas: 2}
    variables:
    - {name: nodeOS, value: %s}
    - {name: workerSize, value: {vcpus: 2, memoryGiB: 3, diskGiB: 30}}
`

// TestHostedCluster makes a cluster whose control plane runs in the
// management cluster (proposal 0003), with KURNIK_LAB_HOSTED=1 on an
// installation made with kurnik init --hosted. The lifecycle test covers
// what does not differ between the classes.
func TestHostedCluster(t *testing.T) {
	if os.Getenv("KURNIK_LAB_HOSTED") != "1" {
		t.Skip("KURNIK_LAB_HOSTED is not 1")
	}
	l := newLab(t)
	ctx := context.Background()
	px := l.proxmoxReader()
	// Exactly what the cluster reserves: 1 vCPU, 2 GiB and 10 GiB for the
	// control plane, 2 + 1 workers; and 10 GiB for volumes.
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 7, memoryGiB: 11, diskGiB: 110, clusters: 1}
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

	l.must(strings.ReplaceAll(fmt.Sprintf(hostedYAML, "app", l.ns, nodeOS()), "SPIKECLASS", os.Getenv("SPIKE_CLASS")), "apply", "-f", "-")
	kubeconfig := filepath.Join(t.TempDir(), "app.kubeconfig")
	l.eventually("workload kubeconfig", 10*time.Minute, func() string {
		v := l.jsonpath("-n", l.ns, "get", "secret", "app-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
		if !strings.Contains(v, "apiVersion") {
			return "no kubeconfig yet: " + l.jsonpath("-n", l.ns, "get", "pods", "--no-headers")
		}
		return writeFile(kubeconfig, v)
	})
	wl := func(stdin string, args ...string) (string, error) {
		cmd := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	l.eventually("two workers Ready", 25*time.Minute, func() string {
		out, _ := wl("", "get", "nodes", "--no-headers")
		if n := strings.Count(out, " Ready "); n != 2 {
			return fmt.Sprintf("%d nodes Ready: %.300s", n, out)
		}
		return ""
	})
	time.Sleep(time.Minute)
	l.newWebhookCheck(kubeconfig, wl)
	if os.Getenv("SPIKE_CLASS") != "" {
		return
	}
	admin := filepath.Join(t.TempDir(), "admin.kubeconfig")
	if out, err := exec.Command("kurnik", "kubeconfig", "app", "--tenant", l.tenant, "--context", l.context,
		"--admin", "--output", admin).CombinedOutput(); err != nil {
		t.Errorf("kurnik kubeconfig --admin: %v %s", err, out)
	} else if out, err := exec.Command("kubectl", "--kubeconfig", admin, "get", "nodes").CombinedOutput(); err != nil {
		t.Errorf("the administrator's certificate: %v %.300s", err, out)
	}
	if q := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.usage.reserved.vcpus} "+
		"{.status.usage.reserved.memoryGiB} {.status.usage.reserved.diskGiB}"); q != "7 11 100" {
		t.Errorf("reserved %q, want 7 11 100", q)
	}
	if members, err := poolMembers(ctx, px, pool); err != nil || len(members) != 2 {
		t.Errorf("%d VMs in the pool, want the 2 workers: %+v %v", len(members), members, err)
	}
	// The owner's file again, without the port the platform gave.
	if out, err := l.kubectl(fmt.Sprintf(hostedYAML, "app", l.ns, nodeOS()), "apply", "--dry-run=server", "-f", "-",
		"-o", "jsonpath={.spec.clusterNetwork.apiServerPort}"); err != nil || !strings.HasPrefix(strings.TrimSpace(out), "300") {
		t.Errorf("re-applying the cluster's file loses its port: %v %q", err, out)
	}
	l.hostedPodChecks()

	// Through Konnectivity: metrics, logs, exec.
	l.eventually("kubectl top nodes", 10*time.Minute, func() string {
		out, err := wl("", "top", "nodes", "--no-headers")
		if err != nil || strings.Count(out, "%") < 4 || strings.Contains(out, "<unknown>") {
			return fmt.Sprintf("%v %.200s", err, out)
		}
		return ""
	})
	l.cisChecks("app", "hosted", wl)
	l.hardeningChecks("app", "hosted", wl)
	if out, err := wl(smokeYAML, "apply", "-f", "-"); err != nil {
		t.Fatalf("smoke workload: %v\n%s", err, out)
	}
	var lb string
	l.eventually("LoadBalancer serves the page from the volume", 10*time.Minute, func() string {
		lb, _ = wl("", "get", "svc", "smoke", "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
		if lb == "" {
			return "no LoadBalancer address"
		}
		body, err := httpGet("http://" + lb)
		if err != nil || !strings.Contains(body, "kurnik-e2e") {
			return fmt.Sprintf("GET %s: %v %q", lb, err, body)
		}
		return ""
	})
	l.networkAnswersCheck(wl)
	if out, err := wl("", "exec", "deploy/smoke", "--", "cat", "/usr/share/nginx/html/index.html"); err != nil || !strings.Contains(out, "kurnik-e2e") {
		t.Errorf("kubectl exec: %v %q", err, out)
	}
	if out, err := wl("", "logs", "deploy/smoke"); err != nil {
		t.Errorf("kubectl logs: %v %q", err, out)
	}
	l.newWebhookCheck(kubeconfig, wl)

	// Sign-in: the API server asks the provider from the tenant's network.
	if issuer := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation",
		"-o", "jsonpath={.data.oidcIssuerURL}"); issuer != "" {
		l.signInChecks("app", issuer, wl)
		l.hostedTokenLimitCheck(issuer)
	}
	l.isolationChecks(ctx, px, installPrefix(pool, l.tenant), pool, lb, wl)
	l.hostedOther(wl)
	l.hostedLossChecks(wl)
	l.hostedLoadCheck(wl)

	// The cluster's own state survives the management cluster.
	if out, err := wl("", "create", "configmap", "before-restore"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	l.restoreCheck("app", lb, wl)
	l.eventually("the hosted cluster has its state after the restore", 10*time.Minute, func() string {
		if out, err := wl("", "get", "configmap/before-restore", "deployment/smoke"); err != nil {
			return fmt.Sprintf("%v %.300s", err, out)
		}
		out, err := wl("", "get", "nodes", "--no-headers")
		if err != nil || strings.Count(out, " Ready ") != 2 {
			return fmt.Sprintf("%v %.300s", err, out)
		}
		return ""
	})

	l.hostedUpgradeCheck(lb, wl)

	disk := l.keepSmokeVolume("app", wl)
	// Nothing else stays: VMs, DataStore, etcd and its volume.
	l.must("", "-n", l.ns, "delete", "cluster", "app", "--wait=true", "--timeout=15m")
	l.policiesWereRead("app")
	if left, err := poolMembers(ctx, px, pool); err != nil || len(left) > 0 {
		t.Errorf("pool %s after the cluster is gone: %+v %v", pool, left, err)
	}
	l.eventually("datastore gone", 5*time.Minute, func() string {
		out := l.jsonpath("get", "datastores.kamaji.clastix.io", "-o", "name") +
			l.jsonpath("-n", l.ns, "get", "statefulsets,persistentvolumeclaims,tenantcontrolplanes", "-o", "name")
		return strings.TrimSpace(out)
	})
	l.reuseCheck(disk)
	l.must("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
	if _, err := poolMembers(ctx, px, pool); !proxmox.IsNotFound(err) {
		t.Errorf("pool %s is still on Proxmox after the tenant was deleted (%v)", pool, err)
	}
}

// hostedPodChecks looks at the control plane's pods and its etcd: no token of
// the management cluster, limits on every container.
func (l *lab) hostedPodChecks() {
	l.t.Helper()
	var pods struct {
		Items []struct {
			Metadata struct {
				Name   string
				Labels map[string]string
			}
			Spec struct {
				Containers []struct {
					Name         string
					Resources    struct{ Limits map[string]string }
					VolumeMounts []struct{ MountPath string }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(l.must("", "-n", l.ns, "get", "pods", "-o", "json")), &pods); err != nil {
		l.t.Fatal(err)
	}
	seen := map[string]int{}
	for _, p := range pods.Items {
		kind := ""
		switch {
		case p.Metadata.Labels["kamaji.clastix.io/name"] != "":
			kind = "control plane"
		case p.Metadata.Labels["app.kubernetes.io/name"] == "etcd":
			kind = "etcd"
		default:
			continue
		}
		seen[kind]++
		for _, c := range p.Spec.Containers {
			if c.Resources.Limits["memory"] == "" || c.Resources.Limits["cpu"] == "" {
				l.t.Errorf("%s: container %s has no limits: %v", p.Metadata.Name, c.Name, c.Resources.Limits)
			}
			for _, m := range c.VolumeMounts {
				if strings.HasPrefix(m.MountPath, "/var/run/secrets/kubernetes.io") {
					l.t.Errorf("%s: container %s has a token of the management cluster", p.Metadata.Name, c.Name)
				}
			}
		}
	}
	if seen["control plane"] < 2 || seen["etcd"] != 1 {
		l.t.Errorf("pods of the hosted control plane: %v, want 2 replicas and 1 etcd", seen)
	}
}

// hostedOther makes a second hosted cluster, without workers, as the
// neighbour the first must not reach. Policies are per cluster, so one in the
// same namespace proves the same as one of another tenant. Then it is deleted
// the way that hurts most: the garbage collector takes a Cluster's dependents
// at once, which must not strand its control plane.
func (l *lab) hostedOther(wl func(string, ...string) (string, error)) {
	l.must("", "patch", "tenant", l.tenant, "--type=merge", "-p",
		`{"spec":{"quota":{"vcpus":8,"memoryGiB":13,"diskGiB":120,"clusters":2}}}`)
	l.must(fmt.Sprintf(`apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: other, namespace: %s}
spec:
  topology:
    classRef: {name: hosted-v0.6.0, namespace: kurnik-system}
    version: v1.36.7
`, l.ns), "apply", "-f", "-")
	l.eventually("the second hosted control plane is up", 15*time.Minute, func() string {
		if l.jsonpath("-n", l.ns, "get", "cluster", "other", "-o",
			"jsonpath={.status.initialization.controlPlaneInitialized}") != "true" {
			return "not initialized: " + l.jsonpath("-n", l.ns, "get", "pods", "--no-headers")
		}
		return ""
	})
	l.hostedReachChecks("other", wl)
	// An owner cannot let go of the etcd by dropping the finalizers.
	if out, err := l.kubectl("", "-n", l.ns, "patch", "cluster", "other", "--type=merge", "--dry-run=server",
		"-p", `{"metadata":{"finalizers":null}}`, "--as=e2e-owner", "--as-group="+l.owners); err == nil ||
		!strings.Contains(out, "loses finalizer") {
		l.t.Errorf("an owner drops the finalizers: %v %s", err, out)
	}
	l.must("", "-n", l.ns, "delete", "cluster", "other", "--cascade=foreground", "--wait=true", "--timeout=10m")
	l.policiesWereRead("other")
	left := l.jsonpath("-n", l.ns, "get", "statefulsets,persistentvolumeclaims,networkpolicies,tenantcontrolplanes,pods",
		"-o", "name") + "\n" + l.jsonpath("get", "datastores.kamaji.clastix.io", "-o", "name")
	for o := range strings.Lines(left) {
		if strings.Contains(o, "other") {
			l.t.Errorf("left after the second cluster: %s", o)
		}
	}
}

// hostedReachChecks proves the network policies: the cluster's administrator
// has its API server call addresses in and around the management cluster, by
// an admission webhook with a URL, and none may answer. Each target is first
// shown to answer from a pod without policies in the management cluster,
// except the etcds, which have a policy of their own.
func (l *lab) hostedReachChecks(other string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	pod := func(ns, sel string) string {
		ip, _, _ := strings.Cut(l.jsonpath("-n", ns, "get", "pods", "-l", sel, "-o", "jsonpath={.items[*].status.podIP}"), " ")
		return ip
	}
	endpoint := l.jsonpath("get", "proxmoxenvironment", l.environment, "-o", "jsonpath={.spec.endpoint.urls[0]}")
	targets := map[string]string{
		"the management API": l.jsonpath("get", "service", "kubernetes", "-o", "jsonpath={.spec.clusterIP}") + ":443",
		"the operator":       pod("kurnik-system", "control-plane=controller-manager") + ":9443",
		"Kamaji":             pod("kamaji-system", "app.kubernetes.io/name=kamaji") + ":9443",
		"the Proxmox API":    strings.TrimPrefix(strings.TrimSuffix(strings.TrimSuffix(endpoint, "/"), "/api2/json"), "https://"),
		"its etcd's metrics": pod(l.ns, "app.kubernetes.io/name=etcd,app.kubernetes.io/instance=app") + ":2381",
		"another etcd":       pod(l.ns, "app.kubernetes.io/name=etcd,app.kubernetes.io/instance="+other) + ":2379",
		"another control plane": pod(l.ns, "component.kamaji.clastix.io/datastore="+l.ns+"."+other) + ":" +
			l.jsonpath("-n", l.ns, "get", "cluster", other, "-o", "jsonpath={.spec.clusterNetwork.apiServerPort}"),
	}
	for what, addr := range targets {
		host, port, _ := strings.Cut(addr, ":")
		if host == "" {
			t.Errorf("no address of %s to probe", what)
			continue
		}
		out, err := l.kubectl("", "-n", "default", "run", "reach", "--image=busybox:1.37", "--restart=Never", "--rm", "-i",
			"--quiet", "--pod-running-timeout=3m", "--command", "--", "sh", "-c", "sleep 2; nc -z -w 5 "+host+" "+port+" && echo reached")
		if !strings.Contains(what, "etcd") && !strings.Contains(out, "reached") {
			t.Errorf("%s at %s does not answer from an ordinary pod, so the probe would prove nothing: %v %q", what, addr, err, out)
			continue
		}
		if out, err := wl(fmt.Sprintf(webhookYAML, addr), "apply", "-f", "-"); err != nil {
			t.Fatalf("webhook: %v %s", err, out)
		}
		// Admission webhooks take a few seconds to be seen; until then the
		// ConfigMap is made.
		answer := ""
		for range 12 {
			if answer, err = wl("", "-n", "default", "create", "configmap", "reach", "--dry-run=server"); err != nil {
				break
			}
			time.Sleep(5 * time.Second)
		}
		if !strings.Contains(answer, "failed calling webhook") ||
			(!strings.Contains(answer, "deadline exceeded") && !strings.Contains(answer, "timeout")) {
			t.Errorf("the tenant's API server gets an answer from %s at %s: %q", what, addr, answer)
		} else {
			t.Logf("the tenant's API server does not reach %s at %s", what, addr)
		}
		if out, err := wl("", "delete", "validatingwebhookconfiguration", "reach"); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		time.Sleep(5 * time.Second)
	}
}

const webhookYAML = `apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: reach}
webhooks:
- name: reach.example.com
  admissionReviewVersions: [v1]
  sideEffects: None
  timeoutSeconds: 8
  clientConfig: {url: "https://%s/x"}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [configmaps]}]
  namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}
`
