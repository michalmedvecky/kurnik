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
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/semver"

	kurnik "github.com/michalmedvecky/kurnik"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// docs/compatibility.md is written by hand; it must name what is installed.
func TestCompatibilityPage(t *testing.T) {
	b, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	names := func(row, version string) {
		t.Helper()
		_, rest, ok := strings.Cut(page, "\n| "+row)
		line, _, _ := strings.Cut(rest, "\n")
		if !ok || !strings.Contains(line, version) {
			t.Errorf("docs/compatibility.md: the row %q does not name %s", row, version)
		}
	}
	find := func(row, file, pattern string) {
		t.Helper()
		b, err := fs.ReadFile(kurnik.Manifests, file)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s has no %s", file, pattern)
		}
		for v := range strings.SplitSeq(string(m[1]), ",") {
			names(row, v)
		}
	}
	for _, class := range []string{"standard", "hosted"} {
		files, err := fs.Glob(kurnik.Manifests, "classes/"+class+"/*.yaml")
		if err != nil || len(files) == 0 {
			t.Fatalf("no classes: %v", err)
		}
		release := func(f string) string {
			return strings.TrimSuffix(f[strings.LastIndex(f, "-v")+1:], ".yaml")
		}
		newest := slices.MaxFunc(files, func(a, b string) int { return semver.Compare(release(a), release(b)) })
		name := class + "-" + release(newest)
		names("| Newest classes", "`"+name+"`")
		addons := "addons/" + name + "/addons.yaml"
		find("Kubernetes", newest, `kurnik.run/kubernetes-versions: "?([^"\n]+)`)
		find("Cilium", addons, `chartName: cilium\n +version: (\S+)`)
		find("MetalLB", addons, `chartName: metallb\n +version: (\S+)`)
		find("Proxmox CSI plugin", addons, `chartName: proxmox-csi-plugin\n.*\n +version: (\S+)`)
		find("Prometheus agent", addons, `image: (?:docker.io/)?prom/prometheus:([^@\s]+)`)
	}
	for row, image := range map[string]string{
		"Proxmox cloud controller": controller.ImageCCM,
		"Proxmox CSI plugin":       controller.ImageCSI,
		"Cluster autoscaler":       controller.ImageAutoscaler,
	} {
		tagged, _, _ := strings.Cut(image, "@") // the page names versions, not digests
		names(row, tagged[strings.LastIndex(tagged, ":")+1:])
	}
	rows := map[string]string{"cluster-api": "Cluster API", "kubeadm": "Cluster API", "proxmox": "Proxmox provider",
		"in-cluster": "IPAM provider", "helm": "Helm add-on provider"}
	for _, p := range providers {
		if name, v, ok := strings.Cut(p, ":"); ok {
			names(rows[name], v)
		}
	}
	names("Kamaji", kamajiProvider)
	find("Kamaji", "config/hosted/kamaji.yaml", `image: clastix/kamaji:([^@\s]+)`)
	find("Grafana Mimir", "config/monitoring/mimir-deployment.yaml", `image: grafana/mimir:([^@\s]+)`)
	find("SeaweedFS", "config/monitoring/object-store/seaweedfs.yaml", `image: chrislusf/seaweedfs:([^@\s]+)`)
}
