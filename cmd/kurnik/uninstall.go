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
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"strings"
)

type uninstallOptions struct {
	kindName string
	yes      bool
}

func runUninstall(args []string) error {
	o := uninstallOptions{}
	flags := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	flags.StringVar(&o.kindName, "kind-cluster", "kurnik", "name of the local kind cluster")
	flags.BoolVar(&o.yes, "yes", false, "delete; without it, only show what would be deleted")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik uninstall [--yes] [options]\n\n"+
			"Deletes every cluster and tenant, with their VMs, volumes, pools, users, tokens and\n"+
			"networks on Proxmox, then the management cluster. Node templates stay.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	return o.run()
}

// The commands uninstall runs; tests replace them.
var (
	uninstallRun    = run
	uninstallOutput = output
)

// list returns namespace/name of every object of kind; a kind whose CRD is
// not installed (an interrupted kurnik init) has none.
func (o uninstallOptions) list(ctx, kind string, all bool) ([]string, error) {
	args := []string{flagContext, ctx, "get", kind, "--ignore-not-found",
		"-o", `jsonpath={range .items[*]}{.metadata.namespace}{"/"}{.metadata.name}{"\n"}{end}`}
	if all {
		args = append(args, "-A")
	}
	out, err := uninstallOutput("kubectl", args...)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.Contains(string(ee.Stderr), "doesn't have a resource type") {
			return nil, nil
		}
		return nil, fmt.Errorf("listing %s in %s: %w; check that the cluster answers: kubectl %s %s get nodes",
			kind, ctx, err, flagContext, ctx)
	}
	return strings.Fields(out), nil
}

func (o uninstallOptions) run() error {
	out, err := uninstallOutput("kind", "get", "clusters")
	if err != nil {
		return fmt.Errorf("kind get clusters: %w; is kind installed and Docker running?", err)
	}
	if !containsLine(out, o.kindName) {
		return fmt.Errorf("there is no kind cluster %q; nothing to uninstall", o.kindName)
	}
	ctx := "kind-" + o.kindName
	clusters, err := o.list(ctx, "clusters.cluster.x-k8s.io", true)
	if err != nil {
		return err
	}
	tenants, err := o.list(ctx, "tenants.kurnik.run", false)
	if err != nil {
		return err
	}
	id, _ := uninstallOutput("kubectl", flagContext, ctx, "-n", "kurnik-system", "get", "configmap",
		"kurnik-installation", "--ignore-not-found", "-o", "jsonpath={.data.id}")
	id = strings.TrimSpace(id)
	fmt.Printf("kurnik uninstall deletes, in this order:\n  clusters: %s\n  tenants:  %s\n  the kind cluster %q\n",
		orNone(clusters), orNone(tenants), o.kindName)
	if !o.yes {
		fmt.Println("\nNothing was deleted. Run again with --yes to delete.")
		return nil
	}
	kubectl := func(args ...string) error {
		return uninstallRun("kubectl", append([]string{flagContext, ctx}, args...)...)
	}
	if len(clusters) > 0 {
		step("Deleting the clusters (%d), with their VMs and volumes", len(clusters))
		if err := kubectl("delete", "clusters.cluster.x-k8s.io", "--all", "-A", "--wait=true", "--timeout=30m"); err != nil {
			return fmt.Errorf("%w; see why with: kubectl %s %s describe clusters -A; "+
				"run kurnik uninstall again when they are gone", err, flagContext, ctx)
		}
	}
	if len(tenants) > 0 {
		step("Deleting the tenants (%d), with their Proxmox pools, users, tokens and networks", len(tenants))
		if err := kubectl("delete", "tenants.kurnik.run", "--all", "--wait=true", "--timeout=15m"); err != nil {
			return fmt.Errorf("%w; see why with: kubectl %s %s describe tenants; "+
				"run kurnik uninstall again when they are gone", err, flagContext, ctx)
		}
	}
	step("Deleting the kind cluster %q", o.kindName)
	if err := uninstallRun("kind", "delete", "cluster", "--name", o.kindName); err != nil {
		return err
	}
	fmt.Println("\nkurnik is uninstalled. On Proxmox, the node templates and their pool stay.")
	if id != "" {
		fmt.Printf("So do the installation's roles and groups, kurnik-%s-*: delete them in Datacenter,\n"+
			"Permissions, Roles and Groups if you do not install kurnik again. Its parent pool kurnik-%s\n"+
			"stays too; delete it, and an empty kurnik-%s/volume_owners first, in Datacenter, Permissions, Pools.\n",
			id, id, id)
	}
	return nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	for i, s := range l {
		l[i] = strings.TrimPrefix(s, "/")
	}
	return strings.Join(l, ", ")
}
