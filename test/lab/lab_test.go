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
// Optional: KURNIK_LAB_RESTORE=1 destroys the kind management cluster after
// step 4 and restores it with kurnik backup and kurnik restore (needs kurnik
// on PATH); the rest of the test runs against the restored cluster.
//
// Optional: KURNIK_LAB_NODE_MEMORY_GIB gives every node that much memory
// instead of the class defaults (4 and 8 GiB), for small test machines; the
// vCPUs and disks, which the quota checks count, stay the class defaults.
//
// Optional: KURNIK_LAB_CONTROL_PLANES=3 gives the clusters of TestClassMove
// (KURNIK_LAB_MOVE=1) and TestEtcdRestore (KURNIK_LAB_ETCD_RESTORE=1) three
// control-plane nodes; run those tests alone (-run) then.
//
// Optional: KURNIK_LAB_LOGS is a folder for the logs of a control plane whose
// API was silent for too long after a node was lost.
//
// Optional: KURNIK_LAB_CONSOLE is the address that kurnik console prints, without
// the last slash. TestClassMove and TestKubernetesUpgrade then work in it with a
// browser, signed in with the kubeconfig context KURNIK_LAB_CONSOLE_CONTEXT, a
// user in KURNIK_LAB_OWNER_GROUP. Needs Node.js, Chrome and npm ci in console/.
//
// Optional: KURNIK_LAB_NODE_OS=flatcar makes the nodes Flatcar instead of
// Ubuntu (class variable nodeOS); its node template must be imported.
//
// Optional, with an identity provider (kurnik init --oidc-issuer-url) that
// has the password grant: KURNIK_LAB_OIDC_CLIENT (id:secret),
// KURNIK_LAB_OIDC_OWNER and KURNIK_LAB_OIDC_OTHER (user:password; both, or
// neither) sign in to the workload cluster. KURNIK_LAB_OWNER_GROUP is then
// the group of the first user only.
// KURNIK_LAB_OIDC_TENANT_CLIENT (id:secret) is another client there, which the
// tenant of TestTenantClusterLifecycle gets as its own.
// It also needs kurnik and kubelogin (as kubectl-oidc_login) on PATH.
// KURNIK_LAB_CONSOLE_URL is the address of the web console in the management
// cluster, if it is installed (kurnik init --console-url): these users, and
// KURNIK_LAB_OIDC_ADMIN of the --console-admin-group, sign in to it with a
// browser. It needs node, Chrome and console/node_modules.
//
// Run: go test -tags=lab ./test/lab/ -timeout 100m -v
package lab

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/michalmedvecky/kurnik/internal/controller"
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
	owners      string // the group that owns the tenant
	oidcClient  string // id:secret of the tenant's client at the identity provider
}

func newLab(t *testing.T) *lab {
	l := &lab{t: t,
		context:     os.Getenv("KURNIK_LAB_CONTEXT"),
		environment: os.Getenv("KURNIK_LAB_ENVIRONMENT"),
		storage:     os.Getenv("KURNIK_LAB_STORAGE"),
		oidcClient:  os.Getenv("KURNIK_LAB_OIDC_CLIENT"),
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
	if l.owners = os.Getenv("KURNIK_LAB_OWNER_GROUP"); l.owners == "" {
		l.owners = l.tenant + "-owners"
	}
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

	// 1. A tenant, with 10 GiB of disk beyond what its cluster reserves, for volumes.
	tenantFile := fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 12, memoryGiB: 24, diskGiB: 210, clusters: 1}
  owners: ["group:%[5]s"]
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
      loadBalancerAddresses: [%[3]s.200-%[3]s.219]
    snat: true
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage, l.owners)
	if own := os.Getenv("KURNIK_LAB_OIDC_TENANT_CLIENT"); own != "" {
		l.oidcClient = own
		id, _, _ := strings.Cut(own, ":")
		tenantFile += "  oidcClientID: " + id + "\n"
	}
	l.must(tenantFile, gitOpsApply...)
	tenantDeleted := false
	t.Cleanup(func() {
		if !tenantDeleted && os.Getenv("KURNIK_LAB_KEEP") == "" {
			l.deleteAllClusters()
			_, _ = l.kubectl("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
		}
	})
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	l.consoleSignIn()
	var status struct {
		Proxmox struct {
			Pool, User, Vnet, BootstrapStorage string
			Tokens                             []struct{ Component, ID string }
		} `json:"proxmox"`
	}
	_ = json.Unmarshal([]byte(l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status}")), &status)
	// The tenant's users: its one user (tenants made before decision 0030)
	// or a user per token (point 6).
	tenantUsers := []string{status.Proxmox.User}
	csiToken := status.Proxmox.User + "!csi"
	if status.Proxmox.User == "" {
		tenantUsers = nil
		for _, tk := range status.Proxmox.Tokens {
			u, _, _ := strings.Cut(tk.ID, "!")
			tenantUsers = append(tenantUsers, u)
			if tk.Component == proxmox.ComponentCSI {
				csiToken = tk.ID
			}
		}
		if len(tenantUsers) != len(proxmox.Components) {
			t.Fatalf("tenant status names neither a user nor a token per component: %+v", status.Proxmox)
		}
	}
	if status.Proxmox.Pool == "" || status.Proxmox.Vnet == "" {
		t.Fatalf("tenant status lacks its Proxmox objects: %+v", status)
	}
	if _, err := poolMembers(ctx, px, status.Proxmox.Pool); err != nil {
		t.Fatalf("pool %s is not on Proxmox: %v", status.Proxmox.Pool, err)
	}
	// What kurnik init made on Proxmox (decision 0030, points 1, 5 and 6).
	inst := installPrefix(status.Proxmox.Pool, l.tenant)
	if _, err := poolMembers(ctx, px, proxmox.ParentPool(inst)); err != nil {
		t.Errorf("parent pool %s is not on Proxmox: %v", proxmox.ParentPool(inst), err)
	}
	// The group list, not a single group: reading one needs Sys.Audit or
	// Group.Allocate on /access/groups, which the narrow platform token
	// has not; the list shows the groups it may modify.
	var groups []struct {
		GroupID string `json:"groupid"`
	}
	if err := px.Get(ctx, "/access/groups", nil, &groups); err != nil {
		t.Errorf("listing groups: %v", err)
	}
	for _, comp := range proxmox.Components {
		g := proxmox.ComponentGroup(inst, comp)
		if !slices.ContainsFunc(groups, func(x struct {
			GroupID string `json:"groupid"`
		}) bool {
			return x.GroupID == g
		}) {
			t.Errorf("group %s is not on Proxmox (or not listed to this token)", g)
		}
	}
	var groupACLs []struct{ Path, RoleID, Type, UGID string }
	if err := px.Get(ctx, "/access/acl", nil, &groupACLs); err != nil {
		t.Errorf("reading ACLs: %v", err)
	}
	if !slices.ContainsFunc(groupACLs, func(a struct{ Path, RoleID, Type, UGID string }) bool {
		return a.Type == "group" && a.UGID == proxmox.ComponentGroup(inst, proxmox.ComponentCAPMOX) && a.Path == "/" &&
			a.RoleID == proxmox.AuditRole(inst)
	}) {
		t.Errorf("group %s has no %s on / (kurnik init grants it)", proxmox.ComponentGroup(inst, proxmox.ComponentCAPMOX), proxmox.AuditRole(inst))
	}
	if !slices.ContainsFunc(groupACLs, func(a struct{ Path, RoleID, Type, UGID string }) bool {
		return a.Type == "group" && a.UGID == proxmox.StorageGroup(inst, l.storage) && a.Path == "/storage/"+l.storage
	}) {
		t.Errorf("group %s has no grant on storage %s (kurnik init grants it)", proxmox.StorageGroup(inst, l.storage), l.storage)
	}
	if status.Proxmox.User == "" {
		l.storageGroupCheck(ctx, px, inst, status.Proxmox.Tokens)
		// A new tenant gets one of the bootstrap storages kurnik init made.
		if !proxmox.IsSharedBootstrap(inst, status.Proxmox.BootstrapStorage) {
			t.Errorf("tenant's bootstrap storage %q is none of kurnik init's %sbs-<n>", status.Proxmox.BootstrapStorage, inst)
		}
	}

	// 2. Over quota is refused with a reason (1 control plane + 3 workers of 4 vCPUs > 12).
	l.must(l.clusterFile("too-big", 3), "apply", "-f", "-")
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

	// 2a. At most 10 clusters of so small a quota may wait. One that its owner
	// paused is deleted like the others.
	var waiting strings.Builder
	names := make([]string, 0, 10)
	for i := range 10 {
		names = append(names, fmt.Sprintf("waiting-%d", i))
		c := l.clusterFile(names[i], 3)
		if i == 0 {
			c = strings.Replace(c, "\nspec:\n", "\nspec:\n  paused: true\n", 1)
		}
		waiting.WriteString("---\n" + c)
	}
	l.must(waiting.String(), "apply", "-f", "-")
	if out, err := l.kubectl(l.clusterFile("one-more", 1), "apply", "--dry-run=server", "-f", "-"); err == nil ||
		!strings.Contains(out, "[TooManyWaiting]") {
		t.Errorf("a cluster beside 10 waiting ones: want [TooManyWaiting], got %v\n%s", err, out)
	}
	l.must("", append([]string{"-n", l.ns, "delete", "cluster", "--wait=true", "--timeout=3m"}, names...)...)

	// 3. A cluster that fits.
	l.must(l.clusterFile("app", 1), gitOpsApply...)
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
	endpoint := l.jsonpath("-n", l.ns, "get", "cluster", "app", "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
	stop, api := make(chan struct{}), make(chan []silence, 1)
	go func() { api <- silencesOf(apiConnections(), "https://"+endpoint+":6443/readyz", stop) }()
	l.eventually("two nodes Ready", 25*time.Minute, func() string {
		out, _ := wl("", "get", "nodes", "--no-headers")
		if n := strings.Count(out, " Ready "); n < 2 {
			return fmt.Sprintf("%d nodes Ready", n)
		}
		return ""
	})
	close(stop)
	// The first silence lasts until the API answers at all. After that a small
	// node may be too busy to answer for some seconds, but the address stays:
	// it was away for over a minute while kube-vip was replaced (issue #274).
	young := (<-api)[1:]
	measured(t, "silent between the first answer and two Ready nodes: API %s", silences(young))
	for _, s := range young {
		if s.lasted() > 30*time.Second {
			t.Errorf("the API of the new cluster did not answer for %s", s.lasted().Round(time.Second))
		}
	}
	// Most replacements are too short for that limit, so look at the pod too:
	// kubeadm init makes cluster-info through kube-vip's address, so a kube-vip
	// that started later is not the one that served init, unless its container
	// was restarted in place.
	info, _ := wl("", "-n", "kube-public", "get", "configmap", "cluster-info", "-o", "jsonpath={.metadata.creationTimestamp}")
	vips, _ := wl("", "-n", "kube-system", "get", "pods", "-o",
		`jsonpath={range .items[*].status.containerStatuses[?(@.name=="kube-vip")]}{.restartCount} {.state.running.startedAt}{"\n"}{end}`)
	initAt, infoErr := time.Parse(time.RFC3339, info)
	restarts, startedAt, _ := strings.Cut(strings.TrimSpace(vips), " ")
	if controlPlanes(t) == 1 {
		vipAt, err := time.Parse(time.RFC3339, startedAt)
		switch {
		case infoErr != nil || err != nil:
			t.Errorf("cannot tell when kube-vip started: cluster-info %q, kube-vip %q", info, vips)
		case restarts == "0" && vipAt.After(initAt):
			t.Errorf("kube-vip was replaced after kubeadm init: it started at %s, init made cluster-info at %s", startedAt, info)
		}
	}

	l.gitOpsCheck(tenantFile, "tenant/"+l.tenant)
	l.gitOpsCheck(l.clusterFile("app", 1), "-n", l.ns, "cluster/app")

	want := map[string]string{"ubuntu": "Ubuntu ", "flatcar": "Flatcar "}[nodeOS()]
	// The API of a cluster this young can be away for a moment (issue #274).
	l.eventually("every node runs on "+nodeOS(), 2*time.Minute, func() string {
		images, err := wl("", "get", "nodes", "-o", "jsonpath={range .items[*]}{.status.nodeInfo.osImage}{\"\\n\"}{end}")
		if n := strings.Count(images, want); err != nil || want == "" || n < 2 || n != len(strings.Split(strings.TrimSpace(images), "\n")) {
			return fmt.Sprintf("nodes run %q, %v", images, err)
		}
		return ""
	})

	// 3a. What the tenant's owners see and may do, and quota at admission.
	l.ownerAndQuotaChecks("app")
	// 3b. With an identity provider: sign-in settings and the owners' binding.
	l.oidcChecks("app", wl)
	// 3c. The controls of N3 and N13: owners cannot pick another VMID range
	// or another tenant's credentials.
	l.credentialChecks("app")

	// 3d. Resource metrics from metrics-server (spec section 9) for every
	// node: metrics-server verifies each kubelet's serving certificate
	// against the cluster CA, so this also shows every kubelet got one
	// signed (approved CSRs are deleted after an hour, so they are not
	// counted instead).
	l.eventually("kubectl top nodes", 10*time.Minute, func() string {
		out, err := wl("", "top", "nodes", "--no-headers")
		measured := 0
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) >= 3 && strings.HasSuffix(f[2], "%") {
				measured++
			}
		}
		nodes, _ := wl("", "get", "nodes", "--no-headers", "-o", "custom-columns=N:.metadata.name")
		if err != nil || measured < 2 || measured != len(strings.Fields(nodes)) || strings.Contains(out, "<unknown>") {
			return fmt.Sprintf("%d nodes measured: %v %.200s", measured, err, out)
		}
		return ""
	})

	// 3d'. The CIS benchmark finds what docs/cis-benchmark.md says.
	l.cisChecks("app", "standard", wl)
	l.hardeningChecks("app", "standard", wl)

	// 3e. Add-ons let the cluster autoscaler empty their node: each budget
	// finds its pods, and those with a volume are marked as movable.
	l.eventually("the add-ons' disruption budgets find their pods", 5*time.Minute, func() string {
		out, _ := wl("", "-n", "kube-system", "get", "pdb", "-o",
			"jsonpath={range .items[*]}{.metadata.name}={.status.expectedPods}{\"\\n\"}{end}")
		for _, name := range []string{"coredns", "metrics-server", "kubelet-csr-approver", "cilium-operator"} {
			_, rest, ok := strings.Cut(out, "kurnik-"+name+"=")
			if !ok || rest == "" || rest[0] < '1' || rest[0] > '9' {
				return fmt.Sprintf("%s: %q", name, out)
			}
		}
		return ""
	})
	// A pod in two budgets cannot be evicted at all: no chart may bring its own.
	if out, err := wl("", "-n", "kube-system", "get", "pdb", "-o", "name"); err != nil || len(strings.Fields(out)) != 4 {
		t.Errorf("disruption budgets in kube-system: %v %q, want the add-on set's 4", err, out)
	}
	for _, args := range [][]string{{"kube-system", "app.kubernetes.io/name=metrics-server"},
		{"kurnik-monitoring", "app.kubernetes.io/name=kurnik-metrics"}} {
		out, err := wl("", "-n", args[0], "get", "pods", "-l", args[1], "-o",
			`jsonpath={.items[*].metadata.annotations.cluster-autoscaler\.kubernetes\.io/safe-to-evict}`)
		if err != nil || !strings.Contains(out, "true") {
			t.Errorf("pods %s in %s are not marked safe to evict: %v %q", args[1], args[0], err, out)
		}
	}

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
	l.volumeGuardCheck(wl)
	l.releasedVolumeCheck(wl)
	// 4'. An address outlives the node that announces it (issue #176).
	l.addressHandoverCheck("app", lb, wl)

	// 4a. Tenant isolation: every node holds its tenant's firewall rules,
	// the tenant reaches itself and not another tenant.
	l.isolationChecks(ctx, px, inst, status.Proxmox.Pool, lb, wl)
	// 4a'. A firewall the tenant's own token turned off is put back and
	// reported (decision 0030).
	l.firewallTamperCheck(ctx, px, status.Proxmox.Pool)
	// 4b. The CSI and cloud controller tokens see only the tenant's own tasks.
	l.taskLogCheck(ctx, px, installPrefix(status.Proxmox.Pool, l.tenant)+l.tenant)
	// 4c. Each tenant token is refused outside its scope (privileges
	// contract, section 4).
	l.privilegeChecks(ctx, px)
	// 4d. A grant the CAPMOX token makes on its own VM is taken back
	// (contract, section 7, point 10).
	l.foreignGrantCheck(ctx, px, status.Proxmox.Pool, paramTokens, csiToken)
	if status.Proxmox.User == "" {
		// A component user's token has its user's rights: a grant to the
		// CSI user is the one that matters.
		csiUser, _, _ := strings.Cut(csiToken, "!")
		l.foreignGrantCheck(ctx, px, status.Proxmox.Pool, paramUsers, csiUser)
	}
	// 4d'. A pool from zero to its maximum and back (spec section 5).
	l.autoscalerCheck("app", wl)
	// 4e. The metrics collector writes to managed monitoring, a change of
	// its class variables reaches it (contract monitoring.md, section 5),
	// and the operator's figures reach the tenant's metrics (section 7a).
	l.monitoringChecks("app", wl)

	// 4e'. Its etcd is backed up (decision 0039), before a restore of the
	// management cluster empties the bundled store.
	l.backupCheck("app")
	// 4e''. The cluster's API is lost and brought back from such a backup.
	l.etcdRestoreCheck("app", wl)
	// 4f. The management cluster is destroyed and restored from a backup;
	// steps 5 and 6 then run against the restored one (decision 0034).
	l.restoreCheck("app", lb, wl)
	l.consoleSignIn()

	// 5. Deleting the cluster leaves nothing in the tenant's pool or on the storage.
	vmid := l.jsonpath("-n", l.ns, "get", "cluster", "app",
		"-o", `jsonpath={.metadata.annotations.kurnik\.run/controller-vmid}`)
	// The cluster's placeholder VM owns its volumes, in the pool no tenant
	// token has a grant on (decision 0030, point 2).
	prefix := installPrefix(status.Proxmox.Pool, l.tenant)
	placeholder := func() *proxmox.VMResource {
		res, err := px.Resources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range res.VMs {
			if strconv.Itoa(res.VMs[i].VMID) == vmid {
				return &res.VMs[i]
			}
		}
		return nil
	}
	if ph := placeholder(); ph == nil || ph.Pool != proxmox.VolumeOwnerPool(prefix) ||
		!proxmox.IsPlaceholder(*ph, strings.TrimSuffix(prefix, "-")) {
		t.Errorf("placeholder VM on controller VMID %s: %+v", vmid, ph)
	}
	kept := l.retainedVolumeCheck("app", wl)
	l.must("", "-n", l.ns, "delete", "cluster", "app", "--wait=true", "--timeout=15m")
	l.policiesWereRead("app")
	if ph := placeholder(); ph == nil {
		t.Errorf("no placeholder VM %s owns the volume that stays", vmid)
	}
	if out := l.must("", "-n", l.ns, "get", "retainedvolumes", "-o", "jsonpath={.items[*].metadata.name}"); out != diskName(kept) {
		t.Errorf("retained volumes %q, want only %s", out, diskName(kept))
	}
	l.forgottenVolumeCheck(kept)
	l.deleteRetained(kept)
	if ph := placeholder(); ph != nil {
		t.Errorf("placeholder VM %s is left after the cluster: %+v", vmid, ph)
	}
	if left, err := poolMembers(ctx, px, status.Proxmox.Pool); err != nil || len(left) > 0 {
		t.Errorf("pool %s after the cluster is gone: %+v %v", status.Proxmox.Pool, left, err)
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
	monitoringDataGone := l.monitoringData()
	l.must("", "delete", "tenant", l.tenant, "--wait=true", "--timeout=10m")
	tenantDeleted = true
	monitoringDataGone()
	if _, err := poolMembers(ctx, px, status.Proxmox.Pool); !proxmox.IsNotFound(err) {
		t.Errorf("pool %s is still on Proxmox after the tenant was deleted (%v)", status.Proxmox.Pool, err)
	}
	ipset := proxmox.TenantPlan{Prefix: prefix, Tenant: l.tenant}.IPSet()
	gone := []string{}
	for _, u := range tenantUsers {
		gone = append(gone, "/access/users/"+u)
	}
	if proxmox.IsSharedBootstrap(prefix, status.Proxmox.BootstrapStorage) {
		// The installation's bootstrap storage stays, emptied, for the next
		// tenant (decision 0030, point 7).
		l.emptyStorageCheck(ctx, px, status.Proxmox.BootstrapStorage)
	} else {
		gone = append(gone, "/storage/"+status.Proxmox.BootstrapStorage)
	}
	for _, p := range append(gone, "/cluster/sdn/vnets/"+status.Proxmox.Vnet,
		"/cluster/firewall/ipset/"+ipset) {
		if err := px.Get(ctx, p, nil, nil); !proxmox.IsNotFound(err) {
			t.Errorf("%s is still on Proxmox after the tenant was deleted (%v)", p, err)
		}
	}
	var shared []struct{ CIDR, Comment string }
	all := proxmox.TenantsIPSet(prefix)
	if err := px.Get(ctx, "/cluster/firewall/ipset/"+all, nil, &shared); err != nil && !proxmox.IsNotFound(err) {
		t.Errorf("reading ipset %s: %v", all, err)
	}
	for _, e := range shared {
		if e.Comment == "tenant "+l.tenant {
			t.Errorf("ipset %s still holds %s of the deleted tenant", all, e.CIDR)
		}
	}
}

// isolationChecks checks the firewall of every VM in the tenant's pool, and
// probes from a pod: the tenant's own load balancer answers, and the
// address KURNIK_LAB_FOREIGN_ADDRESS, a service in another tenant that
// answers HTTP, does not.
func (l *lab) isolationChecks(ctx context.Context, px *proxmox.Client, prefix, pool, ownLB string,
	wl func(string, ...string) (string, error)) {
	members, err := poolMembers(ctx, px, pool)
	if err != nil || len(members) == 0 {
		l.t.Fatalf("pool %s: %v, %d members", pool, err, len(members))
	}
	for _, m := range members {
		vm := fmt.Sprintf("/nodes/%s/qemu/%d", m.Node, m.VMID)
		var opts struct {
			Enable   int    `json:"enable"`
			PolicyIn string `json:"policy_in"`
			IPFilter int    `json:"ipfilter"`
		}
		var rules []struct{ Type, Action, Source, Dest string }
		var cfg struct{ Net0 string }
		var filter, own []struct{ CIDR string }
		_ = px.Get(ctx, vm+"/firewall/options", nil, &opts)
		_ = px.Get(ctx, vm+"/firewall/rules", nil, &rules)
		_ = px.Get(ctx, vm+"/config", nil, &cfg)
		_ = px.Get(ctx, vm+"/firewall/ipset/ipfilter-net0", nil, &filter)
		// The VM holds its tenant's rules and ipsets itself (decision 0030,
		// point 4): accept the own subnet, drop the other tenants'.
		_ = px.Get(ctx, vm+"/firewall/ipset/"+prefix+proxmox.VMIPSetOwn, nil, &own)
		if opts.Enable != 1 || opts.PolicyIn != "ACCEPT" || len(rules) < 3 ||
			rules[0].Action != "ACCEPT" || rules[0].Source != "+guest/"+prefix+proxmox.VMIPSetOwn ||
			rules[1].Action != "DROP" || rules[1].Source != "+guest/"+prefix+proxmox.VMIPSetTenants ||
			rules[len(rules)-1].Type != "out" || rules[len(rules)-1].Action != "DROP" ||
			rules[len(rules)-1].Dest != "+guest/"+prefix+proxmox.VMIPSetHosts ||
			len(own) != 1 || own[0].CIDR != os.Getenv("KURNIK_LAB_SUBNET") || !strings.Contains(cfg.Net0, "firewall=1") {
			l.t.Errorf("VM %d does not hold its tenant's firewall: options %+v, rules %+v, own %+v, net0 %s",
				m.VMID, opts, rules, own, cfg.Net0)
		}
		// The cluster tunnels (the default), so the VM may send from its
		// tenant's subnet only.
		if opts.IPFilter != 1 || len(filter) != 1 || filter[0].CIDR != os.Getenv("KURNIK_LAB_SUBNET") {
			l.t.Errorf("VM %d may send from other addresses than %s: ipfilter %d, ipfilter-net0 %+v",
				m.VMID, os.Getenv("KURNIK_LAB_SUBNET"), opts.IPFilter, filter)
		}
	}
	// probe returns curl's HTTP code from a pod, on node when it is set: 000 when nothing answered
	// within 5 s. Anything else that fails (no pod, no image) is fatal: it
	// would prove nothing.
	probeOn := func(name, node, url string) string {
		// The first pull of the image on a node can take minutes on a slow
		// (nested) Proxmox.
		args := []string{"run", name, "--image=nginx:1.29", "--restart=Never", "--rm", "-i", "--quiet",
			"--pod-running-timeout=5m"}
		if node != "" {
			args = append(args, `--overrides={"spec":{"nodeName":"`+node+`","tolerations":[{"operator":"Exists"}]}}`)
		}
		// The pause first: kubectl run -i can miss what the pod prints
		// before it attaches.
		args = append(args, "--command", "--", "sh", "-c",
			`sleep 2; curl -k -s -m 5 -o /dev/null -w "code=%{http_code}\n" "$0"; true`, url)
		out, err := wl("", args...)
		code := ""
		if _, after, ok := strings.Cut(out, "code="); ok && len(after) >= 3 {
			code = after[:3]
		}
		if len(code) != 3 {
			l.t.Fatalf("probe of %s from a pod gave no HTTP code: %v %q", url, err, out)
		}
		return code
	}
	probe := func(name, url string) string { return probeOn(name, "", url) }
	// Pod to pod across nodes: the firewall must not cut a cluster's own
	// pod network.
	podIP, _ := wl("", "get", "pod", "-l", "app=smoke", "-o", "jsonpath={.items[0].status.podIP}")
	podNode, _ := wl("", "get", "pod", "-l", "app=smoke", "-o", "jsonpath={.items[0].spec.nodeName}")
	nodes, _ := wl("", "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	other := ""
	for n := range strings.FieldsSeq(nodes) {
		if n != podNode {
			other = n
		}
	}
	if podIP == "" || other == "" {
		l.t.Fatalf("no smoke pod address (%q) or no second node (%q)", podIP, nodes)
	}
	l.eventually("pod on another node from a pod", 2*time.Minute, func() string {
		if code := probeOn("probe-pod", other, "http://"+podIP); code != "200" {
			return fmt.Sprintf("from node %s to pod %s on %s: HTTP %s", other, podIP, podNode, code)
		}
		return ""
	})
	l.eventually("own load balancer from a pod", 3*time.Minute, func() string {
		if code := probe("probe-own", "http://"+ownLB); code != "200" {
			return "HTTP " + code
		}
		return ""
	})
	foreign := os.Getenv("KURNIK_LAB_FOREIGN_ADDRESS")
	if foreign == "" {
		l.t.Fatal("KURNIK_LAB_FOREIGN_ADDRESS is not set: name a service in another tenant that answers HTTP " +
			"(decision 0023: the suite fails when tenant isolation is not proven)")
	}
	if body, err := httpGet("http://" + foreign); err != nil {
		l.t.Fatalf("KURNIK_LAB_FOREIGN_ADDRESS %s does not answer from here (%v %q); the probe would prove nothing",
			foreign, err, body)
	}
	switch code := probe("probe-foreign", "http://"+foreign); code {
	case "000":
		l.t.Logf("a pod of tenant %s does not reach %s in another tenant", l.tenant, foreign)
	default:
		l.t.Errorf("a pod of tenant %s reaches %s in another tenant: HTTP %s", l.tenant, foreign, code)
	}
	// The Proxmox API, on the endpoint and on the tenant's gateway, which a
	// Proxmox host holds (decision 0029).
	endpoint := l.jsonpath("get", "proxmoxenvironment", l.environment, "-o", "jsonpath={.spec.endpoint.urls[0]}")
	gateway := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.spec.network.subnets[0].gateway}")
	api := []string{strings.TrimSuffix(strings.TrimSuffix(endpoint, "/"), "/api2/json") + "/api2/json/version"}
	if gateway != "" {
		api = append(api, "https://"+gateway+":8006/api2/json/version")
	}
	// The endpoint must answer from here, or a 000 from the pod proves
	// nothing; the operator reaches it the same way.
	if err := httpsAnswers(api[0]); err != nil {
		l.t.Fatalf("the Proxmox API at %s does not answer from here (%v); the probe would prove nothing", api[0], err)
	}
	for i, u := range api {
		switch code := probe(fmt.Sprintf("probe-api-%d", i), u); code {
		case "000":
			l.t.Logf("a pod of tenant %s does not reach the Proxmox API at %s", l.tenant, u)
		default:
			l.t.Errorf("a pod of tenant %s reaches the Proxmox API at %s: HTTP %s", l.tenant, u, code)
		}
	}
	if gateway != "" {
		l.hostAccessCheck(wl, gateway)
	}
}

// hostAccessCheck proves that every protocol to the Proxmox hosts is
// closed, not only the management ports, and that the environment's
// hostAccess opens and closes it again (decision 0029). Ping to the
// gateway, which a Proxmox host holds: closed, opened by an icmp entry,
// closed again when the entry goes.
func (l *lab) hostAccessCheck(wl func(string, ...string) (string, error), gateway string) {
	ping := func() string {
		_, _ = wl("", "delete", "pod", "probe-ping", "--ignore-not-found", "--wait=true")
		out, err := wl("", "run", "probe-ping", "--image=busybox:1.36", "--restart=Never", "--rm", "-i", "--quiet",
			"--command", "--", "sh", "-c", `sleep 2; if ping -c 2 -W 2 "$0" >/dev/null 2>&1; then echo ping=yes; else echo ping=no; fi`, gateway)
		switch {
		case strings.Contains(out, "ping=yes"):
			return "yes"
		case strings.Contains(out, "ping=no"):
			return "no"
		}
		l.t.Fatalf("ping of %s from a pod gave no answer: %v %q", gateway, err, out)
		return ""
	}
	if got := ping(); got != "no" {
		l.t.Errorf("a pod of tenant %s pings the gateway %s, which a Proxmox host holds", l.tenant, gateway)
	}
	old := l.jsonpath("get", "proxmoxenvironment", l.environment, "-o", "jsonpath={.spec.hostAccess}")
	if old != "" {
		l.t.Fatalf("environment %s already has hostAccess %s; the check needs it empty", l.environment, old)
	}
	patch := func(v string) {
		l.must("", "patch", "proxmoxenvironment", l.environment, "--type", "merge", "-p", `{"spec":{"hostAccess":`+v+`}}`)
	}
	patch(`[{"protocol":"icmp"}]`)
	l.t.Cleanup(func() {
		_, _ = l.kubectl("", "patch", "proxmoxenvironment", l.environment, "--type", "merge", "-p", `{"spec":{"hostAccess":null}}`)
	})
	l.eventually("ping to the gateway opened by hostAccess", 2*time.Minute, func() string {
		if ping() != "yes" {
			return "no answer"
		}
		return ""
	})
	patch("null")
	l.eventually("ping to the gateway closed again", 2*time.Minute, func() string {
		if ping() != "no" {
			return "still answers"
		}
		return ""
	})
	l.t.Logf("ping to the gateway %s: closed, opened by hostAccess, closed again", gateway)
}

// ownerAndQuotaChecks runs against a running cluster that fills the
// tenant's quota (1 control plane, 1 worker of 4 vCPUs: 12 of 12 vCPUs).
// Owners act through impersonation; nothing here changes the cluster.
func (l *lab) ownerAndQuotaChecks(cluster string) {
	t := l.t
	t.Helper()
	owner := []string{"--as", "e2e-owner", "--as-group", l.owners}
	can := func(want string, args ...string) {
		t.Helper()
		out := l.jsonpath(append(append([]string{"auth", "can-i"}, args...), owner...)...)
		// The answer is the last line; kubectl may warn above it.
		got := out[strings.LastIndex(out, "\n")+1:]
		if got != want {
			t.Errorf("owner can-i %s: %s, want %s", strings.Join(args, " "), got, want)
		}
	}
	// Console contract C4, C5, C7: their own Tenant, the classes, the
	// access ConfigMap; not Secrets, other tenants or the environment.
	can("yes", "get", "tenant/"+l.tenant)
	can("no", "list", "tenants")
	can("yes", "list", "clusterclasses", "-n", "kurnik-system")
	can("yes", "get", "configmap/"+cluster+"-access", "-n", l.ns)
	can("no", "get", "secrets", "-n", l.ns)
	can("no", "get", "proxmoxenvironments")
	can("no", "patch", "machinedeployments", "-n", l.ns)

	l.eventually("access ConfigMap", 5*time.Minute, func() string {
		server := l.jsonpath("-n", l.ns, "get", "configmap", cluster+"-access", "-o", "jsonpath={.data.server}")
		ca := l.jsonpath("-n", l.ns, "get", "configmap", cluster+"-access", "-o", `jsonpath={.data.ca\.crt}`)
		if !strings.HasPrefix(server, "https://"+l.subnet+".") || !strings.Contains(ca, "BEGIN CERTIFICATE") {
			return fmt.Sprintf("server %q, CA %d bytes", server, len(ca))
		}
		return ""
	})

	// Console contract C1, C6: the reservation and the measured usage.
	if r := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.usage.reserved.vcpus}"); r != "12" {
		t.Errorf("reserved vCPUs = %q, want 12", r)
	}
	l.eventually("measured usage", 15*time.Minute, func() string {
		if v := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.usage.measured.vcpus}"); v == "" || v == "0" {
			return "measured vCPUs " + v
		}
		return ""
	})

	refused := func(what, reason string, args ...string) {
		t.Helper()
		out, err := l.kubectl("", append(args, "--dry-run=server")...)
		if err == nil || !strings.Contains(out, reason) {
			t.Errorf("%s: want %s, got %v\n%s", what, reason, err, out)
		}
	}
	growth := `[{"op":"replace","path":"/spec/topology/workers/machineDeployments/0/replicas","value":2}]`
	refused("growth past the quota", "[OverQuota]",
		append([]string{"-n", l.ns, "patch", "cluster", cluster, "--type", "json", "-p", growth}, owner...)...)
	refused("a version the class does not offer", "[UnsupportedVersion]",
		append([]string{"-n", l.ns, "patch", "cluster", cluster, "--type", "merge",
			"-p", `{"spec":{"topology":{"version":"v1.0.0"}}}`}, owner...)...)
	md := l.jsonpath("-n", l.ns, "get", "machinedeployments", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
		"-o", "jsonpath={.items[0].metadata.name}")
	refused("a MachineDeployment scaled past its pool", "[OverPoolMaximum]",
		"-n", l.ns, "scale", "machinedeployment", md, "--replicas=3")
	if out, err := l.kubectl("", "-n", l.ns, "scale", "machinedeployment", md, "--replicas=1", "--dry-run=server"); err != nil {
		t.Errorf("scaling within the pool was refused: %v\n%s", err, out)
	}
}

// oidcChecks runs when the installation has an identity provider (decision
// 0025): the cluster's API server trusts it with the oidc: prefixes, the
// access ConfigMap names it, and the owners are cluster-admin in the
// cluster. The issuer need not answer for these checks, only for the sign-in.
func (l *lab) oidcChecks(cluster string, wl func(string, ...string) (string, error)) {
	t := l.t
	t.Helper()
	issuer := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation",
		"-o", "jsonpath={.data.oidcIssuerURL}")
	if issuer == "" {
		t.Log("the installation has no identity provider: OIDC not checked")
		return
	}
	args := l.jsonpath("-n", l.ns, "get", "kubeadmcontrolplane", "-l", "cluster.x-k8s.io/cluster-name="+cluster,
		"-o", "jsonpath={.items[0].spec.kubeadmConfigSpec.clusterConfiguration.apiServer.extraArgs}")
	if want := `"authentication-config","value":"/etc/kubernetes/kurnik/authentication.yaml"`; !strings.Contains(args, want) {
		t.Errorf("API server arguments lack %s: %s", want, args)
	}
	if got := l.oidcVariable(cluster); !strings.Contains(got, `"maxTokenLifetimeMinutes":1440`) {
		t.Errorf("the cluster has no limit on a token's life: %s", got)
	}
	// What the platform decided at its provider is not the owner's to change.
	for field, value := range map[string]string{"clientID": `"another"`, "maxTokenLifetimeMinutes": "1000"} {
		out, err := l.kubectl("", "-n", l.ns, "patch", "cluster", cluster, "--dry-run=server", "--type=json", "-p",
			l.oidcPatch(cluster, field, value), "--as", "e2e-owner", "--as-group", l.owners)
		if err == nil || !strings.Contains(out, "[IdentityProvider]") {
			t.Errorf("an owner may change oidc.%s: %v %s", field, err, out)
		}
	}
	if got := l.jsonpath("-n", l.ns, "get", "configmap", cluster+"-access",
		"-o", "jsonpath={.data.oidcIssuerURL}"); got != issuer {
		t.Errorf("access ConfigMap names issuer %q, want %q", got, issuer)
	}
	// Applying the owner's file again, which has no oidc, keeps the platform's.
	out, err := l.kubectl(l.clusterFile(cluster, 1), "apply", "--dry-run=server", "-f", "-",
		"-o", "jsonpath={.spec.topology.variables[*].name}")
	if err != nil || !strings.Contains(out, "oidc") {
		t.Errorf("re-applying the cluster's file drops oidc: %v %s", err, out)
	}
	l.eventually("owners are cluster-admin in the cluster", 5*time.Minute, func() string {
		out, _ := wl("", "get", "clusterrolebinding", "kurnik:tenant-owners",
			"-o", "jsonpath={.roleRef.name} {.subjects[*].name}")
		if out != "cluster-admin oidc:"+l.owners {
			return "binding: " + out
		}
		return ""
	})
	l.signInChecks(cluster, issuer, wl)
}

// oidcVariable is the Cluster's variable oidc as JSON.
func (l *lab) oidcVariable(cluster string) string {
	return l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", `jsonpath={.spec.topology.variables[?(@.name=="oidc")].value}`)
}

// oidcPatch is a JSON patch that sets a field of the variable oidc.
func (l *lab) oidcPatch(cluster, field, value string) string {
	names := strings.Fields(l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.topology.variables[*].name}"))
	i := slices.Index(names, "oidc")
	return fmt.Sprintf(`[{"op":"test","path":"/spec/topology/variables/%[1]d/name","value":"oidc"},`+
		`{"op":"add","path":"/spec/topology/variables/%[1]d/value/%[2]s","value":%[3]s}]`, i, field, value)
}

const clusterYAML = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: {name: %s, namespace: %s}
spec:
  topology:
    classRef: {name: standard-v0.9.0, namespace: kurnik-system}
    version: v1.36.7
    controlPlane: {replicas: %d}
    workers:
      machineDeployments:
      - {class: worker, name: pool-1, replicas: %d}
`

// nodeOS is the operating system of the test's nodes, KURNIK_LAB_NODE_OS.
func nodeOS() string {
	if v := os.Getenv("KURNIK_LAB_NODE_OS"); v != "" {
		return v
	}
	return "ubuntu"
}

// controlPlanes is how many control-plane nodes the clusters of TestClassMove
// and TestEtcdRestore have, KURNIK_LAB_CONTROL_PLANES: 1, or 3. The other
// tests count on 1.
func controlPlanes(t *testing.T) int {
	switch v := os.Getenv("KURNIK_LAB_CONTROL_PLANES"); v {
	case "", "1":
		return 1
	case "3":
		return 3
	default:
		t.Fatalf("KURNIK_LAB_CONTROL_PLANES %q: want 1 or 3", v)
		return 0
	}
}

// clusterFile is the test's cluster with the given workers, with
// KURNIK_LAB_KUBERNETES_VERSION (default v1.36.7), KURNIK_LAB_NODE_OS and
// KURNIK_LAB_NODE_MEMORY_GIB applied. The override repeats the class's
// default vCPUs and disks, which the quota checks count on: keep them equal
// to the class's defaults.
func (l *lab) clusterFile(name string, workers int) string {
	f := fmt.Sprintf(clusterYAML, name, l.ns, controlPlanes(l.t), workers) + fmt.Sprintf(`    variables:
    - {name: nodeOS, value: %s}
`, nodeOS())
	if m := os.Getenv("KURNIK_LAB_NODE_MEMORY_GIB"); m != "" {
		// The class's minimum is 2 GiB.
		if n, err := strconv.Atoi(m); err != nil || n < 2 {
			l.t.Fatalf("KURNIK_LAB_NODE_MEMORY_GIB %q: want a whole number of GiB, at least 2", m)
		}
		f += fmt.Sprintf(`    - {name: controlPlaneSize, value: {vcpus: 2, memoryGiB: %[1]s, diskGiB: 40}}
    - {name: workerSize, value: {vcpus: 4, memoryGiB: %[1]s, diskGiB: 60}}
`, m)
	}
	return atVersion(f)
}

// atVersion sets KURNIK_LAB_KUBERNETES_VERSION, if given, in a cluster's file.
func atVersion(f string) string {
	if v := os.Getenv("KURNIK_LAB_KUBERNETES_VERSION"); v != "" {
		return strings.Replace(f, "version: v1.36.7", "version: "+v, 1)
	}
	return f
}

// gitOpsApply applies a file as a GitOps tool does (docs/gitops.md).
var gitOpsApply = []string{"apply", "--server-side", "--force-conflicts", "--field-manager=gitops", "-f", "-"}

var changedMeanwhile = regexp.MustCompile(`(?m)^\+  resourceVersion: `)

// gitOpsCheck applies an object's file again: it must see no difference and change nothing, whatever
// kurnik and Cluster API have written into the object since.
func (l *lab) gitOpsCheck(file string, object ...string) {
	l.t.Helper()
	generation := func() string {
		return l.jsonpath(append([]string{"get", "-o", "jsonpath={.metadata.generation}"}, object...)...)
	}
	before := generation()
	for range 2 {
		diff := func() (string, error) {
			return l.kubectl(file, "diff", "--server-side", "--force-conflicts", "--field-manager=gitops", "-f", "-")
		}
		out, err := diff()
		// kubectl reads the object, then asks for a dry run. That leaves the resourceVersion as it is, so
		// another one means that a controller wrote in between, and says nothing about the file.
		for i := 0; i < 5 && err != nil && changedMeanwhile.MatchString(out); i++ {
			out, err = diff()
		}
		if err != nil {
			l.t.Errorf("a GitOps tool would change %v: %v\n%s", object, err, out)
		}
		l.must(file, gitOpsApply...)
	}
	if after := generation(); before == "" || after != before {
		l.t.Errorf("applying the file of %v again made generation %s of %s", object, after, before)
	}
}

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

// httpsAnswers reports whether a server answers at url, with any status,
// without checking its certificate.
func httpsAnswers(url string) error {
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // reachability only
	}}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func writeFile(path, content string) string {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err.Error()
	}
	return ""
}

// volumeGuardCheck names, in a hand-written PersistentVolume, a volume the
// cluster did not create. The volume guard must refuse to attach it, with its
// own message, so the CSI plugin never sees the call.
func (l *lab) volumeGuardCheck(wl func(string, ...string) (string, error)) {
	manifest := fmt.Sprintf(`apiVersion: v1
kind: PersistentVolume
metadata: {name: e2e-foreign}
spec:
  capacity: {storage: 1Gi}
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: ""
  claimRef: {namespace: default, name: e2e-foreign}
  csi: {driver: csi.proxmox.sinextra.dev, volumeHandle: "e2e//%s/vm-99999-pvc-kurnik-e2e", fsType: ext4}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: e2e-foreign}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}, storageClassName: "", volumeName: e2e-foreign}
---
apiVersion: v1
kind: Pod
metadata: {name: e2e-foreign}
spec:
  containers: [{name: c, image: nginx:1.29, volumeMounts: [{name: v, mountPath: /data}]}]
  volumes: [{name: v, persistentVolumeClaim: {claimName: e2e-foreign}}]
`, l.storage)
	if out, err := wl(manifest, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("foreign volume: %v\n%s", err, out)
	}
	l.eventually("the volume guard refuses another cluster's volume", 3*time.Minute, func() string {
		out, _ := wl("", "get", "volumeattachment", "-o",
			`jsonpath={range .items[?(@.spec.source.persistentVolumeName=="e2e-foreign")]}{.status.attachError.message}{end}`)
		if !strings.Contains(out, "PermissionDenied") || !strings.Contains(out, "does not belong to this cluster") {
			return fmt.Sprintf("attach error %q", out)
		}
		return ""
	})
	// A StorageClass that names a storage outside the tenant's provisions
	// nothing.
	sc := `apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: e2e-foreign-storage}
provisioner: csi.proxmox.sinextra.dev
parameters: {storage: kurnik-e2e-not-the-tenants}
volumeBindingMode: Immediate
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: e2e-foreign-storage}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}, storageClassName: e2e-foreign-storage}
`
	if out, err := wl(sc, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("foreign storage class: %v\n%s", err, out)
	}
	l.eventually("the volume guard refuses another storage", 3*time.Minute, func() string {
		out, _ := wl("", "get", "events", "--field-selector", "involvedObject.name=e2e-foreign-storage",
			"-o", "jsonpath={.items[*].message}")
		if !strings.Contains(out, "is not one of this tenant's storages") {
			return fmt.Sprintf("events %q", out)
		}
		return ""
	})
	if out, err := wl("", "delete", "pvc,sc", "e2e-foreign-storage", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Errorf("deleting the foreign storage class: %v\n%s", err, out)
	}

	// A claim of all the disk the clusters do not reserve: it would fit if
	// the smoke workload's volume were not counted, so its refusal shows the
	// guard counts the volumes that exist.
	quota, _ := strconv.Atoi(l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.spec.quota.diskGiB}"))
	reserved, _ := strconv.Atoi(l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.status.usage.reserved.diskGiB}"))
	if quota-reserved < 1 {
		l.t.Fatalf("tenant %s has no disk left for volumes: quota %d GiB, reserved %d GiB", l.tenant, quota, reserved)
	}
	big := fmt.Sprintf(`apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: e2e-over-quota}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: %dGi}}, storageClassName: kurnik-default}
---
apiVersion: v1
kind: Pod
metadata: {name: e2e-over-quota}
spec:
  containers: [{name: c, image: nginx:1.29, volumeMounts: [{name: v, mountPath: /data}]}]
  volumes: [{name: v, persistentVolumeClaim: {claimName: e2e-over-quota}}]
`, quota-reserved)
	if out, err := wl(big, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("claim over the quota: %v\n%s", err, out)
	}
	l.eventually("the volume guard refuses a claim over the quota", 3*time.Minute, func() string {
		out, _ := wl("", "get", "events", "--field-selector", "involvedObject.name=e2e-over-quota",
			"-o", "jsonpath={.items[*].message}")
		if !strings.Contains(out, "ResourceExhausted") || !strings.Contains(out, "diskGiB") ||
			strings.Contains(out, "its volumes take 0.0 GiB") {
			return fmt.Sprintf("events %q", out)
		}
		return ""
	})
	if out, err := wl("", "delete", "pod,pvc", "e2e-over-quota", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Errorf("deleting the claim over the quota: %v\n%s", err, out)
	}
	if out, err := wl("", "delete", "pod,pvc", "e2e-foreign", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Errorf("deleting the foreign volume's pod and claim: %v\n%s", err, out)
	}
	// The guard answers the detach of a volume it refused, so the attachment goes.
	l.eventually("the refused attachment is gone", 10*time.Minute, func() string {
		out, _ := wl("", "get", "volumeattachment", "-o",
			`jsonpath={range .items[?(@.spec.source.persistentVolumeName=="e2e-foreign")]}{.metadata.name}{end}`)
		if out != "" {
			return "VolumeAttachment " + out
		}
		return ""
	})
	if out, err := wl("", "delete", "pv", "e2e-foreign", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Errorf("deleting the foreign PersistentVolume: %v\n%s", err, out)
	}
}

// policiesWereRead expects that a deleted cluster still told kurnik the
// reclaim policies of its volumes while its machines went away (decision
// 0045): without an answer kurnik cannot tell which volumes to delete.
func (l *lab) policiesWereRead(cluster string) {
	l.t.Helper()
	out := l.must("", "-n", l.ns, "get", "events", "--field-selector", "involvedObject.kind=Cluster,involvedObject.name="+cluster,
		"-o", `jsonpath={range .items[*]}{.reason}: {.message}{"\n"}{end}`)
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "VolumePolicies") {
			l.t.Log(strings.TrimSpace(line))
		}
	}
	if !strings.Contains(out, "VolumePoliciesRead: ") || strings.Contains(out, "VolumePoliciesUnknown: ") {
		l.t.Errorf("cluster %s was not asked for the policies of its volumes in time:\n%s", cluster, out)
	}
}

// releasedVolumeCheck deletes a claim and expects its volume gone from the
// cluster and from Proxmox: the operator deletes it for the volume guard
// (decision 0027).
func (l *lab) releasedVolumeCheck(wl func(string, ...string) (string, error)) {
	const claim = `apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: e2e-released}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}, storageClassName: kurnik-default}
---
apiVersion: v1
kind: Pod
metadata: {name: e2e-released}
spec:
  containers: [{name: c, image: nginx:1.29, volumeMounts: [{name: v, mountPath: /data}]}]
  volumes: [{name: v, persistentVolumeClaim: {claimName: e2e-released}}]
`
	if out, err := wl(claim, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("claim to release: %v\n%s", err, out)
	}
	var pv, handle string
	l.eventually("the claim to release is bound", 5*time.Minute, func() string {
		pv, _ = wl("", "get", "pvc", "e2e-released", "-o", "jsonpath={.spec.volumeName}")
		if pv == "" {
			return "not bound"
		}
		handle, _ = wl("", "get", "pv", pv, "-o", "jsonpath={.spec.csi.volumeHandle}")
		return ""
	})
	parts := strings.SplitN(handle, "/", 4)
	if len(parts) != 4 {
		l.t.Fatalf("volume handle %q is not region/zone/storage/disk", handle)
	}
	if out, err := wl("", "delete", "pod,pvc", "e2e-released", "--wait=true", "--timeout=3m"); err != nil {
		l.t.Fatalf("deleting the claim: %v\n%s", err, out)
	}
	l.eventually("the released PersistentVolume is gone", 5*time.Minute, func() string {
		if out, err := wl("", "get", "pv", pv, "--ignore-not-found", "-o", "name"); err != nil || out != "" {
			return fmt.Sprintf("%q %v", out, err)
		}
		return ""
	})
	if out := l.jsonpath("-n", l.ns, "get", "configmap", "-l", "kurnik.run/volume-delete", "-o", "name"); out != "" {
		l.t.Errorf("requests to delete volumes are left: %s", out)
	}
	px := l.proxmoxReader()
	var nodes []struct{ Node string }
	if err := px.Get(context.Background(), "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		l.t.Fatalf("listing Proxmox nodes: %v", err)
	}
	node := parts[1] // the node of a node-local storage, empty for a shared one
	if node == "" {
		node = nodes[0].Node
	}
	volid := parts[2] + ":" + parts[3]
	var vols []struct{ VolID string }
	if err := px.Get(context.Background(), "/nodes/"+node+"/storage/"+parts[2]+"/content", nil, &vols); err != nil {
		l.t.Fatalf("listing %s: %v", parts[2], err)
	}
	for _, v := range vols {
		if v.VolID == volid {
			l.t.Errorf("volume %s is still on Proxmox after its PersistentVolume is gone", volid)
		}
	}
}

// deleteAllClusters cleans up, whatever state the test left the clusters in.
func (l *lab) deleteAllClusters() {
	_, _ = l.kubectl("", "annotate", "cluster", "--all", "-n", l.ns, "--overwrite", controller.AnnotationDeleteRetained+"=true")
	_, _ = l.kubectl("", "delete", "cluster", "--all", "-n", l.ns, "--wait=true", "--timeout=15m")
	_, _ = l.kubectl("", "delete", "retainedvolumes", "--all", "-n", l.ns, "--wait=true", "--timeout=5m")
}

// diskName is a disk's name without its extension, which names its
// RetainedVolume.
func diskName(disk string) string { return strings.TrimSuffix(disk, ".raw") }

// deleteRetained expects the disk to have outlived its cluster, and deletes it
// as the tenant's owner does.
func (l *lab) deleteRetained(disk string) {
	l.t.Helper()
	owner := []string{"--as=e2e-owner", "--as-group=" + l.owners, "-n", l.ns}
	// Ready means that the operator found the disk on Proxmox; from the start
	// the condition says so because the cleanup had just listed it.
	l.must("", append(owner, "wait", "retainedvolume", diskName(disk), "--for=condition=Ready", "--timeout=2m")...)
	if !l.onProxmox(disk) {
		l.t.Fatalf("volume %s is not on Proxmox although it was to stay", disk)
	}
	l.must("", append(owner, "delete", "retainedvolume", diskName(disk), "--wait=true", "--timeout=5m")...)
	if l.onProxmox(disk) {
		l.t.Errorf("volume %s is still on Proxmox after its RetainedVolume was deleted", disk)
	}
}

// forgottenVolumeCheck takes the RetainedVolume away and expects a new one, as
// after a restore of the management cluster from an older backup: the
// placeholder VM says whose the disk is.
func (l *lab) forgottenVolumeCheck(disk string) {
	l.t.Helper()
	const operator = "deploy/kurnik-controller-manager"
	// A running operator gives the object its finalizer back, and then its
	// deletion deletes the disk.
	l.must("", "-n", "kurnik-system", "scale", operator, "--replicas=0")
	l.must("", "-n", "kurnik-system", "wait", "--for=delete", "pod", "-l", "control-plane=controller-manager", "--timeout=2m")
	l.must("", "-n", l.ns, "patch", "retainedvolume", diskName(disk), "--type=merge", "-p", `{"metadata":{"finalizers":null}}`)
	l.must("", "-n", l.ns, "delete", "retainedvolume", diskName(disk), "--wait=true", "--timeout=1m")
	l.must("", "-n", "kurnik-system", "scale", operator, "--replicas=1")
	l.must("", "-n", "kurnik-system", "rollout", "status", operator, "--timeout=5m")
	l.eventually("the forgotten volume has a RetainedVolume again", 5*time.Minute, func() string {
		out, err := l.kubectl("", "-n", l.ns, "get", "retainedvolume", diskName(disk), "-o", "jsonpath={.status.fromClusterName}")
		if err != nil || out != "app" {
			return fmt.Sprintf("%q, %v", out, err)
		}
		return ""
	})
}

// onProxmox looks for the disk on the tenant's storage.
func (l *lab) onProxmox(disk string) bool {
	l.t.Helper()
	px := l.proxmoxReader()
	var nodes []struct{ Node string }
	if err := px.Get(context.Background(), "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		l.t.Fatalf("listing Proxmox nodes: %v", err)
	}
	for _, n := range nodes {
		var vols []struct{ VolID string }
		if err := px.Get(context.Background(), "/nodes/"+n.Node+"/storage/"+l.storage+"/content", nil, &vols); err != nil {
			l.t.Fatalf("listing %s on %s: %v", l.storage, n.Node, err)
		}
		for _, v := range vols {
			if strings.HasSuffix(v.VolID, disk) {
				return true
			}
		}
	}
	return false
}

// retainedVolumeCheck makes a volume with reclaim policy Retain: deleting the
// cluster is refused and names it, until the owner agrees. It returns the disk.
func (l *lab) retainedVolumeCheck(cluster string, wl func(string, ...string) (string, error)) string {
	const claim = `apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: e2e-retained}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}, storageClassName: kurnik-default}
---
apiVersion: v1
kind: Pod
metadata: {name: e2e-retained}
spec:
  containers: [{name: c, image: nginx:1.29, volumeMounts: [{name: v, mountPath: /data}]}]
  volumes: [{name: v, persistentVolumeClaim: {claimName: e2e-retained}}]
`
	if out, err := wl(claim, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("claim to retain: %v\n%s", err, out)
	}
	var pv, disk string
	l.eventually("the claim to retain is bound", 5*time.Minute, func() string {
		pv, _ = wl("", "get", "pvc", "e2e-retained", "-o", "jsonpath={.spec.volumeName}")
		if pv == "" {
			return "not bound"
		}
		disk, _ = wl("", "get", "pv", pv, "-o", "jsonpath={.spec.csi.volumeHandle}")
		return ""
	})
	disk = l.retain(pv, disk, wl)
	owner := []string{"--as=e2e-owner", "--as-group=" + l.owners, "-n", l.ns}
	out, err := l.kubectl("", append(owner, "delete", "cluster", cluster, "--wait=false")...)
	if err == nil || !strings.Contains(out, "[RetainedVolumes]") || !strings.Contains(out, disk) {
		l.t.Fatalf("deleting a cluster with the retained volume %s: %v\n%s", disk, err, out)
	}
	l.must("", append(owner, "annotate", "cluster", cluster, controller.AnnotationDeleteRetained+"=true")...)
	return disk
}

// retain gives a PersistentVolume the reclaim policy Retain and returns the
// name of its disk; handle is what its CSI driver calls it.
func (l *lab) retain(pv, handle string, wl func(string, ...string) (string, error)) string {
	l.t.Helper()
	disk := handle[strings.LastIndex(handle, "/")+1:]
	if !strings.HasPrefix(disk, "vm-") {
		l.t.Fatalf("PersistentVolume %s names no disk: %q", pv, handle)
	}
	if out, err := wl("", "patch", "pv", pv, "-p", `{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}`); err != nil {
		l.t.Fatalf("retaining %s: %v\n%s", pv, err, out)
	}
	return disk
}

// taskLogCheck reads the task log with the tenant's CSI and cloud controller
// tokens, after the cluster has run, and expects only the tenant's own tasks
// (decision 0023, item 3). CAPMOX keeps Sys.Audit, which shows all.
func (l *lab) taskLogCheck(ctx context.Context, px *proxmox.Client, base string) {
	var nodes []struct{ Node string }
	if err := px.Get(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) == 0 {
		l.t.Fatalf("listing Proxmox nodes: %v", err)
	}
	for _, comp := range []string{"csi", "ccm"} {
		c := l.tenantClient(comp)
		paths := []string{"/cluster/tasks"}
		for _, n := range nodes {
			paths = append(paths, "/nodes/"+n.Node+"/tasks")
		}
		for _, p := range paths {
			var tasks []struct{ User string }
			if err := c.Get(ctx, p, nil, &tasks); err != nil {
				l.t.Errorf("%s token reading %s: %v", comp, p, err)
				continue
			}
			for _, tk := range tasks {
				// The tenant's one user and its tokens, or its component
				// users (decision 0030, point 6), and no other tenant's.
				if !strings.HasPrefix(tk.User, base+"@") && !strings.HasPrefix(tk.User, base+"_") {
					l.t.Errorf("the %s token sees a task of %s in %s", comp, tk.User, p)
					break
				}
			}
		}
	}
}

// firewallTamperCheck turns off the firewall of one of the tenant's VMs
// with the lab's platform token, as a person or a leaked platform token
// could; the tenant's own tokens cannot (decision 0032, privilegeChecks).
// kurnik must put it back within three minutes, record the event
// FirewallChanged and set the tenant's Isolated to False with that reason
// (decision 0030).
func (l *lab) firewallTamperCheck(ctx context.Context, px *proxmox.Client, pool string) {
	members, err := poolMembers(ctx, px, pool)
	if err != nil || len(members) == 0 {
		l.t.Fatalf("pool %s: %v, %d members", pool, err, len(members))
	}
	// A node of the cluster, not its placeholder VM (decision 0030).
	i := slices.IndexFunc(members, func(m labPoolMember) bool {
		return !strings.HasSuffix(m.Name, "-volumes")
	})
	if i < 0 {
		l.t.Fatalf("pool %s holds no node VM", pool)
	}
	m := members[i]
	opts := fmt.Sprintf("/nodes/%s/qemu/%d/firewall/options", m.Node, m.VMID)
	// A client whose guard lets it change this one VM of the installation
	// and nothing else.
	one := *px
	one.Guard = &proxmox.Guard{Prefix: installPrefix(pool, l.tenant), VMIDMin: m.VMID, VMIDMax: m.VMID}
	if err := one.Put(ctx, opts, map[string][]string{"enable": {"0"}}, nil); err != nil {
		l.t.Errorf("turning off VM %d's firewall: %v", m.VMID, err)
		return
	}
	l.eventually("kurnik puts back the firewall of VM "+fmt.Sprint(m.VMID), 3*time.Minute, func() string {
		var o struct {
			Enable int `json:"enable"`
		}
		if err := px.Get(ctx, opts, nil, &o); err != nil || o.Enable != 1 {
			return fmt.Sprintf("enable=%d %v", o.Enable, err)
		}
		return ""
	})
	l.eventually("event FirewallChanged in "+l.ns, time.Minute, func() string {
		out, _ := l.kubectl("", "-n", l.ns, "get", "events", "--field-selector", "reason=FirewallChanged", "-o", "name")
		if strings.TrimSpace(out) == "" {
			return "no event"
		}
		return ""
	})
	l.eventually("tenant Isolated=False/FirewallChanged", time.Minute, func() string {
		r := l.jsonpath("get", "tenant", l.tenant, "-o",
			`jsonpath={.status.conditions[?(@.type=="Isolated")].status}/{.status.conditions[?(@.type=="Isolated")].reason}`)
		if r != "False/FirewallChanged" {
			return r
		}
		return ""
	})
}

// installPrefix is the installation prefix kurnik-<ID>- of a tenant's pool,
// nested (kurnik-<ID>/<tenant>) or flat (kurnik-<ID>-<tenant>, made before
// decision 0030).
func installPrefix(pool, tenant string) string {
	if parent, nested := strings.CutSuffix(pool, "/"+tenant); nested {
		return parent + "-"
	}
	return strings.TrimSuffix(pool, tenant)
}

// ACL subject parameters of /access/acl.
const (
	paramTokens = "tokens"
	paramUsers  = "users"
)

// labPoolMember is one member of a pool.
type labPoolMember struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Name string `json:"name"`
}

// poolMembers reads a pool by its poolid parameter, which a nested pool
// needs; a pool Proxmox does not list is IsNotFound.
func poolMembers(ctx context.Context, px *proxmox.Client, pool string) ([]labPoolMember, error) {
	var out []struct {
		PoolID  string          `json:"poolid"`
		Members []labPoolMember `json:"members"`
	}
	if err := px.Get(ctx, "/pools", url.Values{"poolid": {pool}}, &out); err != nil {
		return nil, err
	}
	for _, p := range out {
		if p.PoolID == pool {
			return p.Members, nil
		}
	}
	return nil, &proxmox.APIError{Method: http.MethodGet, Path: "/pools", Status: http.StatusNotFound,
		Message: "pool " + pool + " does not exist"}
}

// foreignGrantCheck has the tenant's CAPMOX token grant the role
// kurnik-<ID>-csi-vm on one of its own VMs to the tenant's CSI token, which
// Proxmox allows (VM.Allocate stands in for Permissions.Modify there) and
// which is harmless: that token has the role on the whole pool already.
// kurnik did not make the grant, so it must take it back within two minutes
// and record the event ForeignGrantRemoved on the Tenant.
func (l *lab) foreignGrantCheck(ctx context.Context, px *proxmox.Client, pool, kind, subject string) {
	vms, err := px.PoolVMs(ctx, pool)
	if err != nil || len(vms) == 0 {
		l.t.Fatalf("pool %s: %v, %d VMs", pool, err, len(vms))
	}
	path := fmt.Sprintf("/vms/%d", vms[0])
	role := installPrefix(pool, l.tenant) + "csi-vm"
	form := url.Values{"path": {path}, "roles": {role}, kind: {subject}, "propagate": {"0"}}
	if err := send(ctx, l.tenantClient("capmox"), http.MethodPut, "/access/acl", form); err != nil {
		if classify(err, false) != refused {
			l.t.Fatalf("capmox granting %s on %s: %v; the check proves nothing", role, path, err)
		}
		l.t.Logf("privileges N10b: Proxmox refuses capmox granting %s on %s now; nothing to take back", role, path)
		return
	}
	l.eventually("kurnik takes back the grant on "+path, 2*time.Minute, func() string {
		var entries []struct {
			Path, RoleID, UGID string
		}
		if err := px.Get(ctx, "/access/acl", nil, &entries); err != nil {
			return err.Error()
		}
		for _, e := range entries {
			if e.Path == path && e.RoleID == role && e.UGID == subject {
				return "still there"
			}
		}
		return ""
	})
	l.eventually("event ForeignGrantRemoved on tenant "+l.tenant, time.Minute, func() string {
		out, _ := l.kubectl("", "get", "events", "-A", "--field-selector",
			"reason=ForeignGrantRemoved,involvedObject.name="+l.tenant, "-o", "name")
		if strings.TrimSpace(out) == "" {
			return "no event"
		}
		return ""
	})
}

// storageGroupCheck tells whether each component user of the tenant is in
// exactly the storage groups it should be: the tenant's storage for the
// CAPMOX and CSI users, none for the cloud controller's (decision 0030,
// point 6). A storage group of any other storage would let the tenant
// allocate where it was not given room.
func (l *lab) storageGroupCheck(ctx context.Context, px *proxmox.Client, inst string,
	tokens []struct{ Component, ID string }) {
	l.t.Helper()
	for _, tk := range tokens {
		user, _, _ := strings.Cut(tk.ID, "!")
		var u struct {
			Groups any `json:"groups"`
		}
		if err := px.Get(ctx, "/access/users/"+user, nil, &u); err != nil {
			l.t.Errorf("reading user %s: %v", user, err)
			continue
		}
		var storageGroups []string
		for _, g := range listOf(u.Groups) {
			if strings.HasPrefix(g, inst+"storage-") {
				storageGroups = append(storageGroups, g)
			}
		}
		want := []string{proxmox.StorageGroup(inst, l.storage)}
		if tk.Component == proxmox.ComponentCCM {
			want = nil
		}
		if !slices.Equal(storageGroups, want) {
			l.t.Errorf("user %s is in storage groups %v, want %v", user, storageGroups, want)
		}
	}
}

// listOf reads a Proxmox list that comes as a JSON array or as a
// comma-separated string.
func listOf(v any) []string {
	switch v := v.(type) {
	case string:
		if v == "" {
			return nil
		}
		return strings.Split(v, ",")
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			out = append(out, fmt.Sprint(e))
		}
		return out
	}
	return nil
}

// emptyStorageCheck tells whether storage holds nothing on any online node
// it is configured on.
func (l *lab) emptyStorageCheck(ctx context.Context, px *proxmox.Client, storage string) {
	l.t.Helper()
	res, err := px.Resources(ctx)
	if err != nil {
		l.t.Errorf("listing resources: %v", err)
		return
	}
	online := map[string]bool{}
	for _, n := range res.Nodes {
		online[n.Name] = n.Online
	}
	for _, n := range res.StorageNodes[storage] {
		if !online[n] {
			continue
		}
		var content []struct{ VolID string }
		if err := px.Get(ctx, "/nodes/"+n+"/storage/"+storage+"/content", nil, &content); err != nil {
			if !proxmox.IsNotFound(err) {
				l.t.Errorf("listing %s on %s: %v", storage, n, err)
			}
			continue
		}
		if len(content) > 0 {
			l.t.Errorf("bootstrap storage %s still holds %+v on %s after the tenant was deleted", storage, content, n)
		}
	}
}
