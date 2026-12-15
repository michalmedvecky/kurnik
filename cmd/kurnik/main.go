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

// Command kurnik is the installer CLI. This PoC version has one command,
// `kurnik init`, which installs the management stack into a local kind
// cluster. Moving it onto Proxmox (spec section 9) comes later.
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

var version = "dev"

const usage = `kurnik runs Kubernetes clusters on Proxmox VE.

Commands:
  init      Install Cluster API, the Proxmox provider and the tenant operator
            into a local kind cluster and connect it to Proxmox.
  version   Print the version.

Run "kurnik init -h" for the options of init.`
