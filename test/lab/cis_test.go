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
func (l *lab) cisChecks(family string, wl func(string, ...string) (string, error)) {
	l.t.Helper()
	results := l.cisNodes(wl)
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
	for _, section := range []string{"1.1.", "1.2.", "1.3.", "1.4.", "2.", "3.", "4.", "5."} {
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

// cisNodes runs kube-bench on a control-plane node and on a worker, where the
// policy checks look at the whole cluster.
func (l *lab) cisNodes(wl func(string, ...string) (string, error)) []cisResult {
	l.t.Helper()
	b, err := os.ReadFile(cisFile)
	if err != nil {
		l.t.Fatal(err)
	}
	const format = `{name: FORMAT, value: ""}`
	if strings.Count(string(b), format) != 2 {
		l.t.Fatalf("%s has no two places to ask for JSON", cisFile)
	}
	file := strings.ReplaceAll(string(b), format, `{name: FORMAT, value: "--json"}`)
	if out, err := wl(file, "apply", "-f", "-"); err != nil {
		l.t.Fatalf("kube-bench: %v\n%s", err, out)
	}
	defer func() { _, _ = wl(file, "delete", "--wait=false", "--ignore-not-found", "-f", "-") }()
	res := []cisResult{}
	for _, job := range []string{"control-plane", "worker"} {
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
