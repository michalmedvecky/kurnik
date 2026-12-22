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
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// cmdCluster is this command and what kubectl calls a Cluster.
const cmdCluster = "cluster"

const clusterUsage = `Usage: kurnik cluster restore NAME --tenant TENANT --snapshot SNAPSHOT [options]

Takes a tenant cluster back to a snapshot of its etcd. It shows what is lost,
asks for a confirmation and follows the restore; stopping this command does
not stop the restore. It needs kubectl and the rights of the cluster's owner.

List the snapshots with: kubectl get etcdsnapshots -n tenant-TENANT
`

// clusterRestore is one run of kurnik cluster restore.
type clusterRestore struct {
	name, namespace, snapshot string
	yes, wait                 bool

	// kubectl returns what kubectl prints, errors included.
	kubectl func(args ...string) (string, error)
	in      io.Reader
	out     io.Writer
	poll    time.Duration
}

func runCluster(args []string) error {
	if len(args) == 0 || args[0] != "restore" {
		return errors.New("kurnik cluster has one command, restore; kurnik cluster restore -h says how to use it")
	}
	r := clusterRestore{in: os.Stdin, out: os.Stdout, poll: 5 * time.Second}
	var tenant, context, kubeconfig string
	flags := flag.NewFlagSet("cluster restore", flag.ContinueOnError)
	flags.StringVar(&tenant, "tenant", "", "the cluster's tenant (required)")
	flags.StringVar(&r.snapshot, "snapshot", "", "name of the EtcdSnapshot to go back to (required)")
	flags.BoolVar(&r.yes, "yes", false, "do not ask for the cluster's name")
	flags.BoolVar(&r.wait, "wait", true, "follow the restore until its end")
	flags.StringVar(&context, "context", "",
		"context of the management cluster in your kubeconfig (default: the current one)")
	flags.StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig to use (default: as kubectl)")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), clusterUsage+"\n")
		flags.PrintDefaults()
	}
	args = args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		r.name, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if r.name == "" && flags.NArg() == 1 {
		r.name = flags.Arg(0)
	} else if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if r.name == "" || tenant == "" {
		return errors.New("the cluster's name and --tenant are needed; kurnik cluster restore -h says more")
	}
	r.namespace = controller.TenantNamespace(tenant)
	if r.snapshot == "" {
		return fmt.Errorf("--snapshot is needed; kubectl get etcdsnapshots -n %s lists them", r.namespace)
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
	r.kubectl = func(args ...string) (string, error) {
		out, err := exec.Command("kubectl", append(slices.Clip(global), args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	return r.run()
}

// clusterState is what the command needs of a Cluster.
type clusterState struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Status struct {
		Conditions []metav1.Condition `json:"conditions"`
	} `json:"status"`
}

func (r clusterRestore) read() (annotations map[string]string, restore metav1.Condition, err error) {
	out, err := r.kubectl("-n", r.namespace, "get", cmdCluster, r.name, "-o", "json")
	if err != nil {
		return nil, restore, errors.New(out)
	}
	var s clusterState
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		return nil, restore, fmt.Errorf("kubectl's answer cannot be read: %w", err)
	}
	for _, c := range s.Status.Conditions {
		if c.Type == controller.ConditionEtcdRestore {
			restore = c
		}
	}
	return s.Metadata.Annotations, restore, nil
}

func (r clusterRestore) annotate(args ...string) (string, error) {
	return r.kubectl(append([]string{"-n", r.namespace, "annotate", cmdCluster, r.name, "--overwrite"}, args...)...)
}

func (r clusterRestore) run() error {
	annotations, _, err := r.read()
	if err != nil {
		return err
	}
	// Once it cannot be cancelled, another restore may take its place.
	var now controller.EtcdRestore
	if state, running := annotations[controller.AnnotationEtcdRestore]; running &&
		(json.Unmarshal([]byte(state), &now) != nil || now.Cancellable()) {
		return fmt.Errorf("cluster %s is being restored already; its condition %s says how far it is",
			r.name, controller.ConditionEtcdRestore)
	}
	const snapshot, confirm = controller.AnnotationRestoreSnapshot, controller.AnnotationRestoreConfirm
	if annotations[snapshot] != "" || annotations[confirm] != "" {
		// Left from the last restore. A restore starts only when they change.
		if out, err := r.annotate(snapshot+"-", confirm+"-"); err != nil {
			return errors.New(out)
		}
	}
	// Without the confirmation kurnik's webhook refuses and says what is lost.
	out, err := r.annotate(snapshot+"="+r.snapshot, "--dry-run=server")
	if err == nil {
		return errors.New("this management cluster does not check restores; is its kurnik older than this command?")
	}
	_, why, _ := strings.Cut(out, "denied the request: ")
	loss, _, asked := strings.Cut(why, " To confirm, set annotation")
	if !asked {
		if why == "" {
			why = out
		}
		return errors.New(why)
	}
	_, loss, _ = strings.Cut(loss, "] ")
	_, _ = fmt.Fprintln(r.out, strings.ReplaceAll(loss, ". ", ".\n"))
	if !r.yes {
		_, _ = fmt.Fprintf(r.out, "\nType the cluster's name to restore it: ")
		line, _ := bufio.NewReader(r.in).ReadString('\n')
		if strings.TrimSpace(line) != r.name {
			return errors.New("not confirmed; nothing was changed")
		}
	}
	if out, err := r.annotate(snapshot+"="+r.snapshot, confirm+"="+r.snapshot); err != nil {
		return errors.New(out)
	}
	_, _ = fmt.Fprintf(r.out, "\nThe restore has begun. It goes on without this command. "+
		"To cancel it before the old control plane is removed:\n"+
		"  kubectl annotate cluster %s -n %s %s-\n\n", r.name, r.namespace, snapshot)
	if !r.wait {
		return nil
	}
	return r.follow()
}

// follow prints what the restore's condition says until the restore is over.
func (r clusterRestore) follow() error {
	last := ""
	for failures := 0; ; time.Sleep(r.poll) {
		annotations, cond, err := r.read()
		if err != nil {
			if failures++; failures > 10 {
				return fmt.Errorf("the restore goes on, but its state cannot be read: %w", err)
			}
			continue
		}
		failures = 0
		_, running := annotations[controller.AnnotationEtcdRestore]
		if running && cond.Status == metav1.ConditionUnknown && cond.Message != last {
			last = cond.Message
			_, _ = fmt.Fprintf(r.out, "%s  %s\n", time.Now().Format("15:04:05"), last)
		}
		if running {
			continue
		}
		if cond.Status != metav1.ConditionTrue {
			return errors.New(cond.Message)
		}
		_, _ = fmt.Fprintf(r.out, "\n%s\n", cond.Message)
		return nil
	}
}
