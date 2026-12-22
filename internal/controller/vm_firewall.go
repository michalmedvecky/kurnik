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
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// VMFirewallResync is how often the reconciler compares a VM's firewall with
// what it should be. The tenant's tokens cannot change it (decision 0032);
// the platform token, or a person with Proxmox rights, can, and this bounds
// how long such a change lasts (decision 0030).
const VMFirewallResync = time.Minute

// ReasonFirewallChanged is the reason of a tenant's condition Isolated
// after the reconciler had to put back a VM's firewall.
const ReasonFirewallChanged = "FirewallChanged"

var gvkProxmoxMachine = schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: versionV1alpha2,
	Kind: "ProxmoxMachine"}

// VMFirewallReconciler writes every tenant VM's own firewall (decisions 0023
// and 0030, point 4), as soon as CAPMOX has cloned it. A clone of a node
// template starts with the VM firewall on and inbound traffic dropped, so
// the VM is closed until this has run.
type VMFirewallReconciler struct {
	client.Client
	Recorder record.EventRecorder
	// Firewall returns the Proxmox client that writes the firewall; nil
	// means the platform client of env (tests replace it).
	Firewall func(ctx context.Context, inst Installation, env *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error)

	// written holds, per ProxmoxMachine, the firewall this process last
	// wrote for it successfully: a change found later, for the same VM and
	// the same wanted firewall, is someone else's.
	written sync.Map // types.NamespacedName -> fwWritten

	// hosts caches the Proxmox hosts' addresses per environment.
	hosts hostAddressCache

	// covered holds, per ProxmoxMachine, the tenant subnets its VM's
	// firewall last dropped after a complete pass, or skip for a machine
	// kurnik leaves alone (Uncovered).
	covered sync.Map // types.NamespacedName -> fwCover
	// firstSeen holds when this process first saw each VMID to write a
	// firewall for: the clone joins the tenant's pool after that.
	firstSeen sync.Map // int64 VMID -> time.Time
}

// fwCover is what one VM's firewall is known to drop.
type fwCover struct {
	skip    bool
	tenants []string
}

// fwWritten is what the reconciler last wrote for one ProxmoxMachine.
type fwWritten struct {
	uid  types.UID // of the ProxmoxMachine: a new machine with a reused VMID is a new VM
	vmid int64
	want string // the wanted firewall: group and sources
	ok   bool   // the last pass wrote all of it
	// pending is a change by someone else that the tenant's condition
	// does not show yet; it is retried on every pass until it does.
	pending *fwChange
}

type fwChange struct {
	vmid    int64
	changed []string
	at      time.Time
}

// VMFirewallAPI is the part of the Proxmox client the reconciler uses.
type VMFirewallAPI interface {
	EnsureVMFirewall(ctx context.Context, v proxmox.VMFirewall) (changed []string, nicFlag bool, err error)
	HostAddresses(ctx context.Context) ([]string, error)
}

func (r *VMFirewallReconciler) firewall(ctx context.Context, inst Installation, env *kurnikv1.ProxmoxEnvironment) (VMFirewallAPI, error) {
	if r.Firewall != nil {
		return r.Firewall(ctx, inst, env)
	}
	return platformClient(ctx, r.Client, inst, env, nil)
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=proxmoxmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=kurnik.run,resources=tenants;proxmoxenvironments,verbs=get;list;watch

// Reconcile writes the firewall of one ProxmoxMachine's VM.
func (r *VMFirewallReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(gvkProxmoxMachine)
	if err := r.Get(ctx, req.NamespacedName, pm); err != nil {
		if apierrors.IsNotFound(err) {
			r.written.Delete(req.NamespacedName)
			r.covered.Delete(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	vmid, _, _ := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
	node, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode")
	if !pm.GetDeletionTimestamp().IsZero() {
		r.written.Delete(req.NamespacedName)
	}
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
	// Only a VMID of the tenant's own range: a stale object must not give
	// another tenant's VM this tenant's rules.
	if rng := t.Status.Proxmox.MachineVMIDs; rng == nil || int(vmid) < rng.Start || int(vmid) > rng.End {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"VM %d is outside tenant %s's VMID range %v; kurnik leaves its firewall alone", vmid, t.Name, rng)
		r.covered.Store(req.NamespacedName, fwCover{skip: true})
		return ctrl.Result{}, nil
	}
	if len(t.Spec.Network.Subnets) == 0 {
		r.covered.Store(req.NamespacedName, fwCover{skip: true})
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
	tenants, err := r.tenantSubnets(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	hosts, err := r.hosts.get(ctx, env.Name, hostCacheVersion(&env), time.Now(), func(ctx context.Context) ([]string, error) {
		return proxmoxAddresses(ctx, px, &env)
	})
	if err != nil {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"kurnik cannot write the firewall of VM %d (a new VM stays closed, an existing one keeps its "+
				"previous rules): reading the Proxmox hosts' addresses, which it may not reach: %v",
			vmid, err)
		return ctrl.Result{}, fmt.Errorf("reading the Proxmox host addresses: %w", err)
	}
	v := proxmox.VMFirewall{Prefix: inst.Prefix(), Node: node, VMID: int(vmid), NICs: nics, Own: subnetsOf(&t), Tenants: tenants,
		Hosts: hosts, HostAccess: hostRules(env.Spec.HostAccess)}
	if !native {
		// In a tunnel every packet leaves with the node's address, so the VM
		// may send from its tenant's subnet only (decision 0026). In native
		// routing pods send from pod addresses, the same in every tenant,
		// and no filter can tell them apart.
		v.Sources = []string{t.Spec.Network.Subnets[0].CIDR}
	}
	want := fmt.Sprintf("%v %v %v %v %v", v.Own, v.Tenants, v.Hosts, v.HostAccess, v.Sources)
	var prev fwWritten
	if p, ok := r.written.Load(req.NamespacedName); ok {
		prev = p.(fwWritten)
	}
	sameVM := prev.uid == pm.GetUID() && prev.vmid == vmid
	next := fwWritten{uid: pm.GetUID(), vmid: vmid, want: want}
	if sameVM {
		next.pending = prev.pending
	}
	changed, nicFlag, err := px.EnsureVMFirewall(ctx, v)
	seen, _ := r.firstSeen.LoadOrStore(vmid, time.Now())
	if err != nil && cloning(err, seen.(time.Time)) {
		// Come back soon, without the growing back-off of an error.
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	if err != nil {
		// A pass that wrote part of the firewall must not make the next
		// pass's completion look like someone else's change.
		r.written.Store(req.NamespacedName, next)
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFailed",
			"The firewall of VM %d is not written (a new VM stays closed, an existing one keeps its previous "+
				"rules, and a tenant added since stays not Ready): %v", vmid, err)
		return ctrl.Result{}, fmt.Errorf("firewall of VM %d: %w", vmid, err)
	}
	if nicFlag {
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, "FirewallFlagMissing",
			"net0 of VM %d lacked the firewall flag, so no rule applied to it; kurnik set it. The machine "+
				"names no network device; the class should name net0 on the tenant's bridge.", vmid)
	}
	r.covered.Store(req.NamespacedName, fwCover{tenants: v.Tenants})
	if err := r.record(ctx, pm, t.Name, prev, next, changed); err != nil {
		return ctrl.Result{}, err
	}
	// Again soon, to put back what someone changed on Proxmox.
	return ctrl.Result{RequeueAfter: VMFirewallResync}, nil
}

// cloning tells whether err comes from a VM its clone is not done with: the
// clone still holds the VM's lock, or the VM, new, has not yet joined the
// tenant's pool, where the narrow platform role reaches it (lab run of
// decision 0030). The VM stays closed meanwhile.
func cloning(err error, seen time.Time) bool {
	return strings.Contains(err.Error(), "is locked") ||
		proxmox.IsForbidden(err) && time.Since(seen) < fwJoinWindow
}

// fwJoinWindow is how long after its VMID appears a VM's firewall may be
// refused quietly, while the clone has not yet joined the tenant's pool.
const fwJoinWindow = 10 * time.Minute

// record reports what a pass changed and remembers it: a change of the same
// wanted firewall on the same VM after a complete pass is someone else's.
func (r *VMFirewallReconciler) record(ctx context.Context, pm *unstructured.Unstructured, tenant string,
	prev, next fwWritten, changed []string) error {
	key := types.NamespacedName{Namespace: pm.GetNamespace(), Name: pm.GetName()}
	// Someone else's change: same machine and VM, the same wanted
	// firewall, and the last pass wrote all of it. Anything else (a new
	// VM, a changed subnet or routing mode, a failed pass) is kurnik's own.
	foreign := len(changed) > 0 && prev.uid == next.uid && prev.vmid == next.vmid && prev.ok && prev.want == next.want
	switch {
	case foreign:
		logf.FromContext(ctx).Info("VM firewall put back", "vmid", next.vmid, "changed", changed)
		r.Recorder.Eventf(pm, corev1.EventTypeWarning, ReasonFirewallChanged,
			"The firewall of VM %d of tenant %s was changed on Proxmox outside kurnik; kurnik put back %v. "+
				"The tenant's own tokens cannot do this: it was a person with Proxmox rights or the platform "+
				"token. If nobody on the platform did it, treat the platform token of the tenant's environment "+
				"(the Secret its credentialsRef names in %s) as leaked and replace it.",
			next.vmid, tenant, changed, SystemNamespace)
		next.pending = &fwChange{vmid: next.vmid, changed: changed, at: time.Now()}
	case len(changed) > 0:
		logf.FromContext(ctx).Info("VM firewall written", "vmid", next.vmid, "changed", changed)
		r.Recorder.Eventf(pm, corev1.EventTypeNormal, "FirewallWritten",
			"VM %d holds the firewall rules of tenant %s (changed: %v)", next.vmid, tenant, changed)
	}
	next.ok = true
	if next.pending != nil {
		if err := r.markChanged(ctx, tenant, *next.pending); err != nil {
			r.written.Store(key, next)
			return fmt.Errorf("marking tenant %s not isolated: %w", tenant, err)
		}
		next.pending = nil
	}
	r.written.Store(key, next)
	return nil
}

// markChanged sets the tenant's condition Isolated to False with reason
// FirewallChanged, from now: the tenant controller keeps it for
// FirewallChangedHold (setIsolated), so a person sees it although the
// firewall is back.
func (r *VMFirewallReconciler) markChanged(ctx context.Context, tenant string, c fwChange) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var t kurnikv1.Tenant
		if err := r.Get(ctx, client.ObjectKey{Name: tenant}, &t); err != nil {
			return client.IgnoreNotFound(err)
		}
		setCond(&t.Status.Conditions, t.Generation, ConditionIsolated, false, ReasonFirewallChanged,
			fmt.Sprintf("The firewall of VM %d was changed outside kurnik (%v); kurnik put it back at %s. "+
				"Until then the VM was not isolated. A person with Proxmox rights or the platform token did it; see the event "+
				"%s in the tenant's namespace.", c.vmid, c.changed, c.at.UTC().Format(time.RFC3339), ReasonFirewallChanged))
		// SetStatusCondition keeps the time when the status stays False;
		// the hold runs from this change.
		meta.FindStatusCondition(t.Status.Conditions, ConditionIsolated).LastTransitionTime = metav1.NewTime(c.at)
		return r.Status().Update(ctx, &t)
	})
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
	// Every VM holds every tenant's subnet and its environment's host
	// access, so a tenant or an environment that changes reaches all VMs.
	return ctrl.NewControllerManagedBy(mgr).For(pm).Named("vmfirewall").
		Watches(c, handler.EnqueueRequestsFromMapFunc(r.machinesOf),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&kurnikv1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.allMachines),
			builder.WithPredicates(subnetsChanged)).
		Watches(&kurnikv1.ProxmoxEnvironment{}, handler.EnqueueRequestsFromMapFunc(r.allMachines),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).Complete(r)
}

// allMachines returns every ProxmoxMachine.
func (r *VMFirewallReconciler) allMachines(ctx context.Context, _ client.Object) []reconcile.Request {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkProxmoxMachine.GroupVersion().WithKind("ProxmoxMachineList"))
	if err := r.List(ctx, l); err != nil {
		logf.FromContext(ctx).Error(err, "listing the machines")
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(l.Items))
	for _, m := range l.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&m)})
	}
	return reqs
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

// subnetsOf returns the tenant's subnets.
func subnetsOf(t *kurnikv1.Tenant) []string {
	out := make([]string, 0, len(t.Spec.Network.Subnets))
	for _, s := range t.Spec.Network.Subnets {
		out = append(out, s.CIDR)
	}
	return out
}

// tenantSubnets returns every tenant subnet of the installation, sorted:
// each VM drops traffic from all of them but its own tenant's.
func (r *VMFirewallReconciler) tenantSubnets(ctx context.Context) ([]string, error) {
	var tenants kurnikv1.TenantList
	if err := r.List(ctx, &tenants); err != nil {
		return nil, err
	}
	var out []string
	for i := range tenants.Items {
		out = append(out, subnetsOf(&tenants.Items[i])...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Uncovered returns the machines whose VM firewall is not yet known to drop
// every one of subnets, leaving out those of the tenant named except: a new
// tenant is Ready only once every other tenant's VMs drop its subnets. A
// machine not yet cloned has no VM; a fresh clone is closed until written.
func (r *VMFirewallReconciler) Uncovered(ctx context.Context, except string, subnets []string) ([]string, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkProxmoxMachine.GroupVersion().WithKind("ProxmoxMachineList"))
	if err := r.List(ctx, l); err != nil {
		return nil, err
	}
	var nss corev1.NamespaceList
	if err := r.List(ctx, &nss, client.MatchingLabels{LabelTenant: except}); err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, ns := range nss.Items {
		own[ns.Name] = true
	}
	var out []string
	for i := range l.Items {
		pm := &l.Items[i]
		vmid, _, _ := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
		node, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode")
		if own[pm.GetNamespace()] || vmid == 0 || node == "" || !pm.GetDeletionTimestamp().IsZero() {
			continue
		}
		c, ok := r.covered.Load(client.ObjectKeyFromObject(pm))
		if ok && (c.(fwCover).skip || containsAll(c.(fwCover).tenants, subnets)) {
			continue
		}
		out = append(out, fmt.Sprintf("VM %d (%s/%s)", vmid, pm.GetNamespace(), pm.GetName()))
	}
	slices.Sort(out)
	return out, nil
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// subnetsChanged passes a tenant that comes, goes, or changes its subnets:
// what every VM's firewall holds of it.
var subnetsChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, ok1 := e.ObjectOld.(*kurnikv1.Tenant)
	n, ok2 := e.ObjectNew.(*kurnikv1.Tenant)
	return !ok1 || !ok2 || !slices.Equal(subnetsOf(o), subnetsOf(n))
}}
