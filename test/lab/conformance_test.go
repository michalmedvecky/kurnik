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
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestConformance runs the Kubernetes conformance tests against a new
// cluster with two workers, with KURNIK_LAB_CONFORMANCE=1; with
// KURNIK_LAB_HOSTED=1 as well, against one of class hosted. The program
// hydrophone has to be on PATH; it leaves its results in
// KURNIK_LAB_CONFORMANCE_DIR (default: a temporary directory).
func TestConformance(t *testing.T) {
	if os.Getenv("KURNIK_LAB_CONFORMANCE") != "1" {
		t.Skip("set KURNIK_LAB_CONFORMANCE=1; the tests take about two hours")
	}
	l := newLab(t)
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

	const cluster, workers = "app", 2
	file, nodes := l.clusterFile(cluster, workers), workers+controlPlanes(t)
	if os.Getenv("KURNIK_LAB_HOSTED") == "1" {
		file, nodes = atVersion(fmt.Sprintf(hostedYAML, cluster, l.ns, nodeOS())), workers
	}
	l.must(file, "apply", "-f", "-")
	kubectl := l.workload(cluster)
	l.eventually("every node and system pod is Ready", 40*time.Minute, func() string {
		out, err := kubectl("get", "nodes", "--no-headers")
		if err != nil || strings.Count(out, " Ready ") != nodes {
			return fmt.Sprintf("want %d nodes Ready: %v %.400s", nodes, err, out)
		}
		if out, err = kubectl("-n", "kube-system", "wait", "pods", "--all", "--for=condition=Ready", "--timeout=5s"); err != nil {
			return fmt.Sprintf("%.400s", out)
		}
		return ""
	})
	version := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.spec.topology.version}")

	dir := os.Getenv("KURNIK_LAB_CONFORMANCE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	kubeconfig := filepath.Join(t.TempDir(), "admin.kubeconfig")
	if msg := writeFile(kubeconfig, l.jsonpath("-n", l.ns, "get", "secret", cluster+"-kubeconfig",
		"-o", "go-template={{.data.value | base64decode}}")); msg != "" {
		t.Fatal(msg)
	}
	start := time.Now()
	// Ginkgo runs the tests marked Serial alone, after the others.
	ctx := t.Context()
	if end, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end.Add(-10*time.Minute))
		defer cancel()
	}
	log, err := os.Create(filepath.Join(dir, "hydrophone.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "hydrophone", "--conformance", "--parallel", "3",
		"--kubeconfig", kubeconfig, "--output-dir", dir)
	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Run()
	_ = log.Close()
	out, _ := os.ReadFile(log.Name())
	passed, skipped, failed, rerr := junitResults(filepath.Join(dir, "junit_01.xml"))
	if rerr != nil {
		t.Fatalf("no results: %v; hydrophone: %v\n%s", rerr, err, tail(string(out), 3000))
	}
	measured(t, "conformance of %s %s: %d passed, %d failed, %d skipped, %s", l.jsonpath("-n", l.ns, "get", "cluster", cluster,
		"-o", "jsonpath={.spec.topology.classRef.name}"), version, passed, len(failed), len(skipped), time.Since(start).Round(time.Minute))
	for _, name := range failed {
		t.Errorf("conformance test failed: %s", name)
	}
	// Nothing here asks to skip a conformance test: it skipped itself, or never ran.
	for _, name := range skipped {
		t.Errorf("conformance test skipped: %s", name)
	}
	if err != nil && len(failed) == 0 {
		t.Errorf("hydrophone: %v\n%s", err, tail(string(out), 3000))
	}
	// Kubernetes 1.36 has more than 400 of them.
	if passed < 400 {
		t.Errorf("only %d tests passed; did the run end early?", passed)
	}
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }

// oneLine is the end of a text, on one line: the CI's report leaves out most
// lines of a message.
func oneLine(s string, n int) string { return tail(strings.Join(strings.Fields(s), " "), n) }

type junitFailure struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

// junitResults reads how many conformance tests passed and the names of those
// that did not, the failed ones with their message and the end of their log. The file lists every other test of Kubernetes as skipped.
func junitResults(path string) (passed int, skipped, failed []string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, nil, err
	}
	var res struct {
		Suites []struct {
			Cases []struct {
				Name    string        `xml:"name,attr"`
				Status  string        `xml:"status,attr"`
				Skipped *struct{}     `xml:"skipped"`
				Failure *junitFailure `xml:"failure"`
				Error   *junitFailure `xml:"error"`
				Log     string        `xml:"system-err"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal(b, &res); err != nil {
		return 0, nil, nil, err
	}
	for _, s := range res.Suites {
		for _, c := range s.Cases {
			switch {
			case c.Failure != nil || c.Error != nil:
				why := c.Failure
				if why == nil {
					why = c.Error
				}
				failed = append(failed, fmt.Sprintf("%s\n  %s\n  %s", c.Name, oneLine(why.Message+" "+why.Text, 1200), oneLine(c.Log, 2000)))
			case !strings.Contains(c.Name, "[Conformance]"):
			case c.Skipped != nil:
				skipped = append(skipped, c.Name)
			default:
				passed++
			}
		}
	}
	return passed, skipped, failed, nil
}
