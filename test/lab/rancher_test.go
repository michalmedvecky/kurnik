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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRancherImport follows docs/rancher.md with a Rancher outside the
// management cluster, whose kubectl context is KURNIK_LAB_RANCHER
// (test/nested/rancher.sh makes one): an owner imports a cluster, Rancher sees
// its nodes and one added later, and the cluster is removed from Rancher again.
func TestRancherImport(t *testing.T) {
	rancherContext := os.Getenv("KURNIK_LAB_RANCHER")
	if rancherContext == "" {
		t.Skip("set KURNIK_LAB_RANCHER to the kubectl context of a Rancher")
	}
	owner := os.Getenv("KURNIK_LAB_OIDC_OWNER")
	if owner == "" {
		t.Fatal("set KURNIK_LAB_OIDC_OWNER: the tenant's owner imports the cluster")
	}
	l := newLab(t)
	r := &lab{t: t, context: rancherContext}
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 20, memoryGiB: 48, diskGiB: 300, clusters: 1}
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
	if os.Getenv("KURNIK_LAB_KEEP") == "" {
		t.Cleanup(l.deleteTenant)
	}
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")

	const cluster = "app"
	l.must(l.clusterFile(cluster, 1), "apply", "-f", "-")
	kubectl := l.workload(cluster)
	nodes := controlPlanes(t) + 1
	nodesReady := func(want int) func() string {
		return func() string {
			out, err := kubectl("get", "nodes", "--no-headers")
			if err != nil || strings.Count(out, " Ready ") != want {
				return fmt.Sprintf("want %d nodes Ready: %v %.400s", want, err, out)
			}
			return ""
		}
	}
	l.eventually("the nodes are Ready", 40*time.Minute, nodesReady(nodes))
	l.must("", "-n", l.ns, "wait", "cluster/"+cluster, "--for=condition=Available", "--timeout=15m")
	machines := l.jsonpath("-n", l.ns, "get", "machines", "-o", "jsonpath={.items[*].metadata.uid}")

	// The object that "Import Existing" makes in Rancher's UI.
	r.must(`apiVersion: provisioning.cattle.io/v1
kind: Cluster
metadata: {name: app, namespace: fleet-default}
spec: {}
`, "apply", "-f", "-")
	id := ""
	r.eventually("Rancher takes the cluster", 2*time.Minute, func() string {
		if id = r.jsonpath("-n", "fleet-default", "get", "clusters.provisioning.cattle.io", "app",
			"-o", "jsonpath={.status.clusterName}"); id == "" {
			return "no clusterName"
		}
		return ""
	})
	token := func(field string) string {
		return r.jsonpath("-n", id, "get", "clusterregistrationtokens.management.cattle.io", "default-token",
			"-o", "jsonpath={.status."+field+"}")
	}
	manifest, ca := filepath.Join(t.TempDir(), "import.yaml"), filepath.Join(t.TempDir(), "rancher-ca.pem")
	r.eventually("Rancher gives the manifest", 2*time.Minute, func() string {
		url := token("manifestUrl")
		if url == "" {
			return "no manifestUrl"
		}
		if secret := token("tokenSecretName"); secret != "" {
			url = strings.ReplaceAll(url, "{token}", r.jsonpath("-n", id, "get", "secret", secret,
				"-o", "go-template={{.data.token | base64decode}}"))
		}
		if msg := writeFile(ca, r.jsonpath("get", "settings.management.cattle.io", "cacerts", "-o", "jsonpath={.value}")); msg != "" {
			return msg
		}
		// The URL is a secret: no output.
		if err := exec.Command("curl", "-sfL", "--cacert", ca, "-m", "20", "-o", manifest, url).Run(); err != nil {
			return "download: " + err.Error()
		}
		return ""
	})

	issuer := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation",
		"-o", "jsonpath={.data.oidcIssuerURL}")
	asOwner := l.signedIn(issuer, owner, func(_ string, args ...string) (string, error) { return kubectl(args...) })
	start := time.Now()
	l.eventually("the owner applies the manifest", 3*time.Minute, func() string {
		if out, err := asOwner("apply", "-f", manifest); err != nil {
			return fmt.Sprintf("%v %.400s", err, out)
		}
		return ""
	})
	active := func() string {
		out := r.jsonpath("get", "clusters.management.cattle.io", id,
			"-o", `jsonpath={range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}`)
		if !strings.Contains("\n"+out, "\nReady=True") {
			return out
		}
		return ""
	}
	seen := func(want int) func() string {
		return func() string {
			out := r.jsonpath("-n", id, "get", "nodes.management.cattle.io", "-o", "jsonpath={.items[*].metadata.name}")
			if n := len(strings.Fields(out)); n != want {
				return fmt.Sprintf("Rancher sees %d nodes, want %d", n, want)
			}
			return active()
		}
	}
	l.eventually("the cluster is active in Rancher with its nodes", 10*time.Minute, seen(nodes))
	measured(t, "import into Rancher: %s", time.Since(start).Round(time.Second))

	// Rancher's agent put its webhook and Fleet into the cluster by now, or
	// does while the node joins.
	l.must(l.clusterFile(cluster, 2), "apply", "-f", "-")
	l.eventually("a second worker is Ready", 20*time.Minute, nodesReady(nodes+1))
	l.eventually("Rancher sees it", 5*time.Minute, seen(nodes+1))
	if out := l.must("", "get", "crd", "-o", "name"); strings.Contains(out, "cattle.io") {
		t.Errorf("Rancher left something in the management cluster:\n%s", out)
	}

	r.must("", "-n", "fleet-default", "delete", "clusters.provisioning.cattle.io", "app", "--timeout=10m")
	l.eventually("Rancher's agent, its rights and its webhook are gone from the cluster", 10*time.Minute, func() string {
		for _, object := range []string{"namespace/cattle-system", "clusterrolebinding/cattle-admin-binding",
			"validatingwebhookconfiguration/rancher.cattle.io", "mutatingwebhookconfiguration/rancher.cattle.io"} {
			if out, err := kubectl("get", object); err == nil || !strings.Contains(out, "NotFound") {
				return fmt.Sprintf("%s: %v %.300s", object, err, out)
			}
		}
		return ""
	})
	if out, err := asOwner("create", "namespace", "after-rancher"); err != nil {
		t.Errorf("the owner cannot make a namespace after Rancher: %v %.400s", err, out)
	}
	for _, kind := range []string{"namespaces", "clusterroles", "clusterrolebindings"} {
		out, _ := kubectl("get", kind, "-o", "name")
		for line := range strings.Lines(out) {
			if strings.Contains(line, "cattle") || strings.Contains(line, "fleet") {
				t.Logf("left behind by Rancher: %s", strings.TrimSpace(line))
			}
		}
	}
	l.must("", "-n", l.ns, "wait", "cluster/"+cluster, "--for=condition=Available", "--timeout=5m")
	now := l.jsonpath("-n", l.ns, "get", "machines", "-o", "jsonpath={.items[*].metadata.uid}")
	for uid := range strings.FieldsSeq(machines) {
		if !strings.Contains(now, uid) {
			t.Errorf("machine %s was replaced", uid)
		}
	}
	l.must("", "-n", l.ns, "delete", "cluster", cluster, "--timeout=15m")
}
