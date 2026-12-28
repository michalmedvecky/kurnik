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

// cisFile runs kube-bench; it is the file docs/cis-benchmark.md gives to users.
const cisFile = "../../docs/examples/kube-bench.yaml"

// cisDoc is the published result. The test holds the clusters to it.
const cisDoc = "../../docs/cis-benchmark.md"

// cisChecks runs the CIS Kubernetes Benchmark against the cluster and compares
// what does not pass with the table in docs/cis-benchmark.md, both ways: a
// check that begins to fail and a row that no longer holds are errors.
func (l *lab) cisChecks(cluster, family string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	jobs := []string{"control-plane", "worker"}
	sections := []string{"1.1.", "1.2.", "1.3.", "1.4.", "2.", "3.", "4.", "5."}
	if family == "hosted" {
		// The control plane has no node, and so no files on one.
		jobs, sections = jobs[1:], sections[1:]
	}
	results := l.cisNodes(jobs, wl)
	if family == "hosted" {
		results = append(results, l.cisHosted(cluster)...)
	}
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
	// A part of the benchmark that did not run would look like one that passes.
	for _, section := range sections {
		if !slices.ContainsFunc(results, func(r cisResult) bool { return strings.HasPrefix(r.ID, section) }) {
			l.t.Errorf("CIS section %s* did not run", section)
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
	l.t.Logf("measured: CIS benchmark, class %s: %d of %d checks pass, %d fail, %d are for a person to judge",
		family, len(text)-len(open), len(text), failed, len(open)-failed)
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
}

func parseCIS(out string) ([]cisResult, error) {
	// kubectl and kube-bench may have warned before the result.
	if i := strings.Index(out, `{"Controls":`); i > 0 {
		out = out[i:]
	}
	var doc struct {
		Controls []struct {
			Tests []struct {
				Results []cisResult `json:"results"`
			} `json:"tests"`
		} `json:"Controls"`
	}
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&doc); err != nil {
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

// cisManifest is the file for users, changed to answer in JSON.
func (l *lab) cisManifest() string {
	l.t.Helper()
	b, err := os.ReadFile(cisFile)
	if err != nil {
		l.t.Fatal(err)
	}
	const format = `{name: FORMAT, value: ""}`
	if strings.Count(string(b), format) != 2 {
		l.t.Fatalf("%s has no two places to ask for JSON", cisFile)
	}
	return strings.ReplaceAll(string(b), format, `{name: FORMAT, value: "--json"}`)
}

// cisNodes runs kube-bench on a control-plane node, which a hosted cluster has
// not, and on a worker, where the policy checks look at the whole cluster.
func (l *lab) cisNodes(jobs []string, wl func(string, ...string) (string, error)) []cisResult {
	l.t.Helper()
	file := l.cisManifest()
	if out, err := wl(file, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("kube-bench: %v\n%s", err, out)
	}
	defer func() { _, _ = wl(file, "delete", "--wait=false", "--ignore-not-found", "-f", "-") }()
	res := []cisResult{}
	for _, job := range jobs {
		var r []cisResult
		l.eventually("kube-bench, job "+job, 10*time.Minute, func() string {
			s, err := wl("", "-n", "cis", "get", "job", job, "-o", "jsonpath={.status.succeeded}/{.status.failed}")
			if err == nil && s == "/1" {
				out, _ := wl("", "-n", "cis", "logs", "job/"+job)
				l.t.Fatalf("kube-bench, job %s: %s", job, out)
			}
			if err != nil || s != "1/" {
				pods, _ := wl("", "-n", "cis", "get", "pods", "--no-headers")
				return fmt.Sprintf("%v %q %.300s", err, s, pods)
			}
			out, err := wl("", "-n", "cis", "logs", "job/"+job)
			if err != nil {
				return fmt.Sprintf("%v %.300s", err, out)
			}
			if r, err = parseCIS(out); err != nil {
				return err.Error()
			}
			return ""
		})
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
		name := ""
		// A pod that is being replaced still counts as running, but starts no
		// container any more.
		l.eventually("no pod of "+sel+" is being replaced", 5*time.Minute, func() string {
			out := l.jsonpath("-n", l.ns, "get", "pods", "-l", sel, "-o",
				`jsonpath={range .items[*]}{.metadata.name}={.status.phase}{.metadata.deletionTimestamp} {end}`)
			for p := range strings.FieldsSeq(out) {
				var ok bool
				if name, ok = strings.CutSuffix(p, "=Running"); !ok {
					return out
				}
			}
			if name == "" {
				return "there is none"
			}
			return ""
		})
		return name
	}
	// The same image as in the file for users.
	_, image, _ := strings.Cut(l.cisManifest(), "image: ")
	image, _, _ = strings.Cut(image, "\n")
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
kube-bench run -D /tmp/cfg --config /tmp/cfg/config.yaml --benchmark cis-2.0 ` + c.args +
			` --json --outputfile /tmp/r.json >/tmp/log 2>&1 || { cat /tmp/log; exit 1; }; cat /tmp/r.json`
		name := fmt.Sprintf("cis-%x", time.Now().UnixNano())
		if out, err := l.kubectl("", "-n", l.ns, "debug", c.pod, "--profile=baseline", "--image="+image,
			"--target="+c.container, "--container="+name, "--quiet", "--", "sh", "-c", script); err != nil {
			l.t.Errorf("kube-bench beside %s: %v\n%s", c.container, err, out)
			continue
		}
		var r []cisResult
		l.eventually("kube-bench beside "+c.container, 5*time.Minute, func() string {
			s := l.jsonpath("-n", l.ns, "get", "pod", c.pod, "-o",
				`jsonpath={.status.ephemeralContainerStatuses[?(@.name=="`+name+`")].state}`)
			if !strings.Contains(s, "terminated") {
				// Right after kubectl debug there is no state at all yet.
				return "not finished: " + s
			}
			// Seen once: terminated here, and for the logs still to be created.
			var err error
			if r, err = parseCIS(l.jsonpath("-n", l.ns, "logs", c.pod, "-c", name)); err != nil {
				return s + ": " + err.Error()
			}
			return ""
		})
		all = append(all, r...)
	}
	return all
}
