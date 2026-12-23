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
	"os"
	"reflect"
	"strings"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// A patch that adds a whole list takes away what the list had: the operator
// then starts without its spool volume and takes no backups.
func TestManagerKeepsItsVolumes(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		b, err := Manifests.ReadFile(path)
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

// The example repository of docs/gitops.md holds the objects of
// docs/install.md, steps 8 and 9.
func TestGitOpsExample(t *testing.T) {
	install, err := os.ReadFile("docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	for file, step := range map[string]string{
		"tenants/team-a.yaml":      "`tenant-a.yaml`:",
		"clusters/team-a/web.yaml": "`cluster-a.yaml`:",
	} {
		b, err := os.ReadFile("docs/examples/gitops/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var example, page struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Spec     map[string]any
		}
		if err := yaml.UnmarshalStrict(b, &struct {
			APIVersion string         `json:"apiVersion"`
			Kind       string         `json:"kind"`
			Metadata   map[string]any `json:"metadata"`
			Spec       map[string]any `json:"spec"`
		}{}); err != nil {
			t.Errorf("%s: %v", file, err)
		}
		_, rest, _ := strings.Cut(string(install), step)
		_, rest, _ = strings.Cut(rest, "```yaml\n")
		block, _, ok := strings.Cut(rest, "```")
		if !ok || yaml.Unmarshal([]byte(block), &page) != nil || yaml.Unmarshal(b, &example) != nil {
			t.Fatalf("no YAML after %s in docs/install.md, or in %s", step, file)
		}
		if !reflect.DeepEqual(example, page) {
			t.Errorf("%s differs from docs/install.md:\n%v\n%v", file, example, page)
		}
	}
}
