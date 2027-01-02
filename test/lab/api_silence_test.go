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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// apiLogMargin is how much of the logs is shown before and after a silence.
	apiLogMargin = 15 * time.Second
	// apiLogLines is how many lines of each container are shown for a silence.
	apiLogLines = 80
)

// apiLogNoise are lines of the API server and etcd that say nothing about a
// silence, and would hide the others.
var apiLogNoise = regexp.MustCompile(`"level":"(info|debug)".*"(apply request took|compact|finished scheduled|stored snapshot|purged)|` +
	` [IW]\d{4} .*(OpenAPI|handler_proxy|ResourceQuota|quota admission|cidrallocator|alloc.go)`)

// explainAPISilences says what the API servers, etcd and kube-vip did while
// the API's address was silent for longer than limit (issue 298). The whole
// logs go to the folder KURNIK_LAB_LOGS, if it is set; lines from around each
// silence go to the test's output. Call it soon after: a replaced node takes
// its logs along.
func (l *lab) explainAPISilences(all []silence, limit time.Duration, wl func(args ...string) (string, error)) {
	t := l.t
	t.Helper()
	all = slices.DeleteFunc(slices.Clone(all), func(s silence) bool { return s.lasted() <= limit })
	if len(all) == 0 {
		return
	}
	since := "--since-time=" + all[0].from.Add(-2*time.Minute).UTC().Format(time.RFC3339)
	names, err := wl("-n", "kube-system", "get", "pods", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		t.Logf("no logs of the silent API: %v %s", err, names)
		return
	}
	for pod := range strings.FieldsSeq(names) {
		if !strings.HasPrefix(pod, "kube-apiserver-") && !strings.HasPrefix(pod, "etcd-") && !strings.HasPrefix(pod, "kube-vip-") {
			continue
		}
		// The container may have restarted, which is an answer in itself.
		for _, previous := range []string{"true", "false"} {
			out, err := wl("-n", "kube-system", "logs", pod, "--timestamps", since, "--previous="+previous, "--request-timeout=30s")
			if err != nil {
				if previous == "false" {
					t.Logf("no logs of %s: %v %.200s", pod, err, out) // the lost node's
				}
				continue
			}
			name := pod
			if previous == "true" {
				name += "-previous"
			}
			if dir := os.Getenv("KURNIK_LAB_LOGS"); dir != "" {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Log(err)
				} else if msg := writeFile(filepath.Join(dir, name+".log"), out); msg != "" {
					t.Log(msg)
				}
			}
			for _, s := range all {
				if lines := logAround(out, s); lines != "" {
					t.Logf("%s around the API's silence of %s from %s on:\n%s", name, s.lasted().Round(time.Second), s.from.UTC().Format(time.TimeOnly), lines)
				}
			}
		}
	}
}

// logAround returns what a log with timestamps has from around a silence, at
// most apiLogLines lines: the first and the last ones.
func logAround(log string, s silence) string {
	var found []string
	for line := range strings.Lines(log) {
		stamp, _, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || at.Before(s.from.Add(-apiLogMargin)) || at.After(s.to.Add(apiLogMargin)) || apiLogNoise.MatchString(line) {
			continue
		}
		line = strings.TrimRight(line, "\n")
		found = append(found, line[:min(len(line), 400)])
	}
	if n := len(found) - apiLogLines; n > 0 {
		found = slices.Concat(found[:apiLogLines/2], []string{fmt.Sprintf("... %d more lines ...", n)}, found[len(found)-apiLogLines/2:])
	}
	return strings.Join(found, "\n")
}
