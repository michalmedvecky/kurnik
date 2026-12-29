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
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

var (
	gvkCluster       = schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: kindCluster}
	gvkInClusterPool = schema.GroupVersionKind{Group: groupIPAM, Version: versionV1alpha2, Kind: "InClusterIPPool"}
	gvkHelmChartProx = schema.GroupVersionKind{Group: "addons.cluster.x-k8s.io", Version: versionV1alpha1, Kind: "HelmChartProxy"}
)

// Names of what the operator creates in a tenant namespace (API contract, section 5).
const (
	PoolNodes         = "nodes"
	PoolLoadBalancers = "load-balancers"
	controllerVMIDs   = 10 // top of each tenant range: one per cluster, never a VM
)

// SecretName is the Secret that holds a component's token.
func SecretName(component string) string { return "proxmox-" + component }

// TenantNamespace is the namespace of a tenant.
func TenantNamespace(tenant string) string { return "tenant-" + tenant }

// uncached returns the API reader when there is one (in tests there may not be).
func uncached(api client.Reader, c client.Client) client.Reader {
	if api != nil {
		return api
	}
	return c
}

// TenantReconciler reconciles a Tenant into Proxmox and Kubernetes objects.
type TenantReconciler struct {
	client.Client
	// APIReader reads past the cache, so that two tenants never get the
	// same VMID range.
	APIReader client.Reader

	// hosts caches the Proxmox hosts' addresses per environment for a short
	// while: a change of an environment reconciles all its tenants at once,
	// and each would otherwise read every node's interfaces again.
	hosts hostAddressCache

	// Firewalls tells which VMs do not yet drop a tenant's subnets; nil
	// skips the check (tests).
	Firewalls interface {
		Uncovered(ctx context.Context, except string, subnets []string) ([]string, error)
	}

	tenantTimes

	// Wake reconciles the Tenant it carries; see Waker.
	Wake chan event.GenericEvent
}

// Waker returns a function that reconciles the named Tenant at once. Call
// it before SetupWithManager.
func (r *TenantReconciler) Waker() func(tenant string) {
	if r.Wake == nil {
		r.Wake = make(chan event.GenericEvent, 64)
	}
	ch := r.Wake
	return func(tenant string) {
		t := &kurnikv1.Tenant{}
		t.SetName(tenant)
		select {
		case ch <- event.GenericEvent{Object: t}:
		default: // full: the periodic reconcile comes anyway
		}
	}
}

// +kubebuilder:rbac:groups=kurnik.run,resources=tenants;proxmoxenvironments,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=kurnik.run,resources=tenants/status;proxmoxenvironments/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kurnik.run,resources=tenants/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces;secrets;configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete;bind;escalate
// Cluster-scoped RBAC without bind or escalate: the operator holds what the
// tenant-reader roles grant, so it can write them without either.
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusterclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=monitoring.kurnik.run,resources=tenants/prometheus,verbs=get
// +kubebuilder:rbac:groups=ipam.cluster.x-k8s.io,resources=inclusterippools;ipaddressclaims;ipaddresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=helmchartproxies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch;update;patch

// Reconcile makes the tenant's objects match its spec.
func (r *TenantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t kurnikv1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return r.fail(ctx, &t, "ProxmoxReady", "InstallationUnknown", err)
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return r.fail(ctx, &t, "ProxmoxReady", "EnvironmentNotFound",
			fmt.Errorf("ProxmoxEnvironment %q: %w; create it or correct spec.environmentName", t.Spec.EnvironmentName, err))
	}
	px, err := platformClient(ctx, r.Client, inst, &env, tenantBridges(&t))
	if err != nil {
		return r.fail(ctx, &t, "ProxmoxReady", "PlatformTokenMissing", err)
	}
	ns := TenantNamespace(t.Name)

	if !t.DeletionTimestamp.IsZero() {
		return r.deleteWithPlan(ctx, &t, px, inst, &env, ns)
	}
	if controllerutil.AddFinalizer(&t, FinalizerProxmox) {
		if err := r.Update(ctx, &t); err != nil {
			return ctrl.Result{}, err
		}
	}

	if res, err := r.ensureVMIDs(ctx, px, inst, &env, &t); res != nil || err != nil {
		return orZero(res), err
	}
	if err := r.bootstrapStorage(ctx, px, inst, &env, &t); err != nil {
		return r.fail(ctx, &t, "ProxmoxReady", "NoBootstrapStorage", err)
	}
	plan, err := r.proxmoxPlan(ctx, px, inst, &env, &t)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureNamespace(ctx, &t, ns); err != nil {
		return ctrl.Result{}, err
	}
	now := time.Now()
	tokens, err := r.readTokens(ctx, &t, ns, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	st, err := px.EnsureTenant(ctx, plan, tokenWants(tokens))
	if err != nil && st != nil {
		// Proxmox shows a token's secret only once, so a token made before
		// the failure is saved, unless it is a rotation's: the old token
		// still works, and the new one may lack its grants. That one is
		// deleted after a later reconcile succeeds, which makes another.
		if serr := r.saveReplacements(ctx, &t, ns, &env, tokens, st, now); serr != nil {
			return ctrl.Result{}, errors.Join(serr, err)
		}
	}
	if err != nil {
		reason := "ProxmoxError"
		if errors.Is(err, proxmox.ErrForeignPending) {
			reason = "ForeignSDNChangesPending"
		}
		if _, ok := errors.AsType[*proxmox.RefusedError](err); ok {
			reason = "RefusedByGuard"
		}
		return r.fail(ctx, &t, "ProxmoxReady", reason, err)
	}
	tokenStatus, next, err := r.writeTokens(ctx, &t, ns, &env, tokens, st, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	plan.ProxmoxAddresses, err = r.hosts.get(ctx, env.Name, hostCacheVersion(&env), time.Now(), func(ctx context.Context) ([]string, error) {
		return proxmoxAddresses(ctx, px, &env)
	})
	if err != nil {
		return r.fail(ctx, &t, "NetworkReady", "FirewallError",
			fmt.Errorf("reading the Proxmox hosts' addresses, which the tenant's VMs may not reach: %w", err))
	}
	if err := r.firewallsCover(ctx, &t); err != nil {
		return r.fail(ctx, &t, "NetworkReady", "FirewallPending", err)
	}
	if err := r.ensurePools(ctx, &t, ns); err != nil {
		return r.fail(ctx, &t, "NetworkReady", "AddressPools", err)
	}
	if err := r.ensureAddonSets(ctx, &t, ns); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureOwnerRBAC(ctx, &t, ns, inst); err != nil {
		return ctrl.Result{}, err
	}
	if err := ensureWorkloadAccess(ctx, r.Client, &t, ns, inst); err != nil {
		return ctrl.Result{}, err
	}

	t.Status.Namespace = ns
	if t.Status.Usage == nil {
		// The cluster controller keeps it from here on; a tenant without
		// clusters reserves nothing.
		t.Status.Usage = &kurnikv1.TenantUsage{}
		setCond(&t.Status.Conditions, t.Generation, ConditionWithinQuota, true, "WithinQuota", "")
	}
	measureTenant(ctx, px, &env, &t, plan.Pool(), time.Now())
	accounted := r.setVolumesAccounted(ctx, px, inst, &env, &t, time.Now())
	t.Status.Proxmox.Pool = plan.Pool()
	t.Status.Proxmox.User = statusUser(plan)
	t.Status.Proxmox.Vnet = st.Bridge
	t.Status.Proxmox.BootstrapStorage = plan.BootstrapStorage()
	t.Status.Proxmox.Tokens = tokenStatus
	tokensCondition(&t, tokens, tokenStatus, now)
	setCond(&t.Status.Conditions, t.Generation, "ProxmoxReady", true, "Ready", "pool, user, tokens, ACLs and bootstrap storage exist")
	setCond(&t.Status.Conditions, t.Generation, "NetworkReady", true, "Ready", "network "+st.Bridge+" and address pools exist")
	setDNSReachable(&t, &env, plan.ProxmoxAddresses)
	setIsolated(&t, &env)
	setCond(&t.Status.Conditions, t.Generation, "Ready", true, "Ready", "")
	if err := r.Status().Update(ctx, &t); err != nil {
		return ctrl.Result{}, err
	}
	accounted()
	return ctrl.Result{RequeueAfter: min(next, tenantRequeue(&t, time.Now()))}, nil
}

// tenantRequeue is ten minutes, or less when a FirewallChanged hold ends
// sooner, so Isolated turns True again when the hold ends.
func tenantRequeue(t *kurnikv1.Tenant, now time.Time) time.Duration {
	d := 10 * time.Minute
	if c := meta.FindStatusCondition(t.Status.Conditions, ConditionIsolated); c != nil && c.Reason == ReasonFirewallChanged {
		if left := c.LastTransitionTime.Add(FirewallChangedHold).Sub(now) + time.Second; left > 0 && left < d {
			d = left
		}
	}
	return d
}

func (r *TenantReconciler) deleteWithPlan(ctx context.Context, t *kurnikv1.Tenant, px *proxmox.Client, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, ns string) (ctrl.Result, error) {
	plan, err := r.proxmoxPlan(ctx, px, inst, env, t)
	if err != nil {
		return ctrl.Result{}, err
	}
	return r.delete(ctx, t, px, plan, inst, env, ns)
}

// statusUser is the tenant's one user for its status, or "" for a tenant
// with a user per token.
func statusUser(p proxmox.TenantPlan) string {
	if p.ComponentUsers {
		return ""
	}
	return p.User()
}

// proxmoxPlan is the tenant's plan, keeping a flat pool that its status
// lost but Proxmox still has.
func (r *TenantReconciler) proxmoxPlan(ctx context.Context, px *proxmox.Client, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant) (proxmox.TenantPlan, error) {
	p := r.plan(inst, env, t)
	return p, px.DetectLegacy(ctx, &p, t.Status.Proxmox.Pool, t.Status.Proxmox.User)
}

func (r *TenantReconciler) plan(inst Installation, env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant) proxmox.TenantPlan {
	return tenantPlan(inst, env, t)
}

// tenantPlan is everything the tenant has on Proxmox.
func tenantPlan(inst Installation, env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant) proxmox.TenantPlan {
	sub := t.Spec.Network.Subnets[0]
	p := proxmox.TenantPlan{
		Prefix:         inst.Prefix(),
		Tenant:         t.Name,
		TemplatePool:   env.Spec.TemplatePool,
		Storage:        tenantStorages(t, env),
		Nodes:          env.Spec.Nodes,
		BootstrapDir:   env.Spec.BootstrapStorageRoot,
		Zone:           env.Spec.Network.Zone,
		VnetPrefix:     inst.VnetPrefix(),
		ExistingBridge: t.Spec.Network.ExistingVnet,
		SubnetCIDR:     sub.CIDR,
		Gateway:        sub.Gateway,
		SNAT:           t.Spec.Network.SNAT,
		HostAccess:     hostRules(env.Spec.HostAccess),
	}
	// A tenant made before parent pools keeps its flat pool (decision 0030,
	// point 1; product owner 2026-12-18).
	p.FlatPool = t.Status.Proxmox.Pool != "" && t.Status.Proxmox.Pool == p.LegacyPool()
	// A tenant whose status names its one user keeps it; a new one gets a
	// user per token (decision 0030, point 6).
	p.ComponentUsers = t.Status.Proxmox.User == ""
	if bs := t.Status.Proxmox.BootstrapStorage; proxmox.IsSharedBootstrap(p.Prefix, bs) {
		p.SharedBootstrap = bs
	}
	if cr := t.Status.Proxmox.ControllerVMIDs; cr != nil {
		for id := cr.Start; id <= cr.End; id++ {
			p.ControllerVMIDs = append(p.ControllerVMIDs, id)
		}
	}
	return p
}

func (r *TenantReconciler) delete(ctx context.Context, t *kurnikv1.Tenant, px *proxmox.Client, plan proxmox.TenantPlan,
	inst Installation, env *kurnikv1.ProxmoxEnvironment, ns string) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(t, FinalizerProxmox) {
		return ctrl.Result{}, nil
	}
	clusters := &unstructured.UnstructuredList{}
	clusters.SetGroupVersionKind(gvkCluster)
	if err := r.List(ctx, clusters, client.InNamespace(ns)); err != nil && !meta.IsNoMatchError(err) {
		return ctrl.Result{}, err
	}
	if n := len(clusters.Items); n > 0 {
		names := make([]string, 0, n)
		for _, c := range clusters.Items {
			names = append(names, c.GetName())
		}
		_, _ = r.fail(ctx, t, "Ready", "DeletionBlocked",
			fmt.Errorf("the tenant still has %d cluster(s): %s; delete them first", n, strings.Join(names, ", ")))
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	var volumes kurnikv1.RetainedVolumeList
	if err := uncached(r.APIReader, r.Client).List(ctx, &volumes, client.InNamespace(ns)); err != nil {
		return ctrl.Result{}, err
	}
	if n := len(volumes.Items); n > 0 {
		names := make([]string, 0, n)
		for i := range volumes.Items {
			names = append(names, volumes.Items[i].Name)
		}
		_, _ = r.fail(ctx, t, "Ready", "DeletionBlocked", fmt.Errorf("the tenant still has %d retained volume(s): %s; "+
			"copy the data you need, then delete them: kubectl -n %s delete retainedvolumes --all", n, listed(names), ns))
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	// Proxmox may have volumes that no object names.
	acc, err := r.accountVolumes(ctx, px, inst, env, t, time.Now())
	if err != nil {
		logf.FromContext(ctx).Error(err, "looking for the volumes of a tenant to delete", "tenant", t.Name)
		_, _ = r.fail(ctx, t, "Ready", "DeletionBlocked", errors.New(cannotLook(t, err)))
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	if len(acc.made) > 0 {
		return ctrl.Result{RequeueAfter: time.Second}, nil // blocked by them, as above
	}
	if len(acc.unclaimed) > 0 {
		_, _ = r.fail(ctx, t, "Ready", "DeletionBlocked", errors.New(acc.problem()))
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	if err := px.DeleteTenant(ctx, plan); err != nil {
		res, _ := r.fail(ctx, t, "Ready", "DeletionBlocked", fmt.Errorf("removing the tenant from Proxmox: %w", err))
		res.RequeueAfter = 15 * time.Second
		return res, nil
	}
	if err := px.DeleteTenantFirewall(ctx, plan); err != nil {
		if _, ok := errors.AsType[*proxmox.LegacyFirewallLeft](err); !ok {
			res, _ := r.fail(ctx, t, "Ready", "DeletionBlocked", fmt.Errorf("removing the tenant's firewall objects: %w", err))
			res.RequeueAfter = 15 * time.Second
			return res, nil
		}
		// Unused since decision 0030, point 4: the tenant goes anyway.
		logf.FromContext(ctx).Info("tenant deleted with leftovers", "tenant", t.Name, "leftovers", err.Error())
	}
	var n corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: ns}, &n); err == nil {
		if n.DeletionTimestamp.IsZero() {
			if err := r.Delete(ctx, &n); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	controllerutil.RemoveFinalizer(t, FinalizerProxmox)
	return ctrl.Result{}, r.Update(ctx, t)
}

// ensureVMIDs gives a new tenant its VMIDs, and writes down where its volumes
// may be. A result means that it cannot go on.
func (r *TenantReconciler) ensureVMIDs(ctx context.Context, px volumeAccountAPI, inst Installation, env *kurnikv1.ProxmoxEnvironment,
	t *kurnikv1.Tenant) (*ctrl.Result, error) {
	changed := rememberVolumePlaces(t, env)
	if t.Status.Proxmox.VMIDRange == nil {
		rng, err := r.allocateVMIDs(ctx, px, inst, env, t)
		if err != nil {
			res, err := r.fail(ctx, t, "ProxmoxReady", "VMIDRangeExhausted", err)
			return &res, err
		}
		t.Status.Proxmox.VMIDRange = rng
		t.Status.Proxmox.MachineVMIDs = &kurnikv1.Range{Start: rng.Start, End: rng.End - controllerVMIDs}
		t.Status.Proxmox.ControllerVMIDs = &kurnikv1.Range{Start: rng.End - controllerVMIDs + 1, End: rng.End}
		changed = true
	}
	if !changed {
		return nil, nil
	}
	return nil, r.Status().Update(ctx, t)
}

func orZero(res *ctrl.Result) ctrl.Result {
	if res == nil {
		return ctrl.Result{}
	}
	return *res
}

// allocateVMIDs gives the tenant the lowest free slot of the environment's
// range in which this installation has left nothing on Proxmox: after a
// restore of the management cluster a tenant may be missing here while its VMs
// and volumes are still there.
func (r *TenantReconciler) allocateVMIDs(ctx context.Context, px volumeAccountAPI, inst Installation, env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant) (*kurnikv1.Range, error) {
	size := env.Spec.VMIDsPerTenant
	if size <= controllerVMIDs {
		size = 100
	}
	var all kurnikv1.TenantList
	if err := uncached(r.APIReader, r.Client).List(ctx, &all); err != nil {
		return nil, err
	}
	var used []kurnikv1.Range
	for _, o := range all.Items {
		if o.Name != t.Name && o.Spec.EnvironmentName == t.Spec.EnvironmentName && o.Status.Proxmox.VMIDRange != nil {
			used = append(used, *o.Status.Proxmox.VMIDRange)
		}
	}
	slices.SortFunc(used, func(a, b kurnikv1.Range) int { return a.Start - b.Start })
	res, err := px.Resources(ctx)
	if err != nil {
		return nil, err
	}
	vols, err := px.VolumesIn(ctx, res, environmentNodes(env), env.Spec.Storage, env.Spec.VMIDRange.Start, env.Spec.VMIDRange.End)
	if err != nil {
		return nil, fmt.Errorf("a new tenant must not get the VMIDs of volumes that are still on Proxmox, and these could not be listed: %w", err)
	}
	var left []string
	for start := env.Spec.VMIDRange.Start; start+size-1 <= env.Spec.VMIDRange.End; start += size {
		free := true
		for _, u := range used {
			if start <= u.End && u.Start <= start+size-1 {
				free = false
				break
			}
		}
		if !free {
			continue
		}
		if what := vmidLeftovers(res, vols, installationTag(inst.ID), start, start+size-1); what != "" {
			left = append(left, what)
			continue
		}
		return &kurnikv1.Range{Start: start, End: start + size - 1}, nil
	}
	if len(left) > 0 {
		return nil, fmt.Errorf("no free range of %d VMIDs left in %d-%d: no tenant has the VMIDs of %s, but they are still on Proxmox; "+
			"find out whose they are and delete them there, or enlarge the environment's vmidRange",
			size, env.Spec.VMIDRange.Start, env.Spec.VMIDRange.End, listed(left))
	}
	return nil, fmt.Errorf("no free range of %d VMIDs left in %d-%d; enlarge the environment's vmidRange", size, env.Spec.VMIDRange.Start, env.Spec.VMIDRange.End)
}

func tenantLabels(t *kurnikv1.Tenant) map[string]string {
	return map[string]string{LabelTenant: t.Name, "app.kubernetes.io/managed-by": "kurnik"}
}

func (r *TenantReconciler) ensureNamespace(ctx context.Context, t *kurnikv1.Tenant, ns string) error {
	n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, n, func() error {
		if n.Labels == nil {
			n.Labels = map[string]string{}
		}
		maps.Copy(n.Labels, tenantLabels(t))
		n.Labels["pod-security.kubernetes.io/enforce"] = "baseline"
		return nil
	})
	return err
}

// setIsolated sets the tenant's condition Isolated: True only while the
// environment reports the datacenter firewall on. Before the environment has
// checked, nobody knows whether the rules are enforced.
func setIsolated(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment) {
	c := meta.FindStatusCondition(env.Status.Conditions, ConditionFirewallOn)
	switch {
	case c == nil || c.Status == metav1.ConditionUnknown:
		setCond(&t.Status.Conditions, t.Generation, ConditionIsolated, false, "FirewallUnknown",
			"The tenant's firewall rules are written, but environment "+env.Name+" has not yet reported "+
				"whether the datacenter firewall enforces them; see its condition "+ConditionFirewallOn+".")
	case c.Status == metav1.ConditionFalse:
		setCond(&t.Status.Conditions, t.Generation, ConditionIsolated, false, c.Reason,
			"The tenant's firewall rules are written but not enforced: "+c.Message)
	default:
		if prev := meta.FindStatusCondition(t.Status.Conditions, ConditionIsolated); prev != nil &&
			prev.Reason == ReasonFirewallChanged && time.Since(prev.LastTransitionTime.Time) < FirewallChangedHold {
			// A VM's firewall was put back recently: keep saying so.
			return
		}
		setCond(&t.Status.Conditions, t.Generation, ConditionIsolated, true, "FirewallRules",
			"each of the tenant's VMs drops other tenants' subnets in its own firewall")
	}
}

// FirewallChangedHold is how long a tenant's condition Isolated stays False
// after kurnik put back a VM firewall that was changed outside kurnik.
const FirewallChangedHold = 30 * time.Minute

func (r *TenantReconciler) writeTokenSecret(ctx context.Context, t *kurnikv1.Tenant, ns, comp string, tok proxmox.Token,
	env *kurnikv1.ProxmoxEnvironment, created time.Time, previous string) error {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: SecretName(comp)}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		s.Labels = tenantLabels(t)
		if s.Annotations == nil {
			s.Annotations = map[string]string{}
		}
		s.Annotations[AnnotationTokenCreationTime] = created.UTC().Format(time.RFC3339)
		if previous != "" {
			s.Annotations[AnnotationPreviousToken] = previous
		} else {
			delete(s.Annotations, AnnotationPreviousToken)
		}
		// Data, not StringData: the whole content is replaced, so nothing
		// of the previous token's Secret is left behind.
		s.Data = map[string][]byte{"token": []byte(tok.ID), "secret": []byte(tok.Secret)}
		setEndpoint(s, env)
		return nil
	})
	return err
}

// Keys of a token Secret that say how to reach the Proxmox API and verify it;
// CAPMOX reads them under these names.
const (
	keyURL      = "url"
	keyInsecure = "insecure"
	keyRootCA   = "root_ca"
)

// setEndpoint writes the environment's endpoint, and how to verify it, into a
// token Secret, and tells whether that changed it. A CA is always used:
// insecureSkipVerify counts only without one.
func setEndpoint(s *corev1.Secret, env *kurnikv1.ProxmoxEnvironment) bool {
	ep := env.Spec.Endpoint
	want := map[string][]byte{
		keyURL:      []byte(strings.TrimRight(ep.URLs[0], "/")),
		keyInsecure: []byte(strconv.FormatBool(ep.InsecureSkipVerify && ep.CABundle == "")),
	}
	if ep.CABundle != "" {
		want[keyRootCA] = []byte(ep.CABundle)
	}
	changed := false
	for _, k := range []string{keyURL, keyInsecure, keyRootCA} {
		v, ok := want[k]
		if have, had := s.Data[k]; had == ok && bytes.Equal(have, v) {
			continue
		}
		changed = true
		if ok {
			s.Data[k] = v
		} else {
			delete(s.Data, k)
		}
	}
	return changed
}

func (r *TenantReconciler) ensurePools(ctx context.Context, t *kurnikv1.Tenant, ns string) error {
	sub := t.Spec.Network.Subnets[0]
	prefix := strings.SplitN(sub.CIDR, "/", 2)
	if len(prefix) != 2 {
		return fmt.Errorf("subnet %q is not a CIDR", sub.CIDR)
	}
	pools := map[string][]string{PoolNodes: sub.Addresses}
	if len(sub.LoadBalancerAddresses) > 0 {
		pools[PoolLoadBalancers] = sub.LoadBalancerAddresses
	}
	for name, addrs := range pools {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gvkInClusterPool)
		u.SetNamespace(ns)
		u.SetName(name)
		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, u, func() error {
			u.SetLabels(tenantLabels(t))
			a := make([]any, 0, len(addrs))
			for _, x := range addrs {
				a = append(a, x)
			}
			var pfx int64
			_, _ = fmt.Sscan(prefix[1], &pfx)
			return unstructured.SetNestedField(u.Object, map[string]any{
				"addresses": a, "prefix": pfx, "gateway": sub.Gateway,
			}, "spec")
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ensureAddonSets copies every add-on set in kurnik-system into the tenant
// namespace: CAAPH selects clusters only in its own namespace.
func (r *TenantReconciler) ensureAddonSets(ctx context.Context, t *kurnikv1.Tenant, ns string) error {
	src := &unstructured.UnstructuredList{}
	src.SetGroupVersionKind(gvkHelmChartProx)
	if err := r.List(ctx, src, client.InNamespace(SystemNamespace), client.HasLabels{LabelAddonSet}); err != nil {
		if meta.IsNoMatchError(err) {
			return nil
		}
		return err
	}
	for _, s := range src.Items {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gvkHelmChartProx)
		u.SetNamespace(ns)
		u.SetName(s.GetName())
		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, u, func() error {
			l := tenantLabels(t)
			l[LabelAddonSet] = s.GetLabels()[LabelAddonSet]
			u.SetLabels(l)
			u.Object["spec"] = s.Object["spec"]
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *TenantReconciler) ensureOwnerRBAC(ctx context.Context, t *kurnikv1.Tenant, ns string, inst Installation) error {
	read := readVerbs()
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "kurnik:tenant-owner"}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		role.Labels = tenantLabels(t)
		role.Rules = []rbacv1.PolicyRule{
			{APIGroups: []string{groupCAPI}, Resources: []string{"clusters"},
				Verbs: append(slices.Clone(read), "create", verbUpdate, "patch", "delete")},
			{APIGroups: []string{groupCAPI}, Resources: []string{resourceMachines, "machinedeployments", "machinesets"},
				Verbs: read},
			{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: read},
			// Console contract C7: <cluster>-access. The namespace holds no
			// ConfigMap with a secret in it.
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: read},
			// The stored backups of their clusters (decision 0039).
			{APIGroups: []string{kurnikv1.GroupVersion.Group}, Resources: []string{"etcdsnapshots"}, Verbs: read},
			// Volumes that outlived their cluster (decision 0045). The spec
			// says which cluster uses one, deleting the object deletes the
			// data; the status is the operator's.
			{APIGroups: []string{kurnikv1.GroupVersion.Group}, Resources: []string{resourceRetainedVolumes},
				Verbs: append(slices.Clone(read), verbUpdate, "patch", "delete")},
			// Where the tenant's alerts are sent (decision 0047).
			{APIGroups: []string{kurnikv1.GroupVersion.Group}, Resources: []string{"alertreceivers"},
				Verbs: append(slices.Clone(read), "create", verbUpdate, "patch", "delete")},
		}
		return nil
	}); err != nil {
		return err
	}
	// Console contract C4: owners read their own Tenant, and C5: the
	// cluster classes they can choose from. Both go with the Tenant.
	reader := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: tenantReaderName(t.Name)}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, reader, func() error {
		reader.Labels = tenantLabels(t)
		reader.Rules = []rbacv1.PolicyRule{{APIGroups: []string{kurnikv1.GroupVersion.Group},
			Resources: []string{"tenants"}, ResourceNames: []string{t.Name}, Verbs: read}}
		return controllerutil.SetOwnerReference(t, reader, r.Scheme())
	}); err != nil {
		return err
	}
	classes := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: classReaderName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, classes, func() error {
		classes.Rules = []rbacv1.PolicyRule{{APIGroups: []string{groupCAPI}, Resources: []string{"clusterclasses"}, Verbs: read}}
		return nil
	}); err != nil {
		return err
	}
	// Bindings are written also without owners, so removing an owner
	// removes their access.
	subjects := ownerSubjects(t.Spec.Owners, inst.ConsoleClientID != "")
	// The console's administrators work on clusters only where the webhooks
	// guard them, in the tenants' namespaces (decision 0048).
	members := subjects
	if inst.ConsoleClientID != "" && inst.ConsoleAdminGroup != "" {
		members = append(slices.Clone(subjects), rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: "Group",
			Name: OIDCPrefix + inst.ConsoleAdminGroup})
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "kurnik:tenant-owner"}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, rb, func() error {
		rb.Labels = tenantLabels(t)
		rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindRole, Name: role.Name}
		rb.Subjects = members
		return nil
	}); err != nil {
		return err
	}
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: tenantReaderName(t.Name)}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, crb, func() error {
		crb.Labels = tenantLabels(t)
		crb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindClusterRole, Name: reader.Name}
		crb.Subjects = subjects
		return controllerutil.SetOwnerReference(t, crb, r.Scheme())
	}); err != nil {
		return err
	}
	// Monitoring contract section 8: owners read the tenant's metrics
	// through the read API; a role of its own, so nothing else bound to
	// the tenant reader gets it.
	metrics := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: tenantMetricsReaderName(t.Name)}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, metrics, func() error {
		metrics.Labels = tenantLabels(t)
		metrics.Rules = []rbacv1.PolicyRule{{APIGroups: []string{monitoring.APIGroup},
			Resources: []string{"tenants/prometheus"}, ResourceNames: []string{t.Name}, Verbs: []string{verbGet}}}
		return controllerutil.SetOwnerReference(t, metrics, r.Scheme())
	}); err != nil {
		return err
	}
	mrb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: tenantMetricsReaderName(t.Name)}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, mrb, func() error {
		mrb.Labels = tenantLabels(t)
		mrb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindClusterRole, Name: metrics.Name}
		mrb.Subjects = subjects
		return controllerutil.SetOwnerReference(t, mrb, r.Scheme())
	}); err != nil {
		return err
	}
	// The volume guards of the tenant's clusters read its quota with their
	// own binding to the same role (decision 0011).
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: VolumeGuardServiceAccount}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
		sa.Labels = tenantLabels(t)
		sa.AutomountServiceAccountToken = new(false)
		return nil
	}); err != nil {
		return err
	}
	gb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kurnik:volume-guard:" + t.Name}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, gb, func() error {
		gb.Labels = tenantLabels(t)
		gb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindClusterRole, Name: reader.Name}
		gb.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: ns, Name: sa.Name}}
		return controllerutil.SetOwnerReference(t, gb, r.Scheme())
	}); err != nil {
		return err
	}
	if err := ensureGuardRole(ctx, r.Client, t, ns); err != nil {
		return err
	}
	grb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: VolumeGuardServiceAccount}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, grb, func() error {
		grb.Labels = tenantLabels(t)
		grb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindRole, Name: VolumeGuardServiceAccount}
		grb.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: ns, Name: sa.Name}}
		return nil
	}); err != nil {
		return err
	}
	classesRB := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: tenantReaderName(t.Name)}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, classesRB, func() error {
		classesRB.Labels = tenantLabels(t)
		classesRB.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindRole, Name: classReaderName}
		classesRB.Subjects = subjects
		return controllerutil.SetOwnerReference(t, classesRB, r.Scheme())
	})
	return err
}

// ensureGuardRole writes what the volume guards may do in the tenant namespace.
// They ask the operator to delete a released volume with a ConfigMap (decision
// 0027): they may create and read ConfigMaps, not change or delete them.
func ensureGuardRole(ctx context.Context, c client.Client, t *kurnikv1.Tenant, ns string) error {
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: VolumeGuardServiceAccount}}
	_, err := controllerutil.CreateOrUpdate(ctx, c, role, func() error {
		role.Labels = tenantLabels(t)
		role.Rules = []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"},
			Verbs: []string{"get", "create"}},
			// Which cluster has a retained volume (decision 0045).
			{APIGroups: []string{kurnikv1.GroupVersion.Group}, Resources: []string{resourceRetainedVolumes}, Verbs: []string{"list"}}}
		return nil
	})
	return err
}

// classReaderName is the Role in the system namespace that reads the
// cluster classes, bound once per tenant to its owners. It has no owner and
// stays after the last tenant; it grants nothing without a binding.
const classReaderName = "kurnik:clusterclass-reader"

// tenantReaderName names the cluster-scoped objects that let a tenant's
// owners read it.
func tenantReaderName(tenant string) string { return "kurnik:tenant-reader:" + tenant }

// RBAC verbs and resources used in several rules.
const (
	verbGet          = "get"
	verbUpdate       = "update"
	resourceMachines = "machines"

	resourceRetainedVolumes = "retainedvolumes"
)

func readVerbs() []string { return []string{verbGet, "list", "watch"} }

func tenantMetricsReaderName(tenant string) string { return "kurnik:tenant-metrics-reader:" + tenant }

// VolumeGuardServiceAccount is the volume guards' identity in a tenant
// namespace: it may read the tenant and nothing else.
const VolumeGuardServiceAccount = "kurnik-volume-guard"

const (
	kindClusterRole = "ClusterRole"
	kindRole        = "Role"
)

// ownerSubjects turns Tenant owners (`group:<name>`, `user:<name>`) into
// RBAC subjects; other forms are skipped. With signIn, each owner is also the
// user or group of the same name that the API server takes from the identity
// provider, which has OIDCPrefix (decision 0048).
func ownerSubjects(owners []string, signIn bool) []rbacv1.Subject {
	var out []rbacv1.Subject
	for _, o := range owners {
		kind, name, _ := strings.Cut(o, ":")
		k := map[string]string{"group": "Group", "user": "User"}[kind]
		if k == "" || name == "" {
			continue
		}
		out = append(out, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: k, Name: name})
		if signIn {
			out = append(out, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: k, Name: OIDCPrefix + name})
		}
	}
	return out
}

func (r *TenantReconciler) fail(ctx context.Context, t *kurnikv1.Tenant, cond, reason string, err error) (ctrl.Result, error) {
	setCond(&t.Status.Conditions, t.Generation, cond, false, reason, err.Error())
	setCond(&t.Status.Conditions, t.Generation, "Ready", false, reason, err.Error())
	if uerr := r.Status().Update(ctx, t); uerr != nil && !apierrors.IsConflict(uerr) {
		return ctrl.Result{}, uerr
	}
	logf.FromContext(ctx).Info("tenant not ready", "tenant", t.Name, "reason", reason, "error", err.Error())
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func setCond(conds *[]metav1.Condition, gen int64, typ string, ok bool, reason, msg string) {
	s := metav1.ConditionFalse
	if ok {
		s = metav1.ConditionTrue
	}
	meta.SetStatusCondition(conds, metav1.Condition{Type: typ, Status: s, Reason: reason, Message: msg, ObservedGeneration: gen})
}

// SetupWithManager sets up the controller with the Manager.
func (r *TenantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// CAPMOX owns the credentials Secret while clusters use it, and the
	// garbage collector deletes it with the tenant's last cluster (spike
	// S3a): write it again at once, not at the next periodic reconcile.
	secretToTenant := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		t := o.GetLabels()[LabelTenant]
		if t == "" || o.GetNamespace() != TenantNamespace(t) {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: t}}}
	})
	// Spec changes only: the controller's own status writes, and the
	// cluster controller's usage patches, do not need Proxmox calls. It
	// requeues itself every ten minutes for the measurement.
	b := ctrl.NewControllerManagedBy(mgr).
		For(&kurnikv1.Tenant{}, builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, lostStoragesChanged))).
		Watches(&corev1.Secret{}, secretToTenant).
		// hostAccess reaches every tenant's firewall at once.
		// So does a change of the environment's FirewallOn, which decides
		// each tenant's Isolated.
		Watches(&kurnikv1.ProxmoxEnvironment{}, handler.EnqueueRequestsFromMapFunc(r.tenantsOfEnvironment),
			builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, firewallOnChanged))).
		// Sign-in to the web console turned on or off changes the owners' bindings.
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.allTenants),
			builder.WithPredicates(consoleChanged)).
		Named("tenant")
	if r.Wake != nil {
		b = b.WatchesRawSource(source.Channel(r.Wake, &handler.EnqueueRequestForObject{}))
	}
	// A new release's add-on set reaches the tenants' copies at once, not
	// at the next periodic reconcile. Only where the add-on provider is
	// installed.
	if _, err := mgr.GetRESTMapper().RESTMapping(gvkHelmChartProx.GroupKind(), gvkHelmChartProx.Version); err == nil {
		hcp := &unstructured.Unstructured{}
		hcp.SetGroupVersionKind(gvkHelmChartProx)
		inSystem := predicate.NewPredicateFuncs(func(o client.Object) bool { return o.GetNamespace() == SystemNamespace })
		b = b.Watches(hcp, handler.EnqueueRequestsFromMapFunc(r.allTenants), builder.WithPredicates(inSystem, predicate.GenerationChangedPredicate{}))
	}
	return b.Complete(r)
}

// ConditionDNSReachable is False when the tenant's DNS servers are Proxmox
// hosts that its VMs may not reach.
const ConditionDNSReachable = "DNSReachable"

// setDNSReachable says when the tenant's DNS servers are Proxmox hosts that
// its VMs may not reach.
func setDNSReachable(t *kurnikv1.Tenant, env *kurnikv1.ProxmoxEnvironment, hosts []string) {
	dns := t.Spec.Network.DNSServers
	if len(dns) == 0 {
		dns = env.Spec.Network.DNSServers
	}
	if blocked := dnsOnHosts(dns, hosts, env.Spec.HostAccess); len(blocked) > 0 {
		setCond(&t.Status.Conditions, t.Generation, ConditionDNSReachable, false, "DNSServerOnProxmoxHost",
			fmt.Sprintf("DNS servers %s are Proxmox hosts, which the tenant's VMs may not reach, so its nodes "+
				"cannot resolve names; allow udp and tcp port 53 in the environment's hostAccess, or name "+
				"other DNS servers", strings.Join(blocked, ", ")))
	} else {
		meta.RemoveStatusCondition(&t.Status.Conditions, ConditionDNSReachable)
	}
}

// dnsOnHosts are the DNS servers among the Proxmox host addresses that no
// hostAccess entry lets UDP port 53 reach.
func dnsOnHosts(dns, hosts []string, access []kurnikv1.HostAccess) []string {
	for _, h := range access {
		if h.Protocol == "udp" && (len(h.Ports) == 0 || slices.Contains(h.Ports, 53)) {
			return nil
		}
	}
	var out []string
	for _, d := range dns {
		ip, err := netip.ParseAddr(d)
		if err != nil {
			continue
		}
		for _, h := range hosts {
			if pfx, err := netip.ParsePrefix(h); err == nil && pfx.Contains(ip.Unmap()) {
				out = append(out, d)
				break
			}
			if a, err := netip.ParseAddr(h); err == nil && a == ip.Unmap() {
				out = append(out, d)
				break
			}
		}
	}
	return out
}

// hostRules turns the environment's hostAccess into firewall rules.
func hostRules(in []kurnikv1.HostAccess) []proxmox.HostRule {
	out := make([]proxmox.HostRule, 0, len(in))
	for _, h := range in {
		ports := make([]string, len(h.Ports))
		for i, n := range h.Ports {
			ports[i] = strconv.Itoa(int(n))
		}
		proto := h.Protocol
		if proto == "icmpv6" {
			proto = "ipv6-icmp" // the name Proxmox knows it by
		}
		out = append(out, proxmox.HostRule{Proto: proto, Dport: strings.Join(ports, ",")})
	}
	return out
}

// tenantsOfEnvironment lists the Tenants of an environment.
func (r *TenantReconciler) tenantsOfEnvironment(ctx context.Context, o client.Object) []ctrl.Request {
	var l kurnikv1.TenantList
	if err := r.List(ctx, &l); err != nil {
		logf.FromContext(ctx).Error(err, "listing tenants")
		return nil
	}
	var reqs []ctrl.Request
	for _, t := range l.Items {
		if t.Spec.EnvironmentName == o.GetName() {
			reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKey{Name: t.Name}})
		}
	}
	return reqs
}

// allTenants lists every Tenant.
func (r *TenantReconciler) allTenants(ctx context.Context, _ client.Object) []ctrl.Request {
	var l kurnikv1.TenantList
	if err := r.List(ctx, &l); err != nil {
		logf.FromContext(ctx).Error(err, "listing tenants")
		return nil
	}
	reqs := make([]ctrl.Request, 0, len(l.Items))
	for _, t := range l.Items {
		reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKey{Name: t.Name}})
	}
	return reqs
}

// consoleChanged passes an update of the installation ConfigMap that
// turns sign-in to the web console on or off, or changes its administrators.
var consoleChanged = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		old, okOld := e.ObjectOld.(*corev1.ConfigMap)
		now, okNow := e.ObjectNew.(*corev1.ConfigMap)
		return okOld && okNow && now.Namespace == SystemNamespace && now.Name == InstallationConfigMap &&
			(old.Data[KeyConsoleClientID] != now.Data[KeyConsoleClientID] ||
				old.Data[KeyConsoleAdminGroup] != now.Data[KeyConsoleAdminGroup])
	},
}

// firewallOnChanged passes an update of a ProxmoxEnvironment whose condition
// FirewallOn changed status.
var firewallOnChanged = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		status := func(o client.Object) metav1.ConditionStatus {
			env, ok := o.(*kurnikv1.ProxmoxEnvironment)
			if !ok {
				return ""
			}
			if c := meta.FindStatusCondition(env.Status.Conditions, ConditionFirewallOn); c != nil {
				return c.Status
			}
			return ""
		}
		return status(e.ObjectOld) != status(e.ObjectNew)
	},
}

// hostCacheVersion changes with the environment's spec (its endpoints) and
// when it is created anew under the same name: a cached entry of another
// version is read again.
func hostCacheVersion(env *kurnikv1.ProxmoxEnvironment) string {
	return fmt.Sprintf("%s/%d", env.UID, env.Generation)
}

// hostAddressTTL is how long the Proxmox hosts' addresses are reused.
const hostAddressTTL = time.Minute

// hostAddressCache keeps the Proxmox hosts' addresses per environment for
// hostAddressTTL. Errors are not kept.
type hostAddressCache struct {
	mu      sync.Mutex
	entries map[string]hostAddresses
}

type hostAddresses struct {
	version string
	addrs   []string
	at      time.Time
}

func (c *hostAddressCache) get(ctx context.Context, env, version string, now time.Time,
	read func(context.Context) ([]string, error)) ([]string, error) {
	c.mu.Lock()
	e, ok := c.entries[env]
	c.mu.Unlock()
	if ok && e.version == version && now.Sub(e.at) < hostAddressTTL && !now.Before(e.at) {
		return slices.Clone(e.addrs), nil
	}
	addrs, err := read(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]hostAddresses{}
	}
	c.entries[env] = hostAddresses{version: version, addrs: slices.Clone(addrs), at: now}
	c.mu.Unlock()
	return addrs, nil
}

// proxmoxAddresses are the addresses of the Proxmox hosts and of the API
// endpoints: the tenant's VMs may not reach them (decision 0029).
func proxmoxAddresses(ctx context.Context, px interface {
	HostAddresses(ctx context.Context) ([]string, error)
}, env *kurnikv1.ProxmoxEnvironment) ([]string, error) {
	out, err := px.HostAddresses(ctx)
	if err != nil {
		return nil, err
	}
	ends, err := endpointAddresses(ctx, net.DefaultResolver, env.Spec.Endpoint.URLs)
	if err != nil {
		return nil, err
	}
	for _, a := range ends {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ipResolver is the part of net.Resolver endpointAddresses uses.
type ipResolver interface {
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
}

// endpointAddresses resolves the endpoint URLs to host addresses.
func endpointAddresses(ctx context.Context, r ipResolver, urls []string) ([]string, error) {
	var out []string
	for _, u := range urls {
		pu, err := url.Parse(u)
		if err != nil || pu.Hostname() == "" {
			return nil, fmt.Errorf("endpoint %q is not a URL: %v", u, err)
		}
		ips, err := r.LookupIP(ctx, "ip", pu.Hostname())
		if err != nil {
			return nil, fmt.Errorf("resolving endpoint %s: %w", pu.Hostname(), err)
		}
		for _, ip := range ips {
			cidr := ip.String() + "/128"
			if v4 := ip.To4(); v4 != nil {
				cidr = v4.String() + "/32"
			}
			if !slices.Contains(out, cidr) {
				out = append(out, cidr)
			}
		}
	}
	return out, nil
}

// bootstrapStorage tells the guard which tenant holds which of the
// installation's bootstrap storages, and gives the tenant one if it has
// none yet.
func (r *TenantReconciler) bootstrapStorage(ctx context.Context, px *proxmox.Client, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant) error {
	owners, err := r.bootstrapOwners(ctx, env)
	if err != nil {
		return err
	}
	px.Guard.BootstrapOwners = owners
	if t.Status.Proxmox.BootstrapStorage != "" {
		return nil
	}
	return r.assignBootstrap(ctx, px, inst, env, t, owners)
}

// bootstrapOwners maps the installation's bootstrap storages that tenants of
// env hold to their tenants, read past the cache so that no storage is
// given twice.
func (r *TenantReconciler) bootstrapOwners(ctx context.Context, env *kurnikv1.ProxmoxEnvironment) (map[string]string, error) {
	var tenants kurnikv1.TenantList
	reader := client.Reader(r.Client)
	if r.APIReader != nil {
		reader = r.APIReader
	}
	if err := reader.List(ctx, &tenants); err != nil {
		return nil, err
	}
	owners := map[string]string{}
	for _, o := range tenants.Items {
		bs := o.Status.Proxmox.BootstrapStorage
		if o.Spec.EnvironmentName != env.Name || bs == "" {
			continue
		}
		if prev, ok := owners[bs]; ok {
			// Never give one storage to both: neither gets grants on it.
			return nil, fmt.Errorf("tenants %s and %s both name bootstrap storage %s in their status; "+
				"correct the status of the one that did not get it", prev, o.Name, bs)
		}
		owners[bs] = o.Name
	}
	return owners, nil
}

// assignBootstrap gives a tenant that has no bootstrap storage yet a free
// one of the installation's (decision 0030, point 7), emptied first, and
// records it in the status at once. A tenant made before that keeps the
// storage of its own; so does any tenant of an installation whose kurnik
// init made none.
func (r *TenantReconciler) assignBootstrap(ctx context.Context, px *proxmox.Client, inst Installation,
	env *kurnikv1.ProxmoxEnvironment, t *kurnikv1.Tenant, owners map[string]string) error {
	p := tenantPlan(inst, env, t)
	ids, err := px.StorageIDs(ctx)
	if err != nil {
		return err
	}
	shared := proxmox.SharedBootstrapStorages(inst.Prefix(), ids)
	if len(shared) == 0 || slices.Contains(ids, p.LegacyBootstrapStorage()) {
		return nil
	}
	var why []string
	for _, bs := range shared {
		if _, held := owners[bs]; held {
			continue
		}
		p.SharedBootstrap = bs
		if err := px.EmptyBootstrapStorage(ctx, p); err != nil {
			why = append(why, err.Error())
			continue
		}
		t.Status.Proxmox.BootstrapStorage = bs
		owners[bs] = t.Name
		return r.Status().Update(ctx, t)
	}
	msg := fmt.Sprintf("all %d bootstrap storages of the installation are held by tenants", len(shared))
	if len(why) > 0 {
		msg = fmt.Sprintf("no free bootstrap storage of the installation's %d could be emptied: %s",
			len(shared), strings.Join(why, "; "))
	}
	return fmt.Errorf("%s; make more with kurnik init --bootstrap-storages <number> (it keeps the existing ones), "+
		"or delete a tenant that is no longer used", msg)
}

// tenantBridges are the bridges the guard lets the tenant's grants name:
// the existing vnet the tenant was given, if any.
func tenantBridges(t *kurnikv1.Tenant) []string {
	if t.Spec.Network.ExistingVnet == "" {
		return nil
	}
	return []string{t.Spec.Network.ExistingVnet}
}

// firewallsCover fails while a VM of another tenant does not yet drop the
// tenant's subnets: each VM holds every tenant's subnets in its own firewall
// (decision 0030, point 4), and the VM firewall reconciler adds a new one.
// Once the tenant was network-ready for its current spec, it is not checked
// again: a VM cloned later is closed until its firewall is written.
func (r *TenantReconciler) firewallsCover(ctx context.Context, t *kurnikv1.Tenant) error {
	if r.Firewalls == nil {
		return nil
	}
	if c := meta.FindStatusCondition(t.Status.Conditions, "NetworkReady"); c != nil &&
		c.Status == metav1.ConditionTrue && c.ObservedGeneration == t.Generation {
		return nil
	}
	left, err := r.Firewalls.Uncovered(ctx, t.Name, subnetsOf(t))
	if err != nil {
		return err
	}
	if len(left) == 0 {
		return nil
	}
	shown := left[:min(len(left), 5)]
	return fmt.Errorf("%d VMs of other tenants do not drop this tenant's subnets yet, among them %s; kurnik "+
		"writes them within seconds, and a VM whose firewall it cannot write says why in a FirewallFailed event",
		len(left), strings.Join(shown, ", "))
}
