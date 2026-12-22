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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Hosted control planes (proposal 0003, decision 0037): Kamaji and its
// Cluster API provider in the management cluster, and ports of this host at
// which tenant networks reach the hosted API servers.
const (
	kamajiNS       = "kamaji-system"
	kamajiProvider = "kamaji:v0.22.0"
	// hostedFirstPort is the first of the published node ports, two per
	// cluster: API server and Konnectivity. Kubernetes gives nobody a node
	// port below 30086 by itself, so these stay free for hosted clusters.
	hostedFirstPort = 30000
	hostedClusters  = 20
)

// kindConfig is the kind configuration of the management cluster. It
// publishes the monitoring gateway's port on this host, so tenant networks
// reach it at the host's address, and with hosted the ports of hosted
// clusters.
func kindConfig(hosted bool) []byte {
	var b bytes.Buffer
	b.WriteString("kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n" +
		"- role: control-plane\n  extraPortMappings:\n")
	publish := func(port int) {
		fmt.Fprintf(&b, "  - containerPort: %d\n    hostPort: %d\n    listenAddress: 0.0.0.0\n    protocol: TCP\n",
			port, port)
	}
	publish(gatewayNodePort)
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
	out, err := output("docker", "inspect", "--format", "{{json .HostConfig.PortBindings}}", k.node())
	if err != nil {
		return false, fmt.Errorf("cannot inspect the node container %s: %w", k.node(), err)
	}
	return hostedPortsIn(out)
}

// hostedPortsIn reads docker's port bindings (JSON).
func hostedPortsIn(bindings string) (bool, error) {
	var ports map[string]any
	if err := json.Unmarshal([]byte(bindings), &ports); err != nil {
		return false, fmt.Errorf("port bindings %q: %w", bindings, err)
	}
	for i := range 2 * hostedClusters {
		if _, ok := ports[strconv.Itoa(hostedFirstPort+i)+"/tcp"]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// hostedInstalled is true when an earlier run installed Kamaji.
func hostedInstalled(ctx string) bool {
	_, err := output("kubectl", flagContext, ctx, "-n", kamajiNS, "get", "deploy", "kamaji")
	return err == nil
}

// checkHostedPorts refuses hosted control planes in a kind cluster made
// without their ports: kind cannot add ports later.
func checkHostedPorts(kindName string) error {
	ok, err := kindCluster(kindName).publishesHosted()
	if err != nil || ok {
		return err
	}
	return fmt.Errorf("the kind cluster %q was made without the ports of hosted clusters (%d to %d), and kind cannot "+
		"add them later. Make it again from a backup (docs/backup.md): kurnik backup, delete the kind cluster, then "+
		"kurnik restore --hosted, and run this again", kindName, hostedFirstPort, hostedFirstPort+2*hostedClusters-1)
}

// prepareHosted turns hosted on where an earlier run did, and checks that
// the kind cluster has the ports.
func (o *initOptions) prepareHosted(ctx string) error {
	o.hosted = o.hosted || hostedInstalled(ctx)
	if !o.hosted {
		return nil
	}
	return checkHostedPorts(o.kindName)
}

// installHosted installs or updates Kamaji and its Cluster API provider from
// the manifests in dir.
func installHosted(ctx, dir string, kubectl func(...string) error) error {
	step("Hosted control planes (Kamaji)")
	if _, err := output("kubectl", flagContext, ctx, "-n", kamajiNS, "get", "deploy",
		"capi-kamaji-controller-manager"); err != nil {
		cmd := exec.Command("clusterctl", "init", "--kubeconfig-context", ctx, "--control-plane", kamajiProvider,
			"--wait-providers")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("clusterctl init of the Kamaji provider: %w", err)
		}
	}
	if err := kubectlUntilWebhooksAnswer(ctx, "apply", "--server-side", "-n", kamajiNS, "-f",
		filepath.Join(dir, "config", "hosted", "kamaji.yaml")); err != nil {
		return err
	}
	return kubectl("-n", kamajiNS, "rollout", "status", "deploy/kamaji", "--timeout=5m")
}
