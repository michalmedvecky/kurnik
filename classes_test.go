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
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/webhook"
)

// TestClassesCarryTheirOffer checks that every ClusterClass carries what the
// console and the version check read (console contract C5).
func TestClassesCarryTheirOffer(t *testing.T) {
	found := 0
	err := fs.WalkDir(Manifests, "classes", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".yaml" {
			return err
		}
		f, err := Manifests.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("%s: %v", p, err)
				}
				break
			}
			if u.GetKind() != "ClusterClass" {
				continue
			}
			found++
			l, a := u.GetLabels(), u.GetAnnotations()
			family, release := l["kurnik.run/class-family"], l["kurnik.run/release"]
			if release == "" || u.GetName() != family+"-"+release {
				t.Errorf("%s: %s is not named <kurnik.run/class-family>-<kurnik.run/release>", p, u.GetName())
			}
			if !slices.Contains([]string{"standard", "standard-ha", "hosted"}, family) {
				t.Errorf("%s: %s has an unknown kurnik.run/class-family %q", p, u.GetName(), family)
			}
			if len(webhook.OfferedVersions(a)) == 0 {
				t.Errorf("%s: %s offers no kurnik.run/kubernetes-versions", p, u.GetName())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no ClusterClass found under classes/")
	}
}

// TestReleasedClassesUnchanged checks that no released class release or
// add-on set changed (decision 0033): Cluster API refuses changes to the
// templates of an applied class, so kurnik init on an installation would
// stop halfway. A change goes into a new release.
func TestReleasedClassesUnchanged(t *testing.T) {
	list, err := fs.ReadFile(Manifests, "classes/released.sha256")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for line := range strings.SplitSeq(string(list), "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		want, p, ok := strings.Cut(line, "  ")
		if !ok {
			t.Fatalf("classes/released.sha256: bad line %q", line)
		}
		listed[p] = true
		b, err := fs.ReadFile(Manifests, p)
		if err != nil {
			t.Errorf("%s is released but missing: %v", p, err)
			continue
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != want {
			t.Errorf("%s is released and must not change; put the change into a new class release "+
				"(classes/README.md)", p)
		}
	}
	// Every class release and add-on set is listed once it exists, so a
	// release cannot reach an installation without being frozen.
	for _, root := range []string{"classes", "addons"} {
		_ = fs.WalkDir(Manifests, root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && path.Ext(p) == ".yaml" && !listed[p] {
				t.Errorf("%s is not listed in classes/released.sha256", p)
			}
			return err
		})
	}
}

// TestStaticPodsStayAfterInit checks that no command after kubeadm changes a
// static pod's manifest: the kubelet would replace the pod, and with kube-vip
// the API's address goes away meanwhile (issue 274). The releases before
// standard-v0.9.0 did so, and never change.
func TestStaticPodsStayAfterInit(t *testing.T) {
	old := []string{"v0.1.0", "v0.2.0", "v0.3.0", "v0.3.1", "v0.4.0", "v0.5.0", "v0.6.0", "v0.7.0", "v0.8.0"}
	files, err := fs.Glob(Manifests, "classes/*/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, p := range files {
		name := strings.TrimSuffix(path.Base(p), ".yaml")
		if release, ok := strings.CutPrefix(name, "standard-"); ok && slices.Contains(old, release) {
			continue
		}
		f, err := Manifests.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("%s: %v", p, err)
				}
				break
			}
			if u.GetKind() != "KubeadmControlPlaneTemplate" {
				continue
			}
			commands, found, err := unstructured.NestedStringSlice(u.Object,
				"spec", "template", "spec", "kubeadmConfigSpec", "postKubeadmCommands")
			if err != nil || !found {
				t.Errorf("%s: no postKubeadmCommands: %v", name, err)
			}
			checked++
			for _, c := range commands {
				if strings.Contains(c, "/etc/kubernetes/manifests") {
					t.Errorf("%s changes a static pod after kubeadm: %s", name, c)
				}
			}
		}
		_ = f.Close()
	}
	if checked == 0 {
		t.Error("no control plane was checked")
	}
}

// TestAddressHandoverMatchesTheOperator checks that a class whose workers
// wait for the operator before their drain comes with an add-on set that
// keeps leaving nodes from announcing addresses, and that both use the names
// the operator knows: a hook nobody removes would hold a node for ever.
func TestAddressHandoverMatchesTheOperator(t *testing.T) {
	const prefix = "pre-drain.delete.hook.machine.cluster.x-k8s.io/"
	files, err := fs.Glob(Manifests, "classes/*/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range files {
		class, err := fs.ReadFile(Manifests, p)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(path.Base(p), ".yaml")
		addons, err := fs.ReadFile(Manifests, "addons/"+name+"/addons.yaml")
		if err != nil {
			t.Errorf("%s has no add-on set: %v", name, err)
			continue
		}
		hooks := strings.Count(string(class), prefix)
		known := strings.Count(string(class), controller.AnnotationAddressHook+`: ""`)
		if hooks != known {
			t.Errorf("%s has a pre-drain hook the operator does not remove", name)
		}
		if skips := strings.Contains(string(addons), "key: "+controller.LabelNodeLeaving+","); skips != (known > 0) {
			t.Errorf("%s: workers wait for the hand-over: %t, but its announcement policy skips leaving nodes: %t",
				name, known > 0, skips)
		}
		// Without the first, MetalLB gives an address to a node that has just joined.
		if settled := strings.Contains(string(addons), "key: "+controller.LabelNodeSettled+", operator: Exists"); settled !=
			strings.Contains(string(addons), "kind: L2Advertisement") {
			t.Errorf("%s: MetalLB has to announce only from nodes with the label %s", name, controller.LabelNodeSettled)
		}
		found = found || known > 0
	}
	if !found {
		t.Error("no class hands addresses over")
	}
}

// TestMovesKeepTheCharts checks the releases that a class takes running
// clusters from (decision 0038): they exist, and each of their charts is in
// the new add-on set under the same release name and namespace. A renamed one
// would be uninstalled in a running cluster.
func TestMovesKeepTheCharts(t *testing.T) {
	charts := func(release string) map[string]bool {
		t.Helper()
		found := map[string]bool{}
		for _, u := range decodeAll(t, "addons/"+release+"/addons.yaml") {
			if u.GetKind() != "HelmChartProxy" {
				continue
			}
			name, _, _ := unstructured.NestedString(u.Object, "spec", "releaseName")
			ns, _, _ := unstructured.NestedString(u.Object, "spec", "namespace")
			found[ns+"/"+name] = true
		}
		return found
	}
	files, err := fs.Glob(Manifests, "classes/*/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	moves := 0
	for _, p := range files {
		for _, u := range decodeAll(t, p) {
			from := u.GetAnnotations()[webhook.AnnotationMovesFrom]
			if u.GetKind() != "ClusterClass" || from == "" {
				continue
			}
			have := charts(u.GetName())
			for old := range strings.SplitSeq(from, ",") {
				moves++
				for c := range charts(strings.TrimSpace(old)) {
					if !have[c] {
						t.Errorf("%s takes clusters from %s, but has no chart %s", u.GetName(), old, c)
					}
				}
			}
		}
	}
	if moves == 0 {
		t.Error("no class takes running clusters")
	}
}

// TestRestoreHookMatchesTheOperator checks that a class that says its
// clusters' etcd can be restored runs the script of the Secret that the
// operator writes, and lets kubeadm start with what the script leaves.
func TestRestoreHookMatchesTheOperator(t *testing.T) {
	files, err := fs.Glob(Manifests, "classes/*/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range files {
		b, err := fs.ReadFile(Manifests, p)
		if err != nil {
			t.Fatal(err)
		}
		says := strings.Contains(string(b), controller.AnnotationClassRestores+`: "true"`)
		for _, part := range []string{`{{ .builtin.cluster.name }}` + controller.RestoreSecretSuffix + `", key: script }`,
			"value: bash /etc/kurnik-etcd-restore.sh", "ignorePreflightErrors: [DirAvailable--var-lib-etcd]"} {
			if strings.Contains(string(b), part) != says {
				t.Errorf("%s: says that etcd can be restored: %t, but has %q: %t", p, says, part, !says)
			}
		}
		found = found || says
	}
	if !found {
		t.Error("no class can be restored")
	}
}

// The API servers of a hosted cluster reach Services through pods. Without
// this setting, a connection to a new Service can be lost (issue 291).
func TestHostedServicesFromPods(t *testing.T) {
	sets, err := fs.Glob(Manifests, "addons/hosted-*/addons.yaml")
	if err != nil || len(sets) == 0 {
		t.Fatalf("no add-on sets: %v", err)
	}
	// They never change any more.
	old := []string{"v0.1.0", "v0.2.0", "v0.3.0", "v0.4.0", "v0.5.0"}
	checked := 0
	for _, p := range sets {
		if slices.Contains(old, strings.TrimPrefix(path.Base(path.Dir(p)), "hosted-")) {
			continue
		}
		checked++
		found := false
		for _, u := range decodeAll(t, p) {
			if chart, _, _ := unstructured.NestedString(u.Object, "spec", "chartName"); chart == "cilium" {
				values, _, _ := unstructured.NestedString(u.Object, "spec", "valuesTemplate")
				found = strings.Contains(values, "\nsocketLB:\n  hostNamespaceOnly: true\n")
			}
		}
		if !found {
			t.Errorf("%s: Cilium lacks socketLB.hostNamespaceOnly", p)
		}
	}
	if checked == 0 {
		t.Error("no hosted release after v0.5.0")
	}
}

func decodeAll(t *testing.T, p string) (out []*unstructured.Unstructured) {
	t.Helper()
	f, err := Manifests.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out = append(out, u)
	}
}
