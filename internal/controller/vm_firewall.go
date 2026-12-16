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
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

var gvkProxmoxMachine = schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha2",
	Kind: "ProxmoxMachine"}

// VMFirewallReconciler puts every tenant VM behind its tenant's security
// group (decision 0023), as soon as CAPMOX has cloned it. A clone of a node
// template starts with the VM firewall on and inbound traffic dropped, so
// the VM is closed until this has run.
type VMFirewallReconciler struct {
	client.Client
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=proxmoxmachines,verbs=get;list;watch

// Reconcile writes the firewall of one ProxmoxMachine's VM.
func (r *VMFirewallReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(gvkProxmoxMachine)
	if err := r.Get(ctx, req.NamespacedName, pm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	vmid, _, _ := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
	node, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode")
	if vmid == 0 || node == "" || !pm.GetDeletionTimestamp().IsZero() {
		// Not cloned yet; CAPMOX updates the object when it is.
		return ctrl.Result{}, nil
	}
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: req.Namespace}, &ns); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	tenantName := ns.Labels[LabelTenant]
	if tenantName == "" {
		return ctrl.Result{}, nil
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return ctrl.Result{}, err
	}
	px, err := platformClient(ctx, r.Client, inst, &env, nil)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Only a VMID of the tenant's own range: a stale object must not put
	// another tenant's VM behind this tenant's group.
	if rng := t.Status.Proxmox.MachineVMIDs; rng == nil || int(vmid) < rng.Start || int(vmid) > rng.End {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"VM %d is outside tenant %s's VMID range %v; kurnik leaves its firewall alone", vmid, t.Name, rng)
		return ctrl.Result{}, nil
	}
	if len(t.Spec.Network.Subnets) == 0 {
		return ctrl.Result{}, nil
	}
	// No source filter yet: in native routing mode pods send from pod
	// addresses, which are the same in every tenant (see the docs).
	v := proxmox.VMFirewall{Node: node, VMID: int(vmid),
		Group: proxmox.TenantPlan{Prefix: inst.Prefix(), Tenant: t.Name}.FirewallGroup()}
	changed, nicFlag, err := px.EnsureVMFirewall(ctx, v)
	if err != nil {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"VM %d stays closed to inbound traffic until its firewall is written: %v. "+
				"If the security group is missing, see the condition NetworkReady of tenant %s.", vmid, err, t.Name)
		return ctrl.Result{}, fmt.Errorf("firewall of VM %d: %w", vmid, err)
	}
	if nicFlag {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFlagMissing",
			"net0 of VM %d lacked the firewall flag, so no rule applied to it; kurnik set it. The Proxmox "+
				"provider should set it: run it with kurnik's patch 0002 and run kurnik init again (PATCHES.md).", vmid)
	}
	if len(changed) > 0 {
		logf.FromContext(ctx).Info("VM firewall written", "vmid", vmid, "group", v.Group, "changed", changed)
		r.Recorder.Eventf(pm, corev1.EventTypeNormal, "FirewallWritten",
			"VM %d is behind security group %s of tenant %s (changed: %v)",
			vmid, v.Group, t.Name, changed)
	}
	// Again later, to put back what someone changed on Proxmox.
	return ctrl.Result{RequeueAfter: 10 * time.Minute}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *VMFirewallReconciler) SetupWithManager(mgr ctrl.Manager) error {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(gvkProxmoxMachine)
	return ctrl.NewControllerManagedBy(mgr).For(pm).Named("vmfirewall").Complete(r)
}
