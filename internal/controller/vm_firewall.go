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
	"regexp"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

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
	// Firewall returns the Proxmox client that writes the firewall; nil
	// means the platform client of env (tests replace it).
	Firewall func(ctx context.Context, inst Installation, env *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error)
}

// VMFirewallAPI is the part of the Proxmox client the reconciler uses.
type VMFirewallAPI interface {
	EnsureVMFirewall(ctx context.Context, v proxmox.VMFirewall) (changed []string, nicFlag bool, err error)
}

func (r *VMFirewallReconciler) firewall(ctx context.Context, inst Installation, env *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error) {
	if r.Firewall != nil {
		return r.Firewall(ctx, inst, env)
	}
	return platformClient(ctx, r.Client, inst, env, nil)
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
	native, err := r.nativeRouting(ctx, pm)
	if err != nil {
		return ctrl.Result{}, err
	}
	px, err := r.firewall(ctx, inst, &env)
	if err != nil {
		return ctrl.Result{}, err
	}
	nics, bad := machineNICs(pm, t.Status.Proxmox.Vnet)
	if bad != "" {
		// A fresh clone stays without a device and closed; on a VM that
		// has one, kurnik keeps its hands off until the machine is fixed.
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"kurnik writes neither the network devices nor the firewall of VM %d: %s", vmid, bad)
		return ctrl.Result{RequeueAfter: 10 * time.Minute}, nil
	}
	v := proxmox.VMFirewall{Node: node, VMID: int(vmid), NICs: nics,
		Group: proxmox.TenantPlan{Prefix: inst.Prefix(), Tenant: t.Name}.FirewallGroup()}
	if !native {
		// In a tunnel every packet leaves with the node's address, so the VM
		// may send from its tenant's subnet only (decision 0026). In native
		// routing pods send from pod addresses, the same in every tenant,
		// and no filter can tell them apart.
		v.Sources = []string{t.Spec.Network.Subnets[0].CIDR}
	}
	changed, nicFlag, err := px.EnsureVMFirewall(ctx, v)
	if err != nil && strings.Contains(err.Error(), "is locked") {
		// The clone still holds the VM's lock: come back soon, without
		// the growing back-off of an error.
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	if err != nil {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"VM %d stays closed to inbound traffic until its firewall is written: %v. "+
				"If the security group is missing, see the condition NetworkReady of tenant %s.", vmid, err, t.Name)
		return ctrl.Result{}, fmt.Errorf("firewall of VM %d: %w", vmid, err)
	}
	if nicFlag {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFlagMissing",
			"net0 of VM %d lacked the firewall flag, so no rule applied to it; kurnik set it. The machine "+
				"names no network device; the class should name net0 on the tenant's bridge.", vmid)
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

// reCAPMOXBridge is what CAPMOX reads as a bridge name (extractNetworkBridge):
// a device on a bridge it cannot read never compares equal, and CAPMOX
// would try to write it for ever.
var reCAPMOXBridge = regexp.MustCompile(`^\w+$`)

// machineNICs returns the network devices the ProxmoxMachine asks for. The
// platform writes them, since the CAPMOX token may not (it lacks
// VM.Config.Network, which would also let it switch off the VM's firewall;
// decision 0032). A machine has one device, net0, on the tenant's own
// bridge, with the firewall on; bad says why a machine does not.
func machineNICs(pm *unstructured.Unstructured, bridge string) (nics []proxmox.NIC, bad string) {
	devs, _, _ := unstructured.NestedSlice(pm.Object, "spec", "network", "networkDevices")
	for _, d := range devs {
		m, _ := d.(map[string]any)
		n := proxmox.NIC{}
		n.Name, _ = m["name"].(string)
		if n.Name == "" {
			n.Name = "net0"
		}
		n.Model, _ = m["model"].(string)
		n.Bridge, _ = m["bridge"].(string)
		switch fw, set := m["firewall"].(bool); {
		case n.Name != "net0":
			// The IP filter covers net0 only (ipfilter-net0).
			return nil, fmt.Sprintf("device %s: a machine has one network device, net0", n.Name)
		case n.Bridge == "" || n.Bridge != bridge:
			return nil, fmt.Sprintf("device %s asks for bridge %q, and the tenant's bridge is %q", n.Name, n.Bridge, bridge)
		case !reCAPMOXBridge.MatchString(n.Bridge):
			return nil, fmt.Sprintf("bridge %q has a character the Proxmox provider cannot read in a device; "+
				"give the tenant a bridge named with letters, digits and _ only", n.Bridge)
		case set && !fw:
			return nil, fmt.Sprintf("device %s asks for the firewall off; tenant isolation needs it on", n.Name)
		}
		for key, dst := range map[string]**int{"mtu": &n.MTU, "vlan": &n.VLAN, "queues": &n.Queues} {
			if v, ok, _ := unstructured.NestedInt64(m, key); ok {
				i := int(v)
				*dst = &i
			}
		}
		nics = append(nics, n)
	}
	return nics, ""
}

// nativeRouting reports whether the machine's Cluster sets the variable
// nativeRouting. A machine whose Cluster is gone gets the filter.
func (r *VMFirewallReconciler) nativeRouting(ctx context.Context, pm *unstructured.Unstructured) (bool, error) {
	name := pm.GetLabels()[LabelClusterName]
	if name == "" {
		return false, nil
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, client.ObjectKey{Namespace: pm.GetNamespace(), Name: name}, c); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == VariableNativeRouting {
			b, _ := m["value"].(bool)
			return b, nil
		}
	}
	return false, nil
}

// SetupWithManager sets up the controller with the Manager. A change of a
// Cluster reaches its machines at once, so a switch of routing mode turns
// the filter on or off with it.
func (r *VMFirewallReconciler) SetupWithManager(mgr ctrl.Manager) error {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(gvkProxmoxMachine)
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	return ctrl.NewControllerManagedBy(mgr).For(pm).Named("vmfirewall").
		Watches(c, handler.EnqueueRequestsFromMapFunc(r.machinesOf),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).Complete(r)
}

// machinesOf lists the ProxmoxMachines of a Cluster.
func (r *VMFirewallReconciler) machinesOf(ctx context.Context, c client.Object) []reconcile.Request {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkProxmoxMachine.GroupVersion().WithKind("ProxmoxMachineList"))
	if err := r.List(ctx, l, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		logf.FromContext(ctx).Error(err, "listing the machines of a cluster", "cluster", c.GetName())
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(l.Items))
	for _, m := range l.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&m)})
	}
	return reqs
}
