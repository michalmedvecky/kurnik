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
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// EnvironmentReconciler checks that a ProxmoxEnvironment can be reached with
// its platform token and records what it sees.
type EnvironmentReconciler struct {
	client.Client
}

// Reconcile checks one environment.
func (r *EnvironmentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, req.NamespacedName, &env); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	fail := func(reason string, err error) (ctrl.Result, error) {
		setCond(&env.Status.Conditions, env.Generation, "CredentialsValid", false, reason, err.Error())
		setCond(&env.Status.Conditions, env.Generation, "Ready", false, reason, err.Error())
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.Status().Update(ctx, &env)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return fail("InstallationUnknown", err)
	}
	px, err := platformClient(ctx, r.Client, inst, &env, nil)
	if err != nil {
		return fail("PlatformTokenMissing", err)
	}
	version, cluster, nodes, err := px.Version(ctx)
	if err != nil {
		return fail("ProxmoxUnreachable", fmt.Errorf("calling %s with the platform token: %w", env.Spec.Endpoint.URLs[0], err))
	}
	env.Status.ProxmoxVersion = version
	env.Status.ProxmoxCluster = cluster
	env.Status.Nodes = nodes
	offline := true // until Proxmox says otherwise
	if res, err := px.Resources(ctx); err == nil {
		offline = slices.ContainsFunc(res.Nodes, func(n proxmox.NodeResource) bool { return !n.Online })
		env.Status.NodeResources = nodeResources(res.Nodes, res.VMs, installationTag(inst.ID), env.Spec.Nodes)
		setCond(&env.Status.Conditions, env.Generation, "NodeResourcesRead", true, "Read", "")
	} else {
		logf.FromContext(ctx).Error(err, "reading node capacity", "environment", env.Name)
		setCond(&env.Status.Conditions, env.Generation, "NodeResourcesRead", false, "ReadFailed",
			fmt.Sprintf("Node capacity could not be read from %s, so status.nodeResources is from an earlier read: %v. "+
				"Check that the platform token may read /cluster/resources.", env.Spec.Endpoint.URLs[0], err))
	}
	if addrs, err := proxmoxAddresses(ctx, px, &env); err == nil {
		// Proxmox does not say the other addresses of a node that is offline.
		if offline {
			addrs = append(addrs, env.Status.HostAddresses...)
			slices.Sort(addrs)
			addrs = slices.Compact(addrs)
		}
		env.Status.HostAddresses = addrs
		setCond(&env.Status.Conditions, env.Generation, ConditionHostAddressesRead, true, "Read", "")
	} else {
		setCond(&env.Status.Conditions, env.Generation, ConditionHostAddressesRead, false, "ReadFailed",
			fmt.Sprintf("The addresses of the Proxmox hosts could not be read, so status.hostAddresses is from an earlier "+
				"read: %v. Webhooks for alerts may not reach these addresses, so without any the operator sends no alerts "+
				"to webhooks. Check that the platform token may read /cluster/status and the nodes' network.", err))
	}
	checkFirewall(ctx, px, &env)
	checkPackages(ctx, px, &env, nodes)
	setCond(&env.Status.Conditions, env.Generation, "CredentialsValid", true, "Valid", "")
	setCond(&env.Status.Conditions, env.Generation, "Ready", true, "Ready", "")
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, r.Status().Update(ctx, &env)
}

// ConditionHostAddressesRead says whether status.hostAddresses is current.
const ConditionHostAddressesRead = "HostAddressesRead"

// ConditionFirewallOn says whether Proxmox enforces the VM firewall rules
// that keep tenants apart (decision 0023).
const ConditionFirewallOn = "FirewallOn"

// ConditionIsolated on a Tenant says whether its firewall rules keep other
// tenants out.
const ConditionIsolated = "Isolated"

func checkFirewall(ctx context.Context, px *proxmox.Client, env *kurnikv1.ProxmoxEnvironment) {
	var opts struct {
		Enable int `json:"enable"`
	}
	if err := px.Get(ctx, "/cluster/firewall/options", nil, &opts); err != nil {
		setCond(&env.Status.Conditions, env.Generation, ConditionFirewallOn, false, "ReadFailed",
			fmt.Sprintf("The datacenter firewall options could not be read: %v. Check that the platform token "+
				"may read /cluster/firewall/options (Sys.Audit on /).", err))
		return
	}
	if opts.Enable != 1 {
		setCond(&env.Status.Conditions, env.Generation, ConditionFirewallOn, false, "DatacenterFirewallOff",
			"The datacenter firewall is off, so Proxmox does not apply the rules that keep tenants apart: "+
				"every tenant reaches every other. Turn it on in Datacenter, Firewall, Options "+
				"(check its input policy first).")
		return
	}
	setCond(&env.Status.Conditions, env.Generation, ConditionFirewallOn, true, "On", "")
}

// ConditionPackagesSupported says whether every node runs Proxmox packages
// recent enough for kurnik's delegated platform role (decision 0030). It
// does not yet stop the environment from being Ready: with an
// Administrator platform token the older packages still work.
const ConditionPackagesSupported = "PackagesSupported"

func checkPackages(ctx context.Context, px *proxmox.Client, env *kurnikv1.ProxmoxEnvironment, nodes []string) {
	byNode := map[string]map[string]string{}
	var unread []string
	for _, n := range nodes {
		v, err := px.PackageVersions(ctx, n)
		if err != nil {
			// An offline node must not hide what the others report.
			logf.FromContext(ctx).Info("reading package versions", "node", n, "error", err.Error())
			unread = append(unread, n)
			continue
		}
		byNode[n] = v
	}
	var msg []string
	if old := proxmox.TooOld(byNode); len(old) > 0 {
		msg = append(msg, "These Proxmox packages are older than kurnik's narrow platform role needs: "+
			strings.Join(old, "; ")+". Update the nodes (apt full-upgrade) before replacing the Administrator "+
			"platform token.")
	}
	if len(unread) > 0 {
		msg = append(msg, "The package versions of node(s) "+strings.Join(unread, ", ")+" could not be read; "+
			"check that they are online and that the platform token has Sys.Audit on /nodes.")
	}
	switch {
	case len(msg) == 0:
		setCond(&env.Status.Conditions, env.Generation, ConditionPackagesSupported, true, "Supported", "")
	case len(byNode) > 0 && len(proxmox.TooOld(byNode)) > 0:
		setCond(&env.Status.Conditions, env.Generation, ConditionPackagesSupported, false, "TooOld", strings.Join(msg, " "))
	default:
		setCond(&env.Status.Conditions, env.Generation, ConditionPackagesSupported, false, "ReadFailed", strings.Join(msg, " "))
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *EnvironmentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&kurnikv1.ProxmoxEnvironment{}).Named("environment").Complete(r)
}
