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
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
)

func TestKindConfigPorts(t *testing.T) {
	for hosted, want := range map[bool]int{false: 2, true: 2 + 2*hostedClusters} {
		var c struct {
			Nodes []struct {
				ExtraPortMappings []struct{ ContainerPort, HostPort int }
			}
		}
		if err := yaml.Unmarshal(kindConfig(hosted), &c); err != nil {
			t.Fatal(err)
		}
		if len(c.Nodes) != 1 || len(c.Nodes[0].ExtraPortMappings) != want {
			t.Fatalf("hosted %t: %+v, want %d ports", hosted, c, want)
		}
		ports := map[string]any{}
		for _, p := range c.Nodes[0].ExtraPortMappings {
			if p.ContainerPort != p.HostPort {
				t.Errorf("port %d is published as %d", p.ContainerPort, p.HostPort)
			}
			ports[fmt.Sprintf("%d/tcp", p.ContainerPort)] = []any{}
		}
		if _, ok := ports["30444/tcp"]; !ok {
			t.Errorf("hosted %t: the web console's port is not published", hosted)
		}
		if got := hostedPortsIn(ports); got != hosted {
			t.Errorf("hosted %t: ports found %t", hosted, got)
		}
	}
	// Kubernetes hands out node ports by itself from 30086 on.
	if last := hostedFirstPort + 2*hostedClusters - 1; last > 30085 || last >= gatewayNodePort {
		t.Errorf("last hosted port %d can be taken by another Service", last)
	}
}

func TestHostedOrRefuse(t *testing.T) {
	for _, c := range []struct{ asked, published, want, refused bool }{
		{false, false, false, false},
		{false, true, true, false}, // an earlier run asked for it
		{true, true, true, false},
		{true, false, false, true},
	} {
		got, err := hostedOrRefuse("kurnik", c.asked, c.published)
		if got != c.want || (err != nil) != c.refused {
			t.Errorf("%+v: %t, %v", c, got, err)
		}
	}
}

// What kurnik asks of the rendered Kamaji manifests.
func TestKamajiManifests(t *testing.T) {
	b, err := kurnik.Manifests.ReadFile("config/hosted/kamaji.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for doc := range strings.SplitSeq(string(b), "\n---\n") {
		var o struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Image     string
							Args      []string
							Resources struct{ Limits map[string]any }
						}
					}
				}
			}
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, o.Kind)
		if o.Kind != "Deployment" {
			continue
		}
		c := o.Spec.Template.Spec.Containers[0]
		args := strings.Join(c.Args, " ")
		if !strings.Contains(c.Image, "@sha256:") || c.Resources.Limits["memory"] == nil ||
			!strings.Contains(args, "--disable-telemetry") || strings.Contains(args, "--datastore") {
			t.Errorf("Kamaji: image %q, limits %v, arguments %q", c.Image, c.Resources.Limits, args)
		}
	}
	all := strings.Join(kinds, " ")
	if strings.Count(all, "Deployment") != 1 || strings.Contains(all, "StatefulSet") ||
		strings.Count(all, "CustomResourceDefinition") != 3 {
		t.Errorf("kinds %s", all)
	}
}
