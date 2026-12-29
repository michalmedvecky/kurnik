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
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Hosted control planes (proposal 0003, decision 0037): Kamaji and its
// Cluster API provider in the management cluster, and ports of this host at
// which tenant networks reach the hosted API servers.
const (
	kamajiNS             = "kamaji-system"
	kamajiProvider       = "v0.22.0"
	kamajiProviderImage  = "docker.io/clastix/cluster-api-control-plane-provider-kamaji"
	kamajiProviderDigest = "sha256:5226f8beb5574d28eb4fa78934ceefee594d36b5583dff0a0ff2d72023a9cea4"
	kamajiProviderDeploy = "deploy/capi-kamaji-controller-manager"
	// hostedFirstPort is the first of the published node ports, two per
	// cluster: API server and Konnectivity. Kubernetes gives nobody a node
	// port below 30086 by itself, so these stay free for hosted clusters.
	hostedFirstPort = controller.HostedFirstPort
	hostedClusters  = controller.HostedClusters
)

// kindConfig is the kind configuration of the management cluster. It
// publishes the monitoring gateway's port on this host, so tenant networks
// reach it at the host's address, the web console's, where nothing answers
// until it is installed, and with hosted the ports of hosted clusters.
func kindConfig(hosted bool) []byte {
	var b bytes.Buffer
	b.WriteString("kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n" +
		"- role: control-plane\n  extraPortMappings:\n")
	publish := func(port int) {
		fmt.Fprintf(&b, "  - containerPort: %d\n    hostPort: %d\n    listenAddress: 0.0.0.0\n    protocol: TCP\n",
			port, port)
	}
	publish(gatewayNodePort)
	publish(consoleNodePort)
	if hosted {
		for i := range 2 * hostedClusters {
			publish(hostedFirstPort + i)
		}
	}
	return b.Bytes()
}

// publishesHosted is true when the kind cluster's node was made with the
// ports of hosted clusters.
func (k kindCluster) publishesHosted() (bool, error) {
	ports, err := k.publishedPorts()
	if err != nil {
		return false, err
	}
	return hostedPortsIn(ports), nil
}

// publishedPorts are the ports of the kind cluster's node that this host
// publishes, by docker's name, such as 30443/tcp.
func (k kindCluster) publishedPorts() (map[string]any, error) {
	out, err := output("docker", "inspect", "--format", "{{json .HostConfig.PortBindings}}", k.node())
	if err != nil {
		return nil, fmt.Errorf("cannot inspect the node container %s: %w", k.node(), err)
	}
	var ports map[string]any
	if err := json.Unmarshal([]byte(out), &ports); err != nil {
		return nil, fmt.Errorf("port bindings %q: %w", out, err)
	}
	return ports, nil
}

// hostedPortsIn tells whether all ports of hosted clusters are published.
func hostedPortsIn(ports map[string]any) bool {
	for i := range 2 * hostedClusters {
		if _, ok := ports[strconv.Itoa(hostedFirstPort+i)+"/tcp"]; !ok {
			return false
		}
	}
	return true
}

// prepareHosted turns hosted on where the kind cluster has the ports: an
// earlier run made it so. Asked for in a kind cluster without them, it
// refuses, because kind cannot add ports later.
func (o *initOptions) prepareHosted() error {
	published, err := kindCluster(o.kindName).publishesHosted()
	if err != nil {
		return err
	}
	o.hosted, err = hostedOrRefuse(o.kindName, o.hosted, published)
	return err
}

func hostedOrRefuse(kindName string, asked, published bool) (bool, error) {
	if asked && !published {
		return false, fmt.Errorf("the kind cluster %q was made without the ports of hosted clusters (%d to %d), and "+
			"kind cannot add them later. Make it again from a backup, as docs/backup.md says under \"Adding hosted "+
			"control planes\", and run this again", kindName, hostedFirstPort, hostedFirstPort+2*hostedClusters-1)
	}
	return published, nil
}

// hostedAddressData adds the address of hosted API servers to the
// installation's settings: the option's, an earlier run's, or the host of the
// monitoring gateway, which is the same host. Certificates name it, so it
// must be an IP address.
func (o initOptions) hostedAddressData(data, prev map[string]string) error {
	if !o.hosted {
		return nil
	}
	a := o.hostedAddress
	if a == "" {
		a = prev[controller.KeyHostedAddress]
	}
	if a == "" && o.monitoring.address != "" {
		a, _, _ = gatewayAddress(o.monitoring.address)
	}
	if ip, err := netip.ParseAddr(a); err != nil || !ip.Is4() {
		return fmt.Errorf("--hosted needs --hosted-address, the IPv4 address of this host that tenant networks reach "+
			"(%q is none)", a)
	}
	data[controller.KeyHostedAddress] = a
	return nil
}

// installHosted installs or updates Kamaji from the manifests in dir, then
// its Cluster API provider. In this order: the provider looks for Kamaji's
// CRDs only when it starts, and without them never watches control planes.
func installHosted(ctx, dir string, kubectl func(...string) error) error {
	step("Hosted control planes (Kamaji)")
	manifests := filepath.Join(dir, "config", "hosted")
	if err := kubectl("apply", "--server-side", "-f", filepath.Join(manifests, "namespace.yaml")); err != nil {
		return err
	}
	if err := kubectlUntilWebhooksAnswer(ctx, "apply", "--server-side", "-n", kamajiNS, "-f",
		filepath.Join(manifests, "kamaji.yaml")); err != nil {
		return err
	}
	if err := kubectl("-n", kamajiNS, "rollout", "status", "deploy/kamaji", "--timeout=5m"); err != nil {
		return err
	}
	image, err := output("kubectl", flagContext, ctx, "-n", kamajiNS, "get", kamajiProviderDeploy,
		"--ignore-not-found", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	if err != nil {
		return fmt.Errorf("cannot look for the Kamaji provider: %w", err)
	}
	image = strings.TrimSpace(image)
	if image == "" {
		cmd := exec.Command("clusterctl", "init", "--kubeconfig-context", ctx, "--control-plane",
			"kamaji:"+kamajiProvider, "--wait-providers")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("clusterctl init of the Kamaji provider: %w", err)
		}
	} else if !strings.HasPrefix(image+"@", kamajiProviderImage+":"+kamajiProvider+"@") {
		return fmt.Errorf("the installed Kamaji provider runs %s, this kurnik needs %s; run "+
			"clusterctl upgrade apply --kubeconfig-context %s --control-plane %s/kamaji:%s, then this again",
			image, kamajiProvider, ctx, kamajiNS, kamajiProvider)
	}
	// clusterctl installs the image by tag; the digest pins it.
	if err := kubectl("-n", kamajiNS, "set", "image", kamajiProviderDeploy,
		"*="+kamajiProviderImage+":"+kamajiProvider+"@"+kamajiProviderDigest); err != nil {
		return err
	}
	return kubectl("-n", kamajiNS, "rollout", "status", kamajiProviderDeploy, "--timeout=5m")
}
