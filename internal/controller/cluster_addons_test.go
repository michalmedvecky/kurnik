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
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func tokenSecret() *corev1.Secret {
	return &corev1.Secret{Data: map[string][]byte{
		"url": []byte("https://pve.example.com:8006/"), "token": []byte("kurnik-abcde-t@pve!csi"),
		"secret": []byte("s"), "insecure": []byte("true"),
	}}
}

// A tag can be moved to another image, a digest cannot.
func TestControllerImagesArePinned(t *testing.T) {
	pinned := regexp.MustCompile(`:[^@]+@sha256:[0-9a-f]{64}$`)
	for _, image := range []string{ImageCCM, ImageCSI, ImageAttacher, ImageProvisioner, ImageResizer,
		ImageAutoscaler, ImageHostedEtcd} {
		if !pinned.MatchString(image) {
			t.Errorf("image %s has no digest", image)
		}
	}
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
		spec := controllerPod(comp, "web", guardSpec{Image: "kurnik-operator:test", VMID: 7150, Storages: []string{"san", "nfs"}})
		if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
			t.Errorf("%s: the management cluster's service account token is mounted", comp)
		}
		if spec.Volumes[0].Secret.SecretName != "web-kubeconfig" || spec.Volumes[1].Secret.SecretName != "web-proxmox-"+comp {
			t.Errorf("%s: volumes = %+v", comp, spec.Volumes)
		}
		for _, c := range spec.Containers {
			if c.Name == "volume-guard" {
				continue
			}
			if !strings.Contains(strings.Join(c.Args, " "), "kubeconfig=/etc/kubernetes/kubeconfig") {
				t.Errorf("%s/%s does not talk to the tenant cluster: %v", comp, c.Name, c.Args)
			}
		}
	}
}

// The sidecars reach the CSI controller only through the volume guard,
// which reads Proxmox with the CSI token but changes nothing.
func TestCSIBehindVolumeGuard(t *testing.T) {
	spec := controllerPod("csi", "web", guardSpec{Image: "kurnik-operator:test", VMID: 7150, Storages: []string{"san", "nfs"},
		Tenant: "a", Controllers: kurnikv1.Range{Start: 7150, End: 7159}, Nodes: []string{"pve1"}})
	seen := map[string]bool{}
	for _, c := range spec.Containers {
		seen[c.Name] = true
		args := strings.Join(c.Args, " ")
		mounts := make([]string, 0, len(c.VolumeMounts))
		for _, m := range c.VolumeMounts {
			mounts = append(mounts, m.Name)
		}
		has := func(n string) bool { return slices.Contains(mounts, n) }
		switch c.Name {
		case "csi-controller":
			if !strings.Contains(args, "--csi-address=unix:///plugin/csi.sock") || !has("plugin-dir") || has("socket-dir") || has("guard-token") {
				t.Errorf("CSI controller: args %s, mounts %v", args, mounts)
			}
		case "volume-guard":
			if c.Image != "kurnik-operator:test" || !has("plugin-dir") || !has("socket-dir") || !has("guard-token") ||
				!has("cloud-config") || len(mounts) != 4 || !strings.Contains(args, "--controller-vmid=7150") ||
				!strings.Contains(args, "--storages=san,nfs") || !strings.Contains(args, "--controller-vmids=7150-7159") ||
				!strings.Contains(args, "--tenant=a") || !strings.Contains(args, "--nodes=pve1") {
				t.Errorf("volume guard: image %s, args %s, mounts %v", c.Image, args, mounts)
			}
		default:
			if has("plugin-dir") || has("cloud-config") || has("guard-token") || !has("socket-dir") || !strings.Contains(args, "--csi-address=unix:///csi/csi.sock") {
				t.Errorf("%s reaches the CSI controller past the guard: args %s, mounts %v", c.Name, args, mounts)
			}
		}
	}
	if spec.ServiceAccountName != "kurnik-volume-guard" || *spec.AutomountServiceAccountToken {
		t.Errorf("service account %q, automount %v", spec.ServiceAccountName, *spec.AutomountServiceAccountToken)
	}
	if !seen["volume-guard"] || !seen["csi-controller"] {
		t.Errorf("containers: %v", seen)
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

// The containers with the Proxmox token, and only they, get the CA.
func TestTrustProxmoxCA(t *testing.T) {
	for comp, want := range map[string][]string{"ccm": {"cloud-controller-manager"}, "csi": {"csi-controller", "volume-guard"}} {
		spec := controllerPod(comp, "web", guardSpec{Image: "kurnik-operator:test", VMID: 7150})
		trustProxmoxCA(&spec)
		var got []string
		for _, c := range spec.Containers {
			if slices.Contains(c.Env, corev1.EnvVar{Name: "SSL_CERT_FILE", Value: "/etc/proxmox/root_ca.pem"}) &&
				slices.Contains(c.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/proxmox"}) {
				got = append(got, c.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: containers with the CA: %v, want %v", comp, got, want)
		}
	}
}
