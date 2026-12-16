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

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadImageEnv(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "env.yaml")
	if err := os.WriteFile(p, []byte(`apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata: {name: lab}
spec:
  endpoint: {urls: ["https://pve1.example.com:8006/"], insecureSkipVerify: true}
  nodes: [pve1]
  templatePool: kurnik-images
  storage: [shared]
  vmidRange: {start: 7300, end: 7999}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := readImageEnv(p)
	if err != nil {
		t.Fatal(err)
	}
	if e.url != "https://pve1.example.com:8006" || !e.insecure || e.nodes[0] != "pve1" ||
		e.templatePool != "kurnik-images" || e.storage[0] != "shared" || e.vmidStart != 7300 || e.vmidEnd != 7999 {
		t.Fatalf("env = %+v", e)
	}
}

func TestRunImageValidates(t *testing.T) {
	for args, want := range map[string]string{
		"":       "usage",
		"import": "required",
		"import --environment e --token-file t --file f --vmid 7001 --kubernetes-version 1.36": "not of the form",
	} {
		err := runImage(strings.Fields(args))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
}
