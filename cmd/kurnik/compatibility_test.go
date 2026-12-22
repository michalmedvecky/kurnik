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
	var want []string
	find := func(file, pattern string) {
		t.Helper()
		b, err := fs.ReadFile(kurnik.Manifests, file)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s has no %s", file, pattern)
		}
		want = append(want, strings.Split(string(m[1]), ",")...)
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
		want = append(want, "`"+name+"`")
		addons := "addons/" + name + "/addons.yaml"
		find(newest, `kurnik.run/kubernetes-versions: "?([^"\n]+)`)
		find(addons, `chartName: cilium\n +version: (\S+)`)
		find(addons, `chartName: proxmox-csi-plugin\n.*\n +version: (\S+)`)
		find(addons, `image: prom/prometheus:(\S+)`)
	}
	for _, image := range []string{controller.ImageCCM, controller.ImageCSI, controller.ImageAutoscaler} {
		want = append(want, image[strings.LastIndex(image, ":")+1:])
	}
	for _, p := range providers {
		if _, v, ok := strings.Cut(p, ":"); ok {
			want = append(want, v)
		}
	}
	want = append(want, kamajiProvider)
	find("config/hosted/kamaji.yaml", `image: clastix/kamaji:([^@\s]+)`)
	find("config/monitoring/mimir-deployment.yaml", `image: grafana/mimir:(\S+)`)
	find("config/monitoring/object-store/seaweedfs.yaml", `image: chrislusf/seaweedfs:(\S+)`)
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("docs/compatibility.md does not name %s", w)
		}
	}
}
