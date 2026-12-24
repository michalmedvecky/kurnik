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
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"strings"

	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type uninstallOptions struct {
	kindName  string
	yes       bool
	all       bool
	tokenFile string
}

func runUninstall(args []string) error {
	o := uninstallOptions{}
	flags := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	flags.StringVar(&o.kindName, "kind-cluster", "kurnik", "name of the local kind cluster")
	flags.BoolVar(&o.yes, "yes", false, "delete; without it, only show what would be deleted")
	flags.BoolVar(&o.all, "all", false, "also delete the installation's own objects on Proxmox: "+
		"the platform user, roles, groups, bootstrap storages and pools (needs --token-file)")
	flags.StringVar(&o.tokenFile, "token-file", "", "with --all: file with the Proxmox token kurnik init "+
		"was given, one line user@realm!tokenname=secret")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik uninstall [--yes] [--all --token-file FILE] [options]\n\n"+
			"Deletes every cluster and tenant, with their VMs, volumes, pools, users, tokens and\n"+
			"networks on Proxmox, then the management cluster. With --all, it also deletes what the\n"+
			"installation itself keeps on Proxmox. Node templates and their pool stay.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if o.all && o.tokenFile == "" {
		return errors.New("--all needs --token-file with the Proxmox token kurnik init was given: " +
			"the operator's own token cannot delete its user and roles")
	}
	if o.tokenFile != "" && !o.all {
		return errors.New("--token-file is used only with --all")
	}
	return o.run()
}

// installationCleaner is the part of the Proxmox client that --all uses;
// tests replace it.
type installationCleaner interface {
	ListInstallation(ctx context.Context, prefix string) (proxmox.InstallationObjects, error)
	CheckInstallation(ctx context.Context, o proxmox.InstallationObjects) error
	DeleteInstallation(ctx context.Context, o proxmox.InstallationObjects) error
}

var uninstallProxmox = func(ep imageEnv, tokenID, secret, prefix string) (installationCleaner, error) {
	c, err := proxmox.NewClient(ep.url, tokenID, secret, []byte(ep.ca), ep.insecure, nil)
	if err != nil {
		return nil, err
	}
	// The guard holds the client to this installation's names, as for
	// kurnik init, whose administrator token this is.
	c.Guard = &proxmox.Guard{Prefix: prefix, Install: true}
	return c, nil
}

// proxmoxTarget is one Proxmox endpoint of the installation, and what it
// keeps there.
type proxmoxTarget struct {
	url     string
	cleaner installationCleaner
	objects proxmox.InstallationObjects
}

// proxmoxTargets finds the Proxmox endpoints of the installation's
// environments (one per URL) and lists what the installation keeps on each.
func (o uninstallOptions) proxmoxTargets(ctx context.Context, kctx, id string) ([]proxmoxTarget, error) {
	tokenID, secret, err := readToken(o.tokenFile)
	if err != nil {
		return nil, err
	}
	prefix := "kurnik-" + id + "-"
	if strings.HasPrefix(tokenID, prefix) {
		return nil, fmt.Errorf("%s holds the installation's own token %s, which cannot see or delete all of "+
			"kurnik-%s; give the token kurnik init was given", o.tokenFile, tokenID, id)
	}
	out, err := uninstallOutput("kubectl", flagContext, kctx, "get", "proxmoxenvironments.kurnik.run",
		"--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("listing the environments: %w; check that the cluster answers: kubectl %s %s get nodes",
			err, flagContext, kctx)
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			return nil, fmt.Errorf("reading the environments: %w", err)
		}
	}
	var targets []proxmoxTarget
	seen := map[string]bool{}
	for _, env := range list.Items {
		meta, _ := env["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		ep, err := endpointOf(env, "ProxmoxEnvironment "+name)
		if err != nil {
			return nil, err
		}
		if seen[ep.url] {
			continue
		}
		seen[ep.url] = true
		c, err := uninstallProxmox(ep, tokenID, secret, prefix)
		if err != nil {
			return nil, err
		}
		objs, err := c.ListInstallation(ctx, prefix)
		if err != nil {
			return nil, fmt.Errorf("on Proxmox %s: %w; --token-file needs the token kurnik init was given", ep.url, err)
		}
		targets = append(targets, proxmoxTarget{url: ep.url, cleaner: c, objects: objs})
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("there is no ProxmoxEnvironment in %s, so --all cannot tell which Proxmox to clean; "+
			"delete the kurnik-%s-* objects by hand (see Uninstall in docs/poc-quickstart.md), "+
			"or run kurnik uninstall without --all", kctx, id)
	}
	return targets, nil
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

const retainedVolumes = "retainedvolumes.kurnik.run"

// retainWarnings names the clusters whose users want to keep volumes, or that do
// not say: the operator's own refusal of a deletion that is not carried out.
func (o uninstallOptions) retainWarnings(ctx string, clusters []string) (warnings []string) {
	for _, c := range clusters {
		ns, name, _ := strings.Cut(c, "/")
		_, err := uninstallOutput("kubectl", flagContext, ctx, "-n", ns,
			"delete", "clusters.cluster.x-k8s.io", name, "--dry-run=server")
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			continue
		}
		switch msg := string(ee.Stderr); {
		case strings.Contains(msg, "[RetainedVolumes]"):
			warnings = append(warnings, c+" has volumes with reclaim policy Retain; uninstall deletes them too")
		case strings.Contains(msg, "[VolumesUnknown]"):
			warnings = append(warnings, c+" does not say whether it has volumes with reclaim policy Retain; "+
				"uninstall deletes all")
		}
	}
	return warnings
}

// deleteRetained deletes the volumes retained from deleted clusters, also
// those that the clusters have just left. Tenants wait for them.
func (o uninstallOptions) deleteRetained(ctx string) error {
	retained, err := o.list(ctx, retainedVolumes, true)
	if err != nil || len(retained) == 0 {
		return err
	}
	step("Deleting the volumes retained from deleted clusters (%d)", len(retained))
	if err := uninstallRun("kubectl", flagContext, ctx, "delete", retainedVolumes, "--all", "-A",
		"--wait=true", "--timeout=15m"); err != nil {
		return fmt.Errorf("%w; see why with: kubectl %s %s describe retainedvolumes -A; "+
			"run kurnik uninstall again when they are gone", err, flagContext, ctx)
	}
	return nil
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
	retained, err := o.list(ctx, retainedVolumes, true)
	if err != nil {
		return err
	}
	id, err := uninstallOutput("kubectl", flagContext, ctx, "-n", "kurnik-system", "get", "configmap",
		"kurnik-installation", "--ignore-not-found", "-o", "jsonpath={.data.id}")
	if err != nil && o.all {
		return fmt.Errorf("reading the installation ID: %w; check that the cluster answers: kubectl %s %s get nodes",
			err, flagContext, ctx)
	}
	id = strings.TrimSpace(id)
	var targets []proxmoxTarget
	if o.all {
		if id != "" && !validInstallationID(id) {
			return fmt.Errorf("installation ID %q in ConfigMap kurnik-system/kurnik-installation is not 5 lower-case "+
				"letters and digits; --all deletes only by a valid ID", id)
		}
		if id == "" {
			return fmt.Errorf("there is no installation ID in ConfigMap kurnik-system/kurnik-installation of %s, "+
				"so --all cannot tell which Proxmox objects are this installation's; run kurnik uninstall without --all", ctx)
		}
		if targets, err = o.proxmoxTargets(context.Background(), ctx, id); err != nil {
			return err
		}
	}
	fmt.Printf("kurnik uninstall deletes, in this order:\n  clusters, with all their volumes: %s\n"+
		"  volumes retained from deleted clusters: %s\n  tenants:  %s\n", orNone(clusters), orNone(retained), orNone(tenants))
	for _, w := range o.retainWarnings(ctx, clusters) {
		fmt.Println("    " + w)
	}
	for _, t := range targets {
		fmt.Printf("  on Proxmox %s, every kurnik-%s object (the tenants' own go with the tenants):\n", t.url, id)
		for _, l := range t.objects.List() {
			fmt.Printf("    %s\n", l)
		}
	}
	fmt.Printf("  the kind cluster %q\n", o.kindName)
	if !o.all && id != "" {
		fmt.Printf("\nWithout --all, the installation's own objects kurnik-%s-* stay on Proxmox, and so does its\n"+
			"platform user, whose token keeps working. Only now, while the kind cluster exists, can\n"+
			"kurnik uninstall --all --token-file <the token kurnik init was given> delete them.\n", id)
	}
	if !o.yes {
		fmt.Println("\nNothing was deleted. Run again with --yes to delete.")
		return nil
	}
	kubectl := func(args ...string) error {
		return uninstallRun("kubectl", append([]string{flagContext, ctx}, args...)...)
	}
	if len(clusters) > 0 {
		step("Deleting the clusters (%d), with their VMs and all their volumes", len(clusters))
		// The operator refuses to delete a cluster with volumes that its owner
		// wants to keep. With the annotation they stay as RetainedVolumes,
		// which go next; --yes agreed to that. An operator that does not know
		// the annotation refuses it, and does not need it.
		if err := kubectl("annotate", "clusters.cluster.x-k8s.io", "--all", "-A", "--overwrite",
			controller.AnnotationDeleteRetained+"=true"); err != nil {
			fmt.Printf("  going on without the annotation %s: %v\n", controller.AnnotationDeleteRetained, err)
		}
		if err := kubectl("delete", "clusters.cluster.x-k8s.io", "--all", "-A", "--wait=true", "--timeout=30m"); err != nil {
			return fmt.Errorf("%w; see why with: kubectl %s %s describe clusters -A; "+
				"run kurnik uninstall again when they are gone", err, flagContext, ctx)
		}
	}
	if err := o.deleteRetained(ctx); err != nil {
		return err
	}
	if len(tenants) > 0 {
		step("Deleting the tenants (%d), with their Proxmox pools, users, tokens and networks", len(tenants))
		if err := kubectl("delete", "tenants.kurnik.run", "--all", "--wait=true", "--timeout=15m"); err != nil {
			return fmt.Errorf("%w; see why with: kubectl %s %s describe tenants; "+
				"run kurnik uninstall again when they are gone", err, flagContext, ctx)
		}
	}
	if len(targets) > 0 {
		if err := o.deleteOnProxmox(ctx, id, targets); err != nil {
			return err
		}
	}
	step("Deleting the kind cluster %q", o.kindName)
	if err := uninstallRun("kind", "delete", "cluster", flagName, o.kindName); err != nil {
		return err
	}
	fmt.Println("\nkurnik is uninstalled. On Proxmox, the node templates and their pool stay.")
	switch {
	case o.all:
		fmt.Println("The directories of the bootstrap storages stay on the nodes' disks, empty.")
	case id != "":
		fmt.Printf("So do the installation's own objects, kurnik-%s-*: its platform user, whose token still\n"+
			"works, and roles, groups, bootstrap storages, firewall groups and IP sets, and the parent pool\n"+
			"kurnik-%s. Delete them by hand as Uninstall in docs/poc-quickstart.md says, the user first.\n", id, id)
	}
	return nil
}

// deleteOnProxmox stops the operator, so that it does not put back what it
// keeps, then deletes the installation's own objects on each endpoint.
func (o uninstallOptions) deleteOnProxmox(ctx, id string, targets []proxmoxTarget) error {
	again := fmt.Sprintf("; the operator is stopped, run kurnik uninstall --all again once that is fixed "+
		"(or start it with: kubectl %s %s -n kurnik-system scale deploy/kurnik-controller-manager --replicas=1)",
		flagContext, ctx)
	step("Stopping the operator")
	if err := o.stopOperator(ctx); err != nil {
		return fmt.Errorf("stopping the operator: %w; check that the cluster answers: kubectl %s %s get nodes, "+
			"then run kurnik uninstall --all again", err, flagContext, ctx)
	}
	// List again, the tenants' objects are gone now, and check every
	// endpoint before deleting on any.
	objs := make([]proxmox.InstallationObjects, len(targets))
	for i, t := range targets {
		var err error
		if objs[i], err = t.cleaner.ListInstallation(context.Background(), "kurnik-"+id+"-"); err != nil {
			return fmt.Errorf("on Proxmox %s: %w%s", t.url, err, again)
		}
		if err := t.cleaner.CheckInstallation(context.Background(), objs[i]); err != nil {
			return fmt.Errorf("on Proxmox %s: %w%s", t.url, err, again)
		}
	}
	for i, t := range targets {
		step("Deleting what kurnik-%s keeps on Proxmox %s", id, t.url)
		if err := t.cleaner.DeleteInstallation(context.Background(), objs[i]); err != nil {
			return fmt.Errorf("on Proxmox %s: %w%s", t.url, err, again)
		}
	}
	return nil
}

// stopOperator scales the operator to zero and waits for its pods to go.
func (o uninstallOptions) stopOperator(ctx string) error {
	ns := []string{flagContext, ctx, "-n", "kurnik-system"}
	out, err := uninstallOutput("kubectl", append(ns, "get", "deploy", "kurnik-controller-manager",
		"--ignore-not-found", "-o", "name")...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	scale := append(ns, "scale", "deploy/kurnik-controller-manager", "--replicas=0")
	if err := uninstallRun("kubectl", scale...); err != nil {
		return err
	}
	const selector = "app.kubernetes.io/name=kurnik,control-plane=controller-manager"
	pods, err := uninstallOutput("kubectl", append(ns, "get", "pod", "-l", selector, "-o", "name")...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(pods) == "" {
		return nil
	}
	return uninstallRun("kubectl", append(ns, "wait", "--for=delete", "pod", "-l", selector, "--timeout=3m")...)
}

// imageID is no installation's ID: kurnik-image- is the prefix of kurnik
// image import's uploads.
const imageID = "image"

// validInstallationID is the rule kurnik init makes IDs by.
func validInstallationID(id string) bool {
	if len(id) != 5 || id == imageID {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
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
