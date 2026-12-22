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
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	cisImage     = "docker.io/aquasec/kube-bench:v0.17.0@sha256:6ec44f70a156bc2b622a421c6848b280bfd514fd28ae198d8e78ea1c943984ea"
	cisBenchmark = "cis-2.0"
)

// cisSetup gives kube-bench a view of what its policy checks list, and no
// Secrets. It is deleted afterwards.
const cisSetup = `apiVersion: v1
kind: Namespace
metadata: {name: cis, labels: {pod-security.kubernetes.io/enforce: privileged}}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: kube-bench, namespace: cis}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: cis-kube-bench}
rules:
- {apiGroups: [""], resources: [pods, serviceaccounts, namespaces, configmaps, nodes], verbs: [get, list]}
- {apiGroups: [rbac.authorization.k8s.io], resources: [roles, clusterroles, rolebindings, clusterrolebindings], verbs: [get, list]}
- {apiGroups: [networking.k8s.io], resources: [networkpolicies], verbs: [get, list]}
# kubectl auth can-i --as=system:authenticated
- {apiGroups: [""], resources: [users], resourceNames: ["system:authenticated"], verbs: [impersonate]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: cis-kube-bench}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cis-kube-bench}
subjects: [{kind: ServiceAccount, name: kube-bench, namespace: cis}]
`

// cisJob runs kube-bench on one node: %[1]s its short name, %[2]s the node,
// %[3]s the targets, %[4]s the image, %[5]s the benchmark.
const cisJob = `apiVersion: batch/v1
kind: Job
metadata: {name: %[1]s, namespace: cis}
spec:
  backoffLimit: 0
  template:
    spec:
      nodeName: %[2]s
      hostPID: true
      restartPolicy: Never
      serviceAccountName: kube-bench
      tolerations: [{operator: Exists}]
      containers:
      - name: kube-bench
        image: %[4]s
        command:
        - sh
        - -c
        # Of itself kubectl uses the pod's account only without --as, which some
        # checks pass, so it gets a kubeconfig.
        - |
          sa=/var/run/secrets/kubernetes.io/serviceaccount
          { kubectl config set-cluster c --server="https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT" --certificate-authority=$sa/ca.crt &&
            kubectl config set-credentials u --token="$(cat $sa/token)" &&
            kubectl config set-context c --cluster=c --user=u &&
            kubectl config use-context c &&
            kube-bench run --benchmark %[5]s --targets %[3]s --json --outputfile /tmp/r.json; } >/tmp/log 2>&1 ||
            { cat /tmp/log; exit 1; }
          cat /tmp/r.json
        env: [{name: KUBECONFIG, value: /tmp/kubeconfig}]
        volumeMounts:
        - {name: etc-kubernetes, mountPath: /etc/kubernetes, readOnly: true}
        - {name: etc-systemd, mountPath: /etc/systemd, readOnly: true}
        - {name: lib-systemd, mountPath: /lib/systemd, readOnly: true}
        - {name: kubelet, mountPath: /var/lib/kubelet, readOnly: true}
        - {name: cni, mountPath: /etc/cni/net.d, readOnly: true}
        - {name: var-lib, mountPath: /var/lib/etcd, subPath: etcd, readOnly: true}
      volumes:
      - {name: etc-kubernetes, hostPath: {path: /etc/kubernetes}}
      - {name: etc-systemd, hostPath: {path: /etc/systemd}}
      - {name: lib-systemd, hostPath: {path: /usr/lib/systemd}}
      - {name: kubelet, hostPath: {path: /var/lib/kubelet}}
      - {name: cni, hostPath: {path: /etc/cni/net.d}}
      - {name: var-lib, hostPath: {path: /var/lib}}
`

// cisDoc is the published result. The test holds the clusters to it.
const cisDoc = "../../docs/cis-benchmark.md"

// cisChecks runs the CIS Kubernetes Benchmark against the cluster and compares
// what does not pass with the table in docs/cis-benchmark.md, both ways: a
// check that begins to fail and a row that no longer holds are errors.
func (l *lab) cisChecks(cluster, family string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	results := l.cisNodes(wl)
	if family == "hosted" {
		results = append(results, l.cisHosted(cluster)...)
	}
	for i := range results {
		if len(results[i].Actual) > 2500 {
			results[i].Actual = results[i].Actual[:2500]
		}
	}
	dump, _ := json.Marshal(results)
	_ = os.WriteFile(os.Getenv("WORK")+"/logs/cis.json", dump, 0o600)
	l.hardeningChecks(cluster, family, wl)
	l.t.SkipNow()
	if l.t.Failed() {
		l.t.Log("the benchmark's results are not compared: something failed before")
		return
	}
	doc, err := os.ReadFile(cisDoc)
	if err != nil {
		l.t.Fatal(err)
	}
	// Some checks run on both kinds of node; one that fails counts.
	open, text := map[string]string{}, map[string]string{}
	for _, r := range results {
		text[r.ID] = r.Text
		if r.Status != "PASS" {
			open[r.ID] = r.Status
		}
	}
	listed := cisListed(string(doc), family)
	for _, id := range slices.Sorted(maps.Keys(open)) {
		if !listed[id] {
			l.t.Errorf("CIS %s (%s) is %s and has no row for class %s in docs/cis-benchmark.md", id, text[id], open[id], family)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(listed)) {
		if open[id] == "" {
			l.t.Errorf("CIS %s (%s) passes: take class %s out of its row in docs/cis-benchmark.md", id, text[id], family)
		}
	}
	failed := 0
	for _, s := range open {
		if s == "FAIL" {
			failed++
		}
	}
	l.t.Logf("measured: %s, class %s: %d of %d checks pass, %d fail, %d are for a person to judge",
		cisBenchmark, family, len(text)-len(open), len(text), failed, len(open)-failed)
}

// cisListed reads the rows "| ids | classes | verdict | why |" of the table
// for one class family; ids are separated by commas.
func cisListed(doc, family string) map[string]bool {
	ids := map[string]bool{}
	for line := range strings.Lines(doc) {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) < 6 || !strings.Contains(cells[2], family) {
			continue
		}
		for id := range strings.SplitSeq(cells[1], ",") {
			if id = strings.TrimSpace(id); id != "" && id[0] >= '1' && id[0] <= '5' {
				ids[id] = true
			}
		}
	}
	return ids
}

// hardeningChecks sees at work what the benchmark only reads from arguments:
// Pod Security by default, the audit log, and seccomp for a pod that asks for
// nothing.
func (l *lab) hardeningChecks(cluster, family string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	const pod = `apiVersion: v1
kind: Pod
metadata: {name: hardening}
spec:
  restartPolicy: Never
  containers:
  - name: c
    image: busybox:1.37
    command: [grep, "Seccomp:", /proc/self/status]
    %s
`
	if out, err := wl(fmt.Sprintf(pod, "securityContext: {privileged: true}"), "-n", "default", "apply", "-f", "-"); err == nil ||
		!strings.Contains(out, "violates PodSecurity") {
		l.t.Errorf("a privileged pod in namespace default: want a refusal by PodSecurity, got %v %s", err, out)
	}
	if out, err := wl(fmt.Sprintf(pod, ""), "-n", "default", "apply", "-f", "-"); err != nil {
		l.t.Fatalf("an ordinary pod: %v %s", err, out)
	}
	l.eventually("an ordinary pod runs with seccomp", 5*time.Minute, func() string {
		out, err := wl("", "-n", "default", "logs", "hardening")
		if err != nil || !strings.Contains(out, "Seccomp:\t2") {
			return fmt.Sprintf("%v %.200s", err, out)
		}
		return ""
	})
	_, _ = wl("", "-n", "default", "delete", "pod", "hardening", "--wait=false")
	audit := func() string {
		if family == "hosted" {
			var all strings.Builder
			for _, p := range strings.Fields(l.jsonpath("-n", l.ns, "get", "pods", "-l",
				"component.kamaji.clastix.io/datastore="+l.ns+"."+cluster, "-o", "jsonpath={.items[*].metadata.name}")) {
				all.WriteString(l.jsonpath("-n", l.ns, "logs", p, "-c", "kube-apiserver"))
			}
			return all.String()
		}
		node, _ := wl("", "get", "nodes", "-l", "node-role.kubernetes.io/control-plane", "-o", "jsonpath={.items[0].metadata.name}")
		out, _ := wl("", "get", "--raw", "/api/v1/nodes/"+node+"/proxy/logs/kubernetes/audit/audit.log")
		return out
	}
	l.eventually("the refusal is in the audit log", 2*time.Minute, func() string {
		found, log := false, audit()
		for line := range strings.Lines(log) {
			if strings.Contains(line, `"requestObject"`) {
				l.t.Fatalf("the audit log holds an object: %.500s", line)
			}
			found = found || strings.Contains(line, "audit.k8s.io") && strings.Contains(line, "violates PodSecurity")
		}
		if !found {
			return fmt.Sprintf("not in %d bytes: %.300s", len(log), log)
		}
		return ""
	})
}

type cisResult struct {
	ID     string `json:"test_number"`
	Text   string `json:"test_desc"`
	Status string `json:"status"`
	Actual string `json:"actual_value"`
}

func parseCIS(out string) ([]cisResult, error) {
	var doc struct {
		Controls []struct {
			Tests []struct {
				Results []cisResult `json:"results"`
			} `json:"tests"`
		} `json:"Controls"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return nil, fmt.Errorf("%w: %.500s", err, out)
	}
	var all []cisResult
	for _, c := range doc.Controls {
		for _, g := range c.Tests {
			all = append(all, g.Results...)
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no results: %.500s", out)
	}
	return all, nil
}

// cisNodes runs kube-bench on one control-plane node, if the cluster has any,
// and on one worker. The policy checks look at the whole cluster and run on
// the worker.
func (l *lab) cisNodes(wl func(string, ...string) (string, error)) []cisResult {
	l.t.Helper()
	if out, err := wl(cisSetup, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("kube-bench: %v\n%s", err, out)
	}
	defer func() {
		_, _ = wl(cisSetup, "delete", "--wait=false", "--ignore-not-found", "-f", "-")
	}()
	res := []cisResult{}
	for part, sel := range map[string]string{
		"control-plane": "node-role.kubernetes.io/control-plane",
		"worker":        "!node-role.kubernetes.io/control-plane",
	} {
		out, _ := wl("", "get", "nodes", "-l", sel, "-o", "jsonpath={.items[*].metadata.name}")
		names := strings.Fields(out)
		if len(names) == 0 {
			continue
		}
		targets, job := "node,policies", cisJob
		if part == "control-plane" {
			targets = "master,etcd,controlplane,node"
		} else {
			// No etcd there; asking for its directory would make it.
			job = strings.Replace(job, "        - {name: var-lib, mountPath: /var/lib/etcd, subPath: etcd, readOnly: true}\n", "", 1)
			job = strings.Replace(job, "      - {name: var-lib, hostPath: {path: /var/lib}}\n", "", 1)
		}
		if out, err := wl(fmt.Sprintf(job, part, names[0], targets, cisImage, cisBenchmark), "apply", "-f", "-"); err != nil {
			l.t.Fatalf("kube-bench: %v\n%s", err, out)
		}
		l.eventually("kube-bench on a "+part+" node", 10*time.Minute, func() string {
			s, _ := wl("", "-n", "cis", "get", "job", part, "-o", "jsonpath={.status.succeeded}/{.status.failed}")
			if s == "/" {
				pods, _ := wl("", "-n", "cis", "get", "pods", "--no-headers")
				return "running: " + pods
			}
			return ""
		})
		out, _ = wl("", "-n", "cis", "logs", "job/"+part)
		r, err := parseCIS(out)
		if err != nil {
			l.t.Errorf("kube-bench on a %s node: %v", part, err)
			continue
		}
		res = append(res, r...)
	}
	return res
}

// cisHosted runs kube-bench in the pods of a hosted control plane, as
// ephemeral containers that see one component's process each. There are no
// files of it on any node, so only the checks of arguments apply.
func (l *lab) cisHosted(cluster string) []cisResult {
	l.t.Helper()
	pod := func(sel string) string {
		name, _, _ := strings.Cut(l.jsonpath("-n", l.ns, "get", "pods", "-l", sel,
			"--field-selector=status.phase=Running", "-o", "jsonpath={.items[*].metadata.name}"), " ")
		return name
	}
	cp := pod("component.kamaji.clastix.io/datastore=" + l.ns + "." + cluster)
	var all []cisResult
	for _, c := range []struct{ pod, container, args string }{
		{cp, "kube-apiserver", "--targets master --group 1.2"},
		{cp, "kube-controller-manager", "--targets master --group 1.3"},
		{cp, "kube-scheduler", "--targets master --group 1.4"},
		{cp, "kube-apiserver", "--targets controlplane"},
		{pod("app.kubernetes.io/name=etcd,app.kubernetes.io/instance=" + cluster), "etcd", "--targets etcd"},
	} {
		// kube-bench stops when a component of the target is not running;
		// optional lets it look at the one that is.
		script := `cp -r cfg /tmp/cfg && sed -i -e '/^    optional: true$/d' -e 's/^    bins:$/    optional: true\n    bins:/' /tmp/cfg/config.yaml &&
kube-bench run -D /tmp/cfg --config /tmp/cfg/config.yaml --benchmark ` + cisBenchmark + " " + c.args +
			` --json --outputfile /tmp/r.json >/tmp/log 2>&1 || { cat /tmp/log; exit 1; }; cat /tmp/r.json`
		name := fmt.Sprintf("cis-%x", time.Now().UnixNano())
		if out, err := l.kubectl("", "-n", l.ns, "debug", c.pod, "--profile=baseline", "--image="+cisImage,
			"--target="+c.container, "--container="+name, "--quiet", "--", "sh", "-c", script); err != nil {
			l.t.Errorf("kube-bench beside %s: %v\n%s", c.container, err, out)
			continue
		}
		l.eventually("kube-bench beside "+c.container, 5*time.Minute, func() string {
			s := l.jsonpath("-n", l.ns, "get", "pod", c.pod, "-o",
				`jsonpath={.status.ephemeralContainerStatuses[?(@.name=="`+name+`")].state}`)
			if !strings.Contains(s, "terminated") {
				return s
			}
			return ""
		})
		r, err := parseCIS(l.jsonpath("-n", l.ns, "logs", c.pod, "-c", name))
		if err != nil {
			l.t.Errorf("kube-bench beside %s: %v", c.container, err)
			continue
		}
		all = append(all, r...)
	}
	return all
}
