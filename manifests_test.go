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

package kurnik

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// A patch that adds a whole list takes away what the list had: the operator
// then starts without its spool volume and takes no backups.
func TestManagerKeepsItsVolumes(t *testing.T) {
	read := func(file string) []byte {
		t.Helper()
		b, err := Manifests.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	asJSON := func(b []byte) []byte {
		t.Helper()
		j, err := yaml.YAMLToJSON(b)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	var manager []byte
	for doc := range strings.SplitSeq(string(read("config/manager/manager.yaml")), "\n---\n") {
		if strings.Contains(doc, "kind: Deployment") {
			manager = asJSON([]byte(doc))
		}
	}
	patch, err := jsonpatch.DecodePatch(asJSON(read("config/default/manager_webhook_patch.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if manager, err = patch.Apply(manager); err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	if err := yaml.Unmarshal(manager, &d); err != nil {
		t.Fatal(err)
	}
	volumes := map[string]bool{}
	for _, v := range d.Spec.Template.Spec.Volumes {
		volumes[v.Name] = true
	}
	mounted := map[string]string{}
	for _, m := range d.Spec.Template.Spec.Containers[0].VolumeMounts {
		if !volumes[m.Name] {
			t.Errorf("no volume %s", m.Name)
		}
		mounted[m.Name] = m.MountPath
	}
	certs, spool := mounted["webhook-certs"], mounted["spool"]
	args := strings.Join(d.Spec.Template.Spec.Containers[0].Args, " ")
	if certs == "" || spool == "" || !strings.Contains(args, "--spool-dir="+spool) {
		t.Errorf("mounted %v, args %s", mounted, args)
	}
}

// A tag can be moved to another image, a digest cannot. The operator's own
// image, controller:latest, is replaced by kurnik init. Class releases before
// this test are frozen without digests (decision 0033).
func TestImagesArePinned(t *testing.T) {
	unpinned := []string{"hosted-v0.1.0", "hosted-v0.2.0", "standard-v0.1.0", "standard-v0.2.0", "standard-v0.3.0",
		"standard-v0.3.1", "standard-v0.4.0", "standard-v0.5.0", "standard-v0.6.0"}
	image := regexp.MustCompile(`(?m)^[ -]+image: +([^ \n]+)$`)
	pinned := regexp.MustCompile(`:[^@]+@sha256:[0-9a-f]{64}$`)
	found := 0
	err := fs.WalkDir(Manifests, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".yaml" {
			return err
		}
		if slices.Contains(unpinned, strings.TrimSuffix(path.Base(p), ".yaml")) ||
			slices.Contains(unpinned, path.Base(path.Dir(p))) {
			return nil
		}
		b, err := fs.ReadFile(Manifests, p)
		for _, m := range image.FindAllStringSubmatch(string(b), -1) {
			// Not a pod's image: a repository in the schema of Kamaji's
			// CRD, to which Kamaji adds the tag.
			if strings.HasPrefix(m[1], "registry.k8s.io/kas-network-proxy/") && !strings.Contains(m[1], ":") {
				continue
			}
			found++
			if m[1] != "controller:latest" && !pinned.MatchString(m[1]) {
				t.Errorf("%s: image %s has no digest", p, m[1])
			}
		}
		return err
	})
	if err != nil || found < 5 {
		t.Errorf("%d images found: %v", found, err)
	}
}
