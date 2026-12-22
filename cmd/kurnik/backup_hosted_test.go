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
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const hostedTestDir = localVolumesRoot + "/pvc-1_tenant-a_data-web-etcd-0"

func TestHostedDatastores(t *testing.T) {
	got := hostedDatastores("tenant-a web web-etcd\ntenant-a new new-etcd\ntenant-a web other\n",
		"tenant-a data-web-etcd-0 "+hostedTestDir+"\nkurnik-monitoring data /var/local-path-provisioner/pvc-2\n\n")
	if want := []hostedDatastore{{Namespace: "tenant-a", Cluster: "web", Dir: hostedTestDir}}; !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// What the backup knows of the etcd's pod is what the operator makes.
func TestHostedMatchesOperator(t *testing.T) {
	if hostedEtcdData != controller.HostedEtcdData || hostedEtcdData+"/"+hostedEtcdDir != controller.HostedEtcdDir ||
		controller.HostedEtcdSuffix != "-etcd" {
		t.Error("the operator's etcd is elsewhere")
	}
}

func TestHostedArchive(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	web := hostedDatastore{Namespace: "tenant-a", Cluster: "web", Dir: hostedTestDir}
	broken := hostedDatastore{Namespace: "tenant-a", Cluster: "db", Dir: hostedTestDir, Missing: "no answer"}
	outside := web
	outside.Dir = localVolumesRoot + "/../../etc"
	for name, c := range map[string]struct {
		hosted []hostedDatastore
		files  []hostedDatastore
		ok     bool
	}{
		"complete":             {[]hostedDatastore{web, broken}, []hostedDatastore{web}, true},
		"listed without data":  {[]hostedDatastore{web}, nil, false},
		"data without listing": {nil, []hostedDatastore{web}, false},
		"directory outside":    {[]hostedDatastore{outside}, []hostedDatastore{outside}, false},
	} {
		dir := backupDir(t)
		for _, h := range c.files {
			p := filepath.Join(dir, filepath.FromSlash(h.member()))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("snapshot"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var buf bytes.Buffer
		if err := writeArchive(&buf, dir, backupManifest{Hosted: c.hosted}, []age.Recipient{id.Recipient()}); err != nil {
			t.Fatal(err)
		}
		m, err := readArchive(&buf, t.TempDir(), []age.Identity{id})
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
		if c.ok && !slices.Equal(m.Hosted, c.hosted) {
			t.Errorf("%s: %+v", name, m.Hosted)
		}
	}
	if err := missingHosted([]hostedDatastore{web}); err != nil {
		t.Error(err)
	}
	if err := missingHosted([]hostedDatastore{web, broken}); err == nil || !strings.Contains(err.Error(), "tenant-a/db") {
		t.Errorf("a backup without a cluster's data passes: %v", err)
	}
	for _, n := range []string{"hosted/../x.db", "hosted/a.db", "hosted/a.b/c.db", "hosted/.a.db"} {
		if allowedMember(n) {
			t.Errorf("%s is allowed", n)
		}
	}
}

func TestPlaceDatastoreScript(t *testing.T) {
	work, dir := t.TempDir(), filepath.Join(t.TempDir(), "it's a volume")
	if err := os.MkdirAll(filepath.Join(work, "etcd", "member"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(placeDatastoreScript(dir), nodeWork, work)
	script = strings.ReplaceAll(script, fmt.Sprintf("%d:%d", hostedEtcdUser, hostedEtcdUser),
		fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, hostedEtcdDir, "member")); err != nil {
		t.Error(err)
	}
}
