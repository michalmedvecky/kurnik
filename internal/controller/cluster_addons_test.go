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

package controller

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func tokenSecret() *corev1.Secret {
	return &corev1.Secret{Data: map[string][]byte{
		"url": []byte("https://pve.example.com:8006/"), "token": []byte("kurnik-abcde-t@pve!csi"),
		"secret": []byte("s"), "insecure": []byte("true"),
	}}
}

func TestCloudConfig(t *testing.T) {
	b, err := cloudConfig("csi", tokenSecret(), "lab", 7390)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Features map[string]any   `json:"features"`
		Clusters []map[string]any `json:"clusters"`
	}
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Features["provider"] != "capmox" || got.Features["controllerVmID"] != float64(7390) {
		t.Errorf("features = %v", got.Features)
	}
	c := got.Clusters[0]
	if c["url"] != "https://pve.example.com:8006/api2/json" || c["region"] != "lab" || c["insecure"] != true || c["token_id"] != "kurnik-abcde-t@pve!csi" {
		t.Errorf("cluster = %v", c)
	}
	if _, err := cloudConfig("csi", tokenSecret(), "lab", 0); err == nil {
		t.Error("csi config without controller VMID was accepted")
	}
	b, _ = cloudConfig("ccm", tokenSecret(), "lab", 0)
	if strings.Contains(string(b), "controllerVmID") {
		t.Error("ccm config carries a controller VMID")
	}
}

func TestControllerPodsUseClusterKubeconfig(t *testing.T) {
	for _, comp := range []string{"ccm", "csi"} {
		spec := controllerPod(comp, "web")
		if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
			t.Errorf("%s: the management cluster's service account token is mounted", comp)
		}
		if spec.Volumes[0].Secret.SecretName != "web-kubeconfig" || spec.Volumes[1].Secret.SecretName != "web-proxmox-"+comp {
			t.Errorf("%s: volumes = %+v", comp, spec.Volumes)
		}
		for _, c := range spec.Containers {
			if !strings.Contains(strings.Join(c.Args, " "), "kubeconfig=/etc/kubernetes/kubeconfig") {
				t.Errorf("%s/%s does not talk to the tenant cluster: %v", comp, c.Name, c.Args)
			}
		}
	}
}

func TestKubeconfigToCluster(t *testing.T) {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "web-kubeconfig",
		Labels: map[string]string{"cluster.x-k8s.io/cluster-name": "web"}}}
	if r := kubeconfigToCluster(t.Context(), s); len(r) != 1 || r[0].Name != "web" {
		t.Errorf("got %v", r)
	}
	s.Name = "proxmox-capmox"
	if r := kubeconfigToCluster(t.Context(), s); len(r) != 0 {
		t.Errorf("got %v", r)
	}
}
