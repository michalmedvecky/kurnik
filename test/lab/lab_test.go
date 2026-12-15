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

// Package lab is the end-to-end test against a real Proxmox VE (PoC of work
// package W2). It needs a management cluster where `kurnik init` ran, and
// creates and deletes one tenant with one cluster:
//
//	KURNIK_LAB_CONTEXT      kubectl context of the management cluster
//	KURNIK_LAB_ENVIRONMENT  name of the ProxmoxEnvironment
//	KURNIK_LAB_SUBNET       tenant subnet, e.g. 198.51.100.0/24: gateway .1, nodes .20-.99,
//	                        load balancers .200-.219
//	KURNIK_LAB_STORAGE      storage for disks, e.g. san
//
// Run: go test -tags=lab ./test/lab/ -timeout 60m -v
package lab

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type lab struct {
	t           *testing.T
	context     string
	environment string
	subnet      string // a.b.c
	storage     string
	tenant      string
	ns          string
}

func newLab(t *testing.T) *lab {
	l := &lab{t: t,
		context:     os.Getenv("KURNIK_LAB_CONTEXT"),
		environment: os.Getenv("KURNIK_LAB_ENVIRONMENT"),
		storage:     os.Getenv("KURNIK_LAB_STORAGE"),
	}
	cidr := os.Getenv("KURNIK_LAB_SUBNET")
	if l.context == "" || l.environment == "" || cidr == "" || l.storage == "" {
		t.Skip("set KURNIK_LAB_CONTEXT, KURNIK_LAB_ENVIRONMENT, KURNIK_LAB_SUBNET and KURNIK_LAB_STORAGE")
	}
	l.subnet = cidr[:strings.LastIndex(cidr, ".")]
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	l.tenant = fmt.Sprintf("e2e-%x", b)
	l.ns = "tenant-" + l.tenant
	return l
}

func (l *lab) kubectl(stdin string, args ...string) (string, error) {
	cmd := exec.Command("kubectl", append([]string{"--context", l.context}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (l *lab) must(stdin string, args ...string) string {
	l.t.Helper()
	out, err := l.kubectl(stdin, args...)
	if err != nil {
		l.t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// eventually polls f until it returns "" or the timeout passes; f returns
// what is still missing.
func (l *lab) eventually(what string, timeout time.Duration, f func() string) {
	l.t.Helper()
	start := time.Now()
	missing := ""
	for time.Since(start) < timeout {
		if missing = f(); missing == "" {
			l.t.Logf("%s after %s", what, time.Since(start).Round(time.Second))
			return
		}
		time.Sleep(10 * time.Second)
	}
	l.t.Fatalf("%s: not reached in %s: %s", what, timeout, missing)
}

func (l *lab) jsonpath(args ...string) string {
	out, _ := l.kubectl("", args...)
	return strings.TrimSpace(out)
}

// proxmoxReader returns a client with the platform token and no guard: it
// can read but every change is refused.
func (l *lab) proxmoxReader() *proxmox.Client {
	var env struct {
		Spec struct {
			Endpoint struct {
				URLs               []string `json:"urls"`
				CABundle           string   `json:"caBundle"`
				InsecureSkipVerify bool     `json:"insecureSkipVerify"`
			} `json:"endpoint"`
			CredentialsRef struct{ Name string } `json:"credentialsRef"`
		} `json:"spec"`
	}
	raw := l.must("", "get", "proxmoxenvironment", l.environment, "-o", "json")
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		l.t.Fatal(err)
	}
	get := func(key string) string {
		return l.jsonpath("-n", "kurnik-system", "get", "secret", env.Spec.CredentialsRef.Name,
			"-o", "go-template={{index .data \""+key+"\" | base64decode}}")
	}
	c, err := proxmox.NewClient(strings.TrimRight(env.Spec.Endpoint.URLs[0], "/"), get("token"), get("secret"),
		[]byte(env.Spec.Endpoint.CABundle), env.Spec.Endpoint.InsecureSkipVerify, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return c
}

func TestTenantClusterLifecycle(t *testing.T) {
	l := newLab(t)
	ctx := context.Background()
	px := l.proxmoxReader()
	t.Logf("tenant %s", l.tenant)

	// 1. A tenant.
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 12, memoryGiB: 24, diskGiB: 200, clusters: 1}
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
      loadBalancerAddresses: [%[3]s.200-%[3]s.219]
    snat: true
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage), "apply", "-f", "-")
	tenantDeleted := false
	t.Cleanup(func() {
		if !tenantDeleted && os.Getenv("KURNIK_LAB_KEEP") == "" {
			_, _ = l.kubectl("", "delete", "cluster", "--all", "-n", l.ns, "--wait=true", "--timeout=15m")
			_, _ = l.kubectl("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
		}
	})
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	var status struct {
		Proxmox struct {
			Pool, User, Vnet, BootstrapStorage string
		} `json:"proxmox"`
	}
	_ = json.Unmarshal([]byte(l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status}")), &status)
	if status.Proxmox.Pool == "" || status.Proxmox.Vnet == "" {
		t.Fatalf("tenant status lacks its Proxmox objects: %+v", status)
	}
	if err := px.Get(ctx, "/pools/"+status.Proxmox.Pool, nil, nil); err != nil {
		t.Fatalf("pool %s is not on Proxmox: %v", status.Proxmox.Pool, err)
	}

	// 2. Over quota is refused with a reason (1 control plane + 3 workers of 4 vCPUs > 12).
	l.must(fmt.Sprintf(clusterYAML, "too-big", l.ns, 3), "apply", "-f", "-")
	l.eventually("over-quota refusal", 2*time.Minute, func() string {
		r := l.jsonpath("-n", l.ns, "get", "cluster", "too-big",
			"-o", `jsonpath={.metadata.annotations.kurnik\.run/refused}`)
		if !strings.HasPrefix(r, "OverQuota") {
			return "refusal annotation is " + r
		}
		if p := l.jsonpath("-n", l.ns, "get", "cluster", "too-big", "-o", "jsonpath={.spec.paused}"); p != "true" {
			return "cluster is not paused"
		}
		return ""
	})
	l.must("", "-n", l.ns, "delete", "cluster", "too-big", "--wait=true")

	// 3. A cluster that fits.
	l.must(fmt.Sprintf(clusterYAML, "app", l.ns, 1), "apply", "-f", "-")
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "app.kubeconfig")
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
	l.eventually("two nodes Ready", 25*time.Minute, func() string {
		out, _ := wl("", "get", "nodes", "--no-headers")
		if n := strings.Count(out, " Ready "); n < 2 {
			return fmt.Sprintf("%d nodes Ready", n)
		}
		return ""
	})

	// 4. A workload with a volume behind a LoadBalancer.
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
	if !strings.HasPrefix(lb, l.subnet+".2") {
		t.Errorf("LoadBalancer address %s is not from the tenant's range", lb)
	}

	// 5. Deleting the cluster leaves nothing in the tenant's pool or on the storage.
	vmid := l.jsonpath("-n", l.ns, "get", "cluster", "app",
		"-o", `jsonpath={.metadata.annotations.kurnik\.run/controller-vmid}`)
	l.must("", "-n", l.ns, "delete", "cluster", "app", "--wait=true", "--timeout=15m")
	var pool struct {
		Members []struct{ VMID int } `json:"members"`
	}
	if err := px.Get(ctx, "/pools/"+status.Proxmox.Pool, nil, &pool); err != nil || len(pool.Members) > 0 {
		t.Errorf("pool %s after the cluster is gone: %+v %v", status.Proxmox.Pool, pool.Members, err)
	}
	if vmid == "" {
		t.Error("the cluster had no controller VMID annotation; cannot check its volumes")
	}
	var nodes []struct{ Node string }
	if err := px.Get(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		t.Fatalf("listing Proxmox nodes: %v (%d nodes)", err, len(nodes))
	}
	for _, n := range nodes {
		var vols []struct{ VolID string }
		if err := px.Get(ctx, "/nodes/"+n.Node+"/storage/"+l.storage+"/content", map[string][]string{"vmid": {vmid}}, &vols); err != nil {
			t.Errorf("listing %s on %s: %v", l.storage, n.Node, err)
		}
		if len(vols) > 0 {
			t.Errorf("volumes of controller VMID %s left on %s: %+v", vmid, n.Node, vols)
		}
	}

	// 6. Deleting the tenant removes its Proxmox objects.
	l.must("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
	tenantDeleted = true
	for _, p := range []string{"/pools/" + status.Proxmox.Pool, "/access/users/" + status.Proxmox.User,
		"/storage/" + status.Proxmox.BootstrapStorage, "/cluster/sdn/vnets/" + status.Proxmox.Vnet} {
		if err := px.Get(ctx, p, nil, nil); !proxmox.IsNotFound(err) {
			t.Errorf("%s is still on Proxmox after the tenant was deleted (%v)", p, err)
		}
	}
}

const clusterYAML = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: %s, namespace: %s}
spec:
  topology:
    classRef: {name: standard-v0.1.0, namespace: kurnik-system}
    version: v1.36.7
    controlPlane: {replicas: 1}
    workers:
      machineDeployments:
      - {class: worker, name: pool-1, replicas: %d}
`

const smokeYAML = `apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: smoke}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: smoke}
spec:
  selector: {matchLabels: {app: smoke}}
  template:
    metadata: {labels: {app: smoke}}
    spec:
      containers:
      - name: web
        image: nginx:1.29
        command: ["/bin/sh", "-c", "echo kurnik-e2e > /usr/share/nginx/html/index.html && exec nginx -g 'daemon off;'"]
        volumeMounts: [{name: data, mountPath: /usr/share/nginx/html}]
      volumes: [{name: data, persistentVolumeClaim: {claimName: smoke}}]
---
apiVersion: v1
kind: Service
metadata: {name: smoke}
spec: {type: LoadBalancer, selector: {app: smoke}, ports: [{port: 80}]}
`

func httpGet(url string) (string, error) {
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func writeFile(path, content string) string {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err.Error()
	}
	return ""
}
