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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// removedReleases, in the installation ConfigMap, lists the class releases
// that kurnik class prune removed: kurnik init does not put them back.
const removedReleases = "removedClassReleases"

const keyData = "data"

const classUsage = `Usage: kurnik class prune [options]

Removes old class releases that no cluster uses, with their add-on sets. The
newest release of each family stays. Without --yes it only says what it would
remove. kurnik init does not put a removed release back unless told to with
--all-class-releases.
`

// classReleases are the releases this kurnik brings, by family, oldest first.
func classReleases() (map[string][]string, error) {
	out := map[string][]string{}
	files, err := fs.Glob(kurnik.Manifests, "classes/*/*.yaml")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		family := path.Base(path.Dir(f))
		out[family] = append(out[family], strings.TrimSuffix(path.Base(f), ".yaml"))
	}
	for family, names := range out {
		slices.SortFunc(names, func(a, b string) int {
			return semver.Compare(strings.TrimPrefix(a, family+"-"), strings.TrimPrefix(b, family+"-"))
		})
	}
	return out, nil
}

// usedReleases names a cluster for each release in use, from the list of all
// Clusters. A cluster that moves uses also the releases it comes from.
func usedReleases(clusters string) (map[string]string, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name, Namespace     string
				Labels, Annotations map[string]string
			}
			Spec struct {
				Topology struct{ ClassRef struct{ Name string } }
			}
		}
	}
	if err := json.Unmarshal([]byte(clusters), &list); err != nil {
		return nil, fmt.Errorf("reading the clusters: %w", err)
	}
	used := map[string]string{}
	for _, c := range list.Items {
		names := []string{c.Spec.Topology.ClassRef.Name, c.Metadata.Labels[controller.LabelAddonSet]}
		if a := c.Metadata.Annotations[controller.AnnotationClassMove]; a != "" {
			var m controller.ClassMove
			if err := json.Unmarshal([]byte(a), &m); err != nil {
				return nil, fmt.Errorf("the class move of cluster %s/%s: %w", c.Metadata.Namespace, c.Metadata.Name, err)
			}
			names = append(append(names, m.To), m.From...)
		}
		for _, n := range names {
			if n != "" {
				used[n] = c.Metadata.Namespace + "/" + c.Metadata.Name
			}
		}
	}
	return used, nil
}

type classPrune struct {
	yes     bool
	kubectl func(args ...string) (string, error)
}

func runClass(args []string) error {
	if len(args) == 0 || args[0] != "prune" {
		return errors.New("kurnik class has one command, prune; kurnik class prune -h says how to use it")
	}
	var p classPrune
	var context, kubeconfig string
	flags := flag.NewFlagSet("class prune", flag.ContinueOnError)
	flags.BoolVar(&p.yes, "yes", false, "remove them; without it, only say which")
	flags.StringVar(&context, "context", "",
		"context of the management cluster in your kubeconfig (default: the current one)")
	flags.StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig to use (default: as kubectl)")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), classUsage+"\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if err := needTools("kubectl"); err != nil {
		return err
	}
	var global []string
	if context != "" {
		global = append(global, flagContext, context)
	}
	if kubeconfig != "" {
		global = append(global, "--kubeconfig", kubeconfig)
	}
	p.kubectl = func(args ...string) (string, error) {
		cmd := exec.Command("kubectl", append(slices.Clip(global), args...)...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	return p.run()
}

func (p classPrune) run() error {
	families, err := classReleases()
	if err != nil {
		return err
	}
	present, err := p.kubectl("-n", controller.SystemNamespace, "get", "clusterclasses", "-o",
		"jsonpath={.items[*].metadata.name}")
	if err != nil {
		return fmt.Errorf("reading the cluster classes: %w", err)
	}
	if present == "" {
		return errors.New("there is no cluster class in " + controller.SystemNamespace + "; is this the management cluster?")
	}
	clusters, err := p.kubectl("get", "clusters.cluster.x-k8s.io", "-A", "-o", "json")
	if err != nil {
		return fmt.Errorf("reading the clusters: %w", err)
	}
	used, err := usedReleases(clusters)
	if err != nil {
		return err
	}
	if p.yes {
		if err := p.finish(families, strings.Fields(present)); err != nil {
			return err
		}
	}
	var old []string
	for _, family := range slices.Sorted(maps.Keys(families)) {
		// Only releases that are there count, or the newest one of a newer
		// kurnik, not installed yet, would leave none.
		names := slices.DeleteFunc(families[family], func(n string) bool {
			return !slices.Contains(strings.Fields(present), n)
		})
		for i, n := range names {
			switch by := used[n]; {
			case by != "":
				fmt.Printf("  %s stays: cluster %s uses it\n", n, by)
			case i == len(names)-1:
				fmt.Printf("  %s stays: it is the newest\n", n)
			case !p.yes:
				fmt.Printf("  %s can go\n", n)
				old = append(old, n)
			default:
				old = append(old, n)
			}
		}
	}
	if len(old) == 0 {
		fmt.Println("There is nothing to remove.")
		return nil
	}
	if !p.yes {
		fmt.Println("Nothing is removed yet. Run it again with --yes to remove them.")
		return nil
	}
	return p.remove(old)
}

// removed reads the releases removed before.
func (p classPrune) removed() ([]string, error) {
	names, err := p.kubectl("-n", controller.SystemNamespace, "get", "configmap", "kurnik-installation",
		"-o", "jsonpath={.data."+removedReleases+"}")
	if err != nil {
		return nil, fmt.Errorf("reading the installation ConfigMap: %w", err)
	}
	return strings.Fields(names), nil
}

// finish deletes what an earlier prune that was interrupted has left of a
// release whose class is gone.
func (p classPrune) finish(families map[string][]string, present []string) error {
	removed, err := p.removed()
	if err != nil {
		return err
	}
	for _, names := range families {
		for _, n := range names {
			if !slices.Contains(removed, n) || slices.Contains(present, n) {
				continue
			}
			if err := p.removeParts(n); err != nil {
				return fmt.Errorf("what is left of %s: %w", n, err)
			}
		}
	}
	return nil
}

// remove deletes releases. It records them first: a kurnik init that runs
// after an interrupted prune must not put back half of one.
func (p classPrune) remove(names []string) error {
	removed, err := p.removed()
	if err != nil {
		return err
	}
	record := func() error {
		slices.Sort(removed)
		removed = slices.Compact(removed)
		patch, err := json.Marshal(map[string]any{
			keyData: map[string]string{removedReleases: strings.Join(removed, " ")}})
		if err != nil {
			return err
		}
		if _, err := p.kubectl("-n", controller.SystemNamespace, "patch", "configmap", "kurnik-installation",
			"--type=merge", "-p", string(patch)); err != nil {
			return fmt.Errorf("recording the removed releases: %w", err)
		}
		return nil
	}
	removed = append(removed, names...)
	if err := record(); err != nil {
		return err
	}
	var failed []error
	for _, n := range names {
		// Cluster API refuses to delete a class that a cluster uses, also one
		// made since the list above. So the class goes first, alone.
		if _, err := p.kubectl("-n", controller.SystemNamespace, "delete", "clusterclass", n,
			"--ignore-not-found"); err != nil {
			failed = append(failed, fmt.Errorf("%s stays: %w", n, err))
			removed = slices.DeleteFunc(removed, func(r string) bool { return r == n })
			continue
		}
		if err := p.removeParts(n); err != nil {
			failed = append(failed, fmt.Errorf("%s is not removed whole, run it again: %w", n, err))
			continue
		}
		fmt.Printf("  removed %s\n", n)
	}
	if len(failed) > 0 {
		return errors.Join(append(failed, record())...)
	}
	return nil
}

// removeParts deletes the templates of a release and its add-on set, also the
// copies in the tenants' namespaces.
func (p classPrune) removeParts(release string) error {
	templates, err := templatesOf(release)
	if err != nil {
		return err
	}
	for _, t := range templates {
		if _, err := p.kubectl("-n", controller.SystemNamespace, "delete", t, "--ignore-not-found"); err != nil {
			return err
		}
	}
	// The sources first: the operator copies what is there.
	set := controller.LabelAddonSet + "=" + release
	if _, err := p.kubectl("-n", controller.SystemNamespace, "delete", "helmchartproxies", "-l", set); err != nil {
		return err
	}
	_, err = p.kubectl("delete", "helmchartproxies", "-A", "-l", set)
	return err
}

// templatesOf names the objects of a release's file besides the ClusterClass,
// as kubectl takes them.
func templatesOf(release string) ([]string, error) {
	files, err := fs.Glob(kurnik.Manifests, "classes/*/"+release+".yaml")
	if err != nil || len(files) != 1 {
		return nil, fmt.Errorf("class release %s is not in this kurnik: %v %w", release, files, err)
	}
	b, err := fs.ReadFile(kurnik.Manifests, files[0])
	if err != nil {
		return nil, err
	}
	var out []string
	for doc := range strings.SplitSeq(string(b), "\n---\n") {
		var o struct {
			APIVersion, Kind string
			Metadata         struct{ Name string }
		}
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			return nil, fmt.Errorf("%s: %w", files[0], err)
		}
		if o.Kind == "" || o.Kind == "ClusterClass" {
			continue
		}
		group, version, _ := strings.Cut(o.APIVersion, "/")
		out = append(out, o.Kind+"."+version+"."+group+"/"+o.Metadata.Name)
	}
	return out, nil
}
