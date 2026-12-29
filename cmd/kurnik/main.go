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

// Command kurnik is the installer CLI. `kurnik init` installs the management
// stack into a local kind cluster; moving it onto Proxmox (spec section 9)
// comes later. `kurnik image import` turns a node image into a template.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Println(usage)
		return
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = runInit(os.Args[2:])
	case "image":
		err = runImage(os.Args[2:])
	case "console":
		err = runConsole(os.Args[2:])
	case cmdCluster:
		err = runCluster(os.Args[2:])
	case "class":
		err = runClass(os.Args[2:])
	case "kubeconfig":
		err = runKubeconfig(os.Args[2:])
	case "monitoring":
		err = runMonitoring(os.Args[2:])
	case cmdBackup:
		err = runBackup(os.Args[2:])
	case "restore":
		err = runRestore(os.Args[2:])
	case "setup":
		err = runSetup(os.Args[2:])
	case "uninstall":
		err = runUninstall(os.Args[2:])
	case "version":
		fmt.Println("kurnik", version)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", os.Args[1], usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kurnik:", err)
		os.Exit(1)
	}
}

// Set by the release build (scripts/release.sh).
var (
	version = "dev"
	// capmoxImage is the default of --capmox-image: the Proxmox provider
	// with kurnik's patches. A development build has none.
	capmoxImage = ""
)

const usage = `kurnik runs Kubernetes clusters on Proxmox VE.

Commands:
  init      Install Cluster API, the Proxmox provider and the tenant operator
            into a local kind cluster and connect it to Proxmox.
  image import
            Turn a node image into the Proxmox template that clusters of
            its Kubernetes version clone.
  console   Start the web console in a local container, signed in with
            your kubeconfig.
  console install
            Install the web console in the management cluster, where people
            sign in with your identity provider.
  cluster restore
            Take a tenant cluster back to a snapshot of its etcd.
  class prune
            Remove old cluster class releases that no cluster uses.
  kubeconfig
            Write a kubeconfig for a tenant cluster: sign-in at the identity
            provider, or a short-lived administrator's certificate.
  monitoring
            Install or update managed monitoring (Mimir, its object
            store and the monitoring gateway) in an installation.
  backup    Save the management cluster (etcd snapshot, CA, object
            inventory) in an encrypted archive off this host.
  restore   Make the management cluster again from a backup.
  setup     Serve the appliance's install wizard (HTTPS) until kurnik is
            installed and the administrator token is deleted.
  uninstall Delete every cluster and tenant, their objects on Proxmox and
            the management cluster; with --all, also what the
            installation keeps on Proxmox.
  version   Print the version.

Run "kurnik <command> -h" for the options of a command.`
