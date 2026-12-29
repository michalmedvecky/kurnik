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
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// Annotations the platform keeps on a Cluster.
const (
	AnnotationGranted        = "kurnik.run/granted"
	AnnotationReserved       = "kurnik.run/reserved"
	AnnotationControllerVMID = "kurnik.run/controller-vmid"
	AnnotationRefused        = "kurnik.run/refused"
	// AnnotationPausedByPlatform marks a pause set by the admission webhook.
	AnnotationPausedByPlatform = "kurnik.run/paused-by-platform"
	// AnnotationOIDC marks a variable oidc the platform set; the webhook puts
	// it back when an apply of the owner's file drops it.
	AnnotationOIDC   = "kurnik.run/oidc"
	OIDCFromPlatform = "platform"
	// AnnotationAllowNativeRouting on a Tenant, set by an admin, lets the
	// tenant's clusters set the class variable nativeRouting (decision 0026).
	AnnotationAllowNativeRouting = "kurnik.run/allow-native-routing"
	// VariableNativeRouting is the class variable that turns the tunnel off.
	VariableNativeRouting    = "nativeRouting"
	defaultLoadBalancerCount = 2
)

var (
	gvkIPClaim   = schema.GroupVersionKind{Group: groupIPAM, Version: versionV1beta2, Kind: "IPAddressClaim"}
	gvkIPAddress = schema.GroupVersionKind{Group: groupIPAM, Version: versionV1beta2, Kind: "IPAddress"}
)

// Size of one machine, as the class variables give it.
type Size struct {
	VCPUs     int `json:"vcpus"`
	MemoryGiB int `json:"memoryGiB"`
	DiskGiB   int `json:"diskGiB"`
}

// ClusterReconciler grants a tenant's Cluster: checks quota, claims addresses,
// writes the platform values (variable `kurnik`) and unpauses it.
type ClusterReconciler struct {
	client.Client
	// APIReader reads past the cache. Allocations (quota, controller VMIDs)
	// must see the grants this controller has just written. This holds only
	// with one reconcile at a time (the default); raising
	// MaxConcurrentReconciles needs a conflict check on the Tenant first.
	APIReader client.Reader
	Recorder  record.EventRecorder
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile grants one Cluster, then writes what the tenant's clusters
// reserve into the Tenant's status.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: req.Namespace}, &ns); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	tenantName := ns.Labels[LabelTenant]
	if tenantName == "" || TenantNamespace(tenantName) != req.Namespace {
		return ctrl.Result{}, nil
	}
	res, err := r.grant(ctx, req, tenantName)
	if uerr := r.writeUsage(ctx, tenantName, req.Namespace); uerr != nil && err == nil {
		return ctrl.Result{}, uerr
	}
	return res, err
}

func (r *ClusterReconciler) grant(ctx context.Context, req ctrl.Request, tenantName string) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !c.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, r.releaseDeleted(ctx, c)
	}
	if c.GetAnnotations()[AnnotationGranted] == valueTrue {
		return r.keepGranted(ctx, c, tenantName)
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return ctrl.Result{RequeueAfter: 15 * time.Second}, client.IgnoreNotFound(err)
	}
	if !condTrue(t.Status.Conditions, "Ready") {
		return r.refuse(ctx, c, "TenantNotReady", fmt.Sprintf("tenant %s is not ready yet", t.Name), 15*time.Second)
	}
	var env kurnikv1.ProxmoxEnvironment
	if err := r.Get(ctx, client.ObjectKey{Name: t.Spec.EnvironmentName}, &env); err != nil {
		return ctrl.Result{}, err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	if reason, msg := installationRefusal(c, inst, &t); reason != "" {
		return r.refuse(ctx, c, reason, msg, time.Minute)
	}
	// Quota: the worst case of this cluster plus what is granted already. A
	// cluster not granted yet has no machines.
	want, err := worstCase(c, nil)
	if err != nil {
		return r.refuse(ctx, c, "InvalidTopology", err.Error(), 0)
	}
	if _, reason, msg, err := r.decide(ctx, c, &t, want); err != nil || reason != "" {
		if err != nil {
			return ctrl.Result{}, err
		}
		return r.refuse(ctx, c, reason, msg, time.Minute)
	}

	// Addresses, claimed from the tenant's pools; never sliced in advance.
	endpoint, ready, err := r.claimEndpoint(ctx, c, inst)
	if err != nil || !ready {
		return ctrl.Result{RequeueAfter: 3 * time.Second}, err
	}
	lbs, ready, err := r.claimLoadBalancers(ctx, c, &t)
	if err != nil || !ready {
		return ctrl.Result{RequeueAfter: 3 * time.Second}, err
	}

	// Decide again: other clusters may have been granted while this one
	// waited for its addresses. Nothing waits between here and the Update.
	controllerVMID, reason, msg, err := r.decide(ctx, c, &t, want)
	if err != nil {
		return ctrl.Result{}, err
	}
	if reason != "" {
		return r.refuse(ctx, c, reason, msg, time.Minute)
	}

	sub := t.Spec.Network.Subnets[0]
	prefix, _ := strconv.Atoi(strings.SplitN(sub.CIDR, "/", 2)[1])
	dns := orElse(t.Spec.Network.DNSServers, env.Spec.Network.DNSServers)
	nodes := orElse(env.Spec.Nodes, env.Status.Nodes)
	machines := t.Status.Proxmox.MachineVMIDs
	network := map[string]any{"bridge": t.Status.Proxmox.Vnet, "gateway": sub.Gateway, "prefix": int64(prefix),
		"nodeAddressPool": PoolNodes}
	if invalid, err := r.addNodePrefixes(ctx, c, network, sub.Addresses, append([]string{endpoint}, lbs...)); err != nil {
		return ctrl.Result{}, err
	} else if invalid != nil {
		return r.refuse(ctx, c, "InvalidNetwork", invalid.Error()+
			fmt.Sprintf("; a platform administrator corrects spec.network.subnets[0].addresses of Tenant %s", t.Name), time.Minute)
	}
	value := map[string]any{
		"environmentName":       env.Name,
		"proxmoxPool":           t.Status.Proxmox.Pool,
		"vmidRange":             map[string]any{"start": int64(machines.Start), "end": int64(machines.End)},
		"controllerVMID":        int64(controllerVMID),
		"network":               network,
		"credentialsSecret":     SecretName("capmox"),
		"controlPlaneEndpoint":  endpoint,
		"loadBalancerAddresses": toAny(lbs),
		"dnsServers":            toAny(dns),
		"allowedNodes":          toAny(nodes),
		"storage":               toAny(t.Spec.Storage),
		"tags":                  toAny([]string{installationTag(inst.ID)}),
	}
	if ok, err := r.giveHostedPorts(ctx, c, value); err != nil {
		return ctrl.Result{}, err
	} else if !ok {
		return r.refuse(ctx, c, "NoHostedPort", fmt.Sprintf("the installation runs %d hosted clusters, the most its "+
			"ports allow; delete one, or use a class standard-*", HostedClusters), time.Minute)
	}
	// Before the Cluster changes locally: clearRefusal reads the platform's
	// pause annotation and spec.paused.
	if err := errors.Join(r.ensureRestoreScript(ctx, c), r.clearRefusal(ctx, c)); err != nil {
		return ctrl.Result{}, err
	}
	if err := writePlatformValue(c, value); err != nil {
		return ctrl.Result{}, err
	}
	platformOIDC, err := r.setPlatformOIDC(ctx, c, inst, &t)
	if err != nil {
		return ctrl.Result{}, err
	}
	reserved, _ := json.Marshal(want)
	ann := c.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnotationGranted] = valueTrue
	ann[AnnotationReserved] = string(reserved)
	ann[AnnotationControllerVMID] = strconv.Itoa(controllerVMID)
	if platformOIDC {
		ann[AnnotationOIDC] = OIDCFromPlatform
	}
	delete(ann, AnnotationRefused)
	c.SetAnnotations(ann)
	setGrantLabels(c, t.Name)
	if ann[AnnotationPausedByPlatform] == valueTrue {
		_ = unstructured.SetNestedField(c.Object, false, "spec", "paused")
		delete(ann, AnnotationPausedByPlatform)
		c.SetAnnotations(ann)
	}
	if err := r.Update(ctx, c); err != nil {
		return ctrl.Result{}, err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, "Granted", "quota reserved (%s), API address %s, controller VMID %d", reserved, endpoint, controllerVMID)
	log.Info("cluster granted", "cluster", req.NamespacedName, "endpoint", endpoint)
	return ctrl.Result{}, nil
}

// orElse returns a, or b when a is empty.
func orElse(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	return a
}

// claimEndpoint gives the address of the cluster's API server: one from the
// tenant's node pool, or the management host's for a hosted one.
func (r *ClusterReconciler) claimEndpoint(ctx context.Context, c *unstructured.Unstructured, inst Installation) (string, bool, error) {
	if Hosted(c) {
		return inst.HostedAddress, true, nil
	}
	return r.claim(ctx, c, c.GetName()+"-api", PoolNodes)
}

// setGrantLabels labels a granted Cluster with its tenant and its add-on
// set, which is named like the Cluster's class.
func setGrantLabels(c *unstructured.Unstructured, tenantName string) {
	labels := c.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	class, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	labels[LabelAddonSet] = class
	labels[LabelTenant] = tenantName
	c.SetLabels(labels)
}

// installationRefusal says why this installation cannot run the cluster as
// it is set up now.
func installationRefusal(c *unstructured.Unstructured, inst Installation, t *kurnikv1.Tenant) (reason, msg string) {
	if msg := oidcRefusal(c, inst, t); msg != "" {
		return "IdentityProviderInvalid", msg
	}
	if Hosted(c) && inst.HostedAddress == "" {
		return "HostedNotInstalled", "this installation runs no hosted control planes; use a class standard-*, " +
			"or ask a platform administrator to run kurnik init --hosted"
	}
	if Hosted(c) && strings.Contains(c.GetName(), ".") {
		return "InvalidName", "the name of a hosted cluster cannot contain a dot; make it again with another name"
	}
	return "", ""
}

// oidcRefusal says why a cluster that would get the installation's identity
// provider cannot be granted while the provider's settings are wrong.
func oidcRefusal(c *unstructured.Unstructured, inst Installation, t *kurnikv1.Tenant) string {
	if have := oidcValue(c); have != nil && have["issuerURL"] != inst.OIDCIssuer {
		return ""
	}
	if inst.OIDCErr == nil {
		return inst.SharesConsoleClient(t)
	}
	return "the installation's identity provider is not usable: " + inst.OIDCErr.Error() +
		"; a platform administrator corrects it with kurnik init --oidc-..."
}

// setPlatformOIDC gives a new cluster the installation's identity provider
// (console contract C7), unless its owner chose another, and tells whether
// it did. A cluster that names the installation's provider itself gets the
// present client ID and limit: they, or its class, may have changed while it
// waited.
func (r *ClusterReconciler) setPlatformOIDC(ctx context.Context, c *unstructured.Unstructured, inst Installation,
	t *kurnikv1.Tenant) (bool, error) {
	have := oidcValue(c)
	if inst.OIDC == nil || have != nil && have["issuerURL"] != inst.OIDC.IssuerURL {
		return false, nil
	}
	limit, err := classTakesTokenLimit(ctx, r.Client, c)
	if err != nil {
		return false, err
	}
	want := inst.OIDC.ForTenant(t).Variable(limit)
	if have == nil {
		return true, setVariable(c, VariableOIDC, want)
	}
	have["clientID"] = want["clientID"]
	if limit {
		have[FieldTokenLifetime] = want[FieldTokenLifetime]
	}
	return false, setVariable(c, VariableOIDC, have)
}

// oidcValue is the cluster's variable oidc, or nil.
func oidcValue(c *unstructured.Unstructured) map[string]any {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == VariableOIDC {
			value, _ := m["value"].(map[string]any)
			return value
		}
	}
	return nil
}

// refreshOIDC gives a cluster that moves to another class the present
// settings of its identity provider, if that is the installation's; its
// control-plane nodes are new anyway. A cluster whose owner names the same
// provider gets the client ID and the limit. What an administrator may have
// chosen for this cluster stays: a limit already set, and another provider.
// It changes only c.
func (r *ClusterReconciler) refreshOIDC(ctx context.Context, c *unstructured.Unstructured, inst Installation, tenantName string) error {
	have := oidcValue(c)
	if have == nil || inst.OIDC == nil {
		return nil
	}
	marked := c.GetAnnotations()[AnnotationOIDC] == OIDCFromPlatform
	same := have["issuerURL"] == inst.OIDC.IssuerURL
	if !marked && !same {
		return nil
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return err
	}
	limit, err := classTakesTokenLimit(ctx, r.Client, c)
	if err != nil {
		return err
	}
	want := inst.OIDC.ForTenant(&t).Variable(limit)
	old, limited := have[FieldTokenLifetime]
	switch {
	case same && marked:
		have = want
	case same:
		have["clientID"] = want["clientID"]
	}
	switch {
	case limited:
		have[FieldTokenLifetime] = old
	case limit:
		have[FieldTokenLifetime] = want[FieldTokenLifetime]
	}
	return setVariable(c, VariableOIDC, have)
}

// lowerReservation gives back quota after a shrink (console contract, C6):
// once the cluster has reached its smaller size, its reservation drops to
// its new worst case. Growth is raised by the admission webhook instead.
func (r *ClusterReconciler) lowerReservation(ctx context.Context, c *unstructured.Unstructured) (ctrl.Result, error) {
	reserved, ok := Reservation(c)
	if !ok || !settled(c) {
		return ctrl.Result{}, nil
	}
	live, err := LiveReplicas(ctx, uncached(r.APIReader, r.Client), c)
	if err != nil {
		return ctrl.Result{}, err
	}
	want, err := worstCase(c, live)
	if err != nil || want == reserved || Exceeds(want, reserved) {
		return ctrl.Result{}, nil
	}
	// The status counts machines, not their sizes, and may still be from
	// before the shrink reached the worker pools: ask the machines.
	fit, err := r.machinesFit(ctx, c, live)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !fit {
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	b, _ := json.Marshal(want)
	// The optimistic lock fails the patch when the cluster changed since it
	// was read (a growth back, a raise by the webhook); the retry then reads
	// the new generation, which is not settled.
	patch := client.MergeFromWithOptions(c.DeepCopy(), client.MergeFromWithOptimisticLock{})
	ann := c.GetAnnotations()
	ann[AnnotationReserved] = string(b)
	c.SetAnnotations(ann)
	if err := r.Patch(ctx, c, patch); err != nil {
		return ctrl.Result{}, err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, "ReservationLowered", "quota reserved lowered to %s after the cluster shrank", b)
	return ctrl.Result{}, nil
}

// Settled reports whether nothing is being rolled out in the cluster.
func Settled(c *unstructured.Unstructured) bool { return settled(c) }

// settled reports whether Cluster API has brought the cluster to its
// current spec: control plane and workers at their desired replicas, all of
// them up to date, so no larger machine of the old spec is left.
func settled(c *unstructured.Unstructured) bool {
	if g, _, _ := unstructured.NestedInt64(c.Object, "status", "observedGeneration"); g != c.GetGeneration() {
		return false
	}
	// The topology controller has written this generation to the control
	// plane and the pools. It is not the controller that sets
	// status.observedGeneration, and it does nothing on a paused cluster.
	if paused, _, _ := unstructured.NestedBool(c.Object, "spec", "paused"); paused || !topologyReconciled(c) {
		return false
	}
	if _, found, _ := unstructured.NestedMap(c.Object, "status", "controlPlane"); !found {
		return false
	}
	for _, part := range []string{"controlPlane", "workers"} {
		desired, _, _ := unstructured.NestedInt64(c.Object, "status", part, "desiredReplicas")
		have, _, _ := unstructured.NestedInt64(c.Object, "status", part, "replicas")
		upToDate, _, _ := unstructured.NestedInt64(c.Object, "status", part, "upToDateReplicas")
		if have != desired || upToDate != desired {
			return false
		}
	}
	return true
}

// topologyReconciled reports whether the Cluster's condition
// TopologyReconciled is true for its current generation.
func topologyReconciled(c *unstructured.Unstructured) bool {
	status, current := topologyCondition(c)
	return current && status == string(metav1.ConditionTrue)
}

// topologyCondition returns the status of the Cluster's condition
// TopologyReconciled and whether it is of the current generation.
func topologyCondition(c *unstructured.Unstructured) (status string, current bool) {
	conds, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	for _, x := range conds {
		if m, ok := x.(map[string]any); ok && m["type"] == "TopologyReconciled" {
			g, _, _ := unstructured.NestedInt64(m, "observedGeneration")
			status, _ = m["status"].(string)
			return status, g == c.GetGeneration()
		}
	}
	return "", false
}

// machinesFit reports whether every machine of the cluster, those being
// deleted included as their VMs still exist, is one its Cluster reserves: of a
// part it still has, no larger than that part's size, and no more of them than
// the part can have. A total over the cluster would not do: machines of a
// removed pool would fit into what another pool reserves but does not use yet.
func (r *ClusterReconciler) machinesFit(ctx context.Context, c *unstructured.Unstructured, live map[string]int) (bool, error) {
	parts, err := clusterParts(c, live)
	if err != nil {
		return false, err
	}
	left := make(map[string]*clusterPart, len(parts))
	for _, p := range parts {
		left[p.pool] = &p
	}
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkProxmoxMachine.GroupVersion().WithKind("ProxmoxMachineList"))
	if err := uncached(r.APIReader, r.Client).List(ctx, l, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return false, fmt.Errorf("listing the machines of cluster %s: %w", c.GetName(), err)
	}
	for _, m := range l.Items {
		// Cluster API labels a machine as the control plane's or a pool's.
		// Labels of the topology's metadata reach the machines too, so one
		// with both labels, or with neither, is of no part.
		pool, worker := m.GetLabels()[labelDeploymentName]
		if _, controlPlane := m.GetLabels()[labelControlPlane]; controlPlane == worker {
			return false, nil
		}
		p := left[pool]
		if p == nil || p.machines == 0 {
			return false, nil
		}
		p.machines--
		// The class sets the cores, memory and boot disk of every machine;
		// CAPMOX's default is one socket.
		sockets, found, _ := unstructured.NestedInt64(m.Object, "spec", "numSockets")
		if !found {
			sockets = 1
		}
		cores, _, _ := unstructured.NestedInt64(m.Object, "spec", "numCores")
		mem, _, _ := unstructured.NestedInt64(m.Object, "spec", "memoryMiB")
		disk, _, _ := unstructured.NestedInt64(m.Object, "spec", "disks", "bootVolume", "sizeGb")
		if int(sockets*cores) > p.size.VCPUs || int((mem+1023)/1024) > p.size.MemoryGiB || int(disk) > p.size.DiskGiB {
			return false, nil
		}
	}
	return true, nil
}

// releaseDeleted ends what the platform paused of a Cluster being deleted.
func (r *ClusterReconciler) releaseDeleted(ctx context.Context, c *unstructured.Unstructured) error {
	if err := errors.Join(r.releaseMoving(ctx, c), r.releaseRestoring(ctx, c)); err != nil {
		return err
	}
	return r.releaseRefused(ctx, c)
}

// releaseRefused unpauses a Cluster being deleted that was never granted,
// whoever paused it: Cluster API does not delete a paused Cluster, this one
// has nothing on Proxmox, and its owner may not unpause it.
func (r *ClusterReconciler) releaseRefused(ctx context.Context, c *unstructured.Unstructured) error {
	paused, _, _ := unstructured.NestedBool(c.Object, "spec", "paused")
	if !paused || c.GetAnnotations()[AnnotationGranted] == valueTrue {
		return nil
	}
	patch := client.MergeFrom(c.DeepCopy())
	_ = unstructured.SetNestedField(c.Object, false, "spec", "paused")
	return r.Patch(ctx, c, patch)
}

const reasonNoControllerVMID = "NoControllerVMID"

// decide checks the quota and picks a free controller VMID against the
// clusters granted so far, read from the API server (not the cache). It
// returns a refusal reason and message, or the VMID.
func (r *ClusterReconciler) decide(ctx context.Context, c *unstructured.Unstructured, t *kurnikv1.Tenant, want kurnikv1.Quota) (int, string, string, error) {
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	if err := uncached(r.APIReader, r.Client).List(ctx, all, client.InNamespace(c.GetNamespace())); err != nil {
		return 0, "", "", err
	}
	granted, usedVMIDs := grantedSoFar(all.Items, c.GetName())
	hard := t.Spec.Quota.Quota
	var over []string
	check := func(what string, g, w, h int) {
		if OverQuota(g, w, h) {
			over = append(over, fmt.Sprintf("%s: %d granted + %d asked > %d", what, g, w, h))
		}
	}
	check("vcpus", granted.VCPUs, want.VCPUs, hard.VCPUs)
	check("memoryGiB", granted.MemoryGiB, want.MemoryGiB, hard.MemoryGiB)
	check("diskGiB", granted.DiskGiB, want.DiskGiB, hard.DiskGiB)
	check("clusters", granted.Clusters, 1, hard.Clusters)
	if len(over) > 0 {
		return 0, "OverQuota", "over the quota of tenant " + t.Name + " (" + strings.Join(over, "; ") +
			"); lower replicas or sizes, or ask for a larger quota", nil
	}
	// A deleted cluster's VMID still owns the volumes that stayed.
	var retained kurnikv1.RetainedVolumeList
	if err := uncached(r.APIReader, r.Client).List(ctx, &retained, client.InNamespace(c.GetNamespace())); err != nil {
		return 0, "", "", err
	}
	for i := range retained.Items {
		id, _ := proxmox.VolumeOwner(retained.Items[i].Status.VolumeID)
		usedVMIDs[id] = true
	}
	for _, id := range t.Status.Proxmox.HeldControllerVMIDs {
		usedVMIDs[id] = true
	}
	if cr := t.Status.Proxmox.ControllerVMIDs; cr != nil {
		for id := cr.Start; id <= cr.End; id++ {
			if !usedVMIDs[id] {
				return id, "", "", nil
			}
		}
	}
	if len(retained.Items) > 0 {
		return 0, reasonNoControllerVMID, "the tenant has no free controller VMID: a tenant has 10, one for each cluster and for " +
			"each deleted cluster with retained volumes. Delete the retained volumes you no longer need: kubectl -n " +
			c.GetNamespace() + " get retainedvolumes", nil
	}
	if held := t.Status.Proxmox.HeldControllerVMIDs; len(held) > 0 {
		return 0, reasonNoControllerVMID, fmt.Sprintf("the tenant has no free controller VMID: Proxmox still has VMs or volumes on %v, which "+
			"belong to no cluster. A platform administrator finds more in the tenant's condition %s", held, ConditionVolumesAccounted), nil
	}
	return 0, reasonNoControllerVMID, "the tenant has no free controller VMID", nil
}

// grantedSoFar sums the reservations of the namespace's granted clusters,
// other than self, and collects their controller VMIDs.
func grantedSoFar(clusters []unstructured.Unstructured, self string) (kurnikv1.Quota, map[int]bool) {
	var granted kurnikv1.Quota
	used := map[int]bool{}
	for _, o := range clusters {
		if o.GetName() == self || o.GetAnnotations()[AnnotationGranted] != valueTrue {
			continue
		}
		var q kurnikv1.Quota
		_ = json.Unmarshal([]byte(o.GetAnnotations()[AnnotationReserved]), &q)
		granted.VCPUs = addCapped(granted.VCPUs, q.VCPUs)
		granted.MemoryGiB = addCapped(granted.MemoryGiB, q.MemoryGiB)
		granted.DiskGiB = addCapped(granted.DiskGiB, q.DiskGiB)
		granted.Clusters = addCapped(granted.Clusters, 1)
		if id, err := strconv.Atoi(o.GetAnnotations()[AnnotationControllerVMID]); err == nil {
			used[id] = true
		}
	}
	return granted, used
}

func (r *ClusterReconciler) refuse(ctx context.Context, c *unstructured.Unstructured, reason, msg string, after time.Duration) (ctrl.Result, error) {
	ann := c.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	if ann[AnnotationRefused] != reason+": "+msg {
		ann[AnnotationRefused] = reason + ": " + msg
		c.SetAnnotations(ann)
		if err := r.Update(ctx, c); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return ctrl.Result{}, err
		}
		r.Recorder.Event(c, corev1.EventTypeWarning, reason, msg)
	}
	if err := r.showRefusal(ctx, c, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// claim returns the address of an IPAddressClaim owned by the cluster.
func (r *ClusterReconciler) claim(ctx context.Context, c *unstructured.Unstructured, name, pool string) (string, bool, error) {
	cl := &unstructured.Unstructured{}
	cl.SetGroupVersionKind(gvkIPClaim)
	err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: name}, cl)
	if apierrors.IsNotFound(err) {
		cl.SetNamespace(c.GetNamespace())
		cl.SetName(name)
		// No spec.clusterName and no cluster-name label: the IPAM provider
		// skips claims of a paused Cluster, and the Cluster stays paused until
		// its addresses are known. The owner reference still ties the claim
		// to the Cluster's life.
		cl.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster, Name: c.GetName(), UID: c.GetUID(),
		}})
		_ = unstructured.SetNestedField(cl.Object, map[string]any{
			"apiGroup": groupIPAM, fieldKind: "InClusterIPPool", "name": pool,
		}, "spec", "poolRef")
		return "", false, r.Create(ctx, cl)
	}
	if err != nil {
		return "", false, err
	}
	addr, _, _ := unstructured.NestedString(cl.Object, "status", "addressRef", "name")
	if addr == "" {
		return "", false, nil
	}
	ip := &unstructured.Unstructured{}
	ip.SetGroupVersionKind(gvkIPAddress)
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: addr}, ip); err != nil {
		return "", false, client.IgnoreNotFound(err)
	}
	a, _, _ := unstructured.NestedString(ip.Object, "spec", "address")
	return a, a != "", nil
}

func toAny(s []string) []any {
	out := make([]any, 0, len(s))
	for _, x := range s {
		out = append(out, x)
	}
	return out
}

func setVariable(c *unstructured.Unstructured, name string, value map[string]any) error {
	vars, _, err := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	if err != nil {
		return err
	}
	out := make([]any, 0, len(vars)+1)
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == name {
			continue
		}
		out = append(out, v)
	}
	out = append(out, map[string]any{"name": name, "value": value})
	return unstructured.SetNestedSlice(c.Object, out, "spec", "topology", "variables")
}

// variable decodes the value of the named topology variable into into; it
// leaves into as it is when the variable is missing or does not decode.
func variable(vars []any, name string, into any) {
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == name {
			b, _ := json.Marshal(m["value"])
			_ = json.Unmarshal(b, into)
			return
		}
	}
}

// claimLoadBalancers claims the cluster's LoadBalancer addresses, when the
// tenant has a pool for them.
func (r *ClusterReconciler) claimLoadBalancers(ctx context.Context, c *unstructured.Unstructured,
	t *kurnikv1.Tenant) ([]string, bool, error) {
	if len(t.Spec.Network.Subnets[0].LoadBalancerAddresses) == 0 {
		return nil, true, nil
	}
	var lbs []string
	for i := range defaultLoadBalancerCount {
		a, ok, err := r.claim(ctx, c, fmt.Sprintf("%s-lb-%d", c.GetName(), i), PoolLoadBalancers)
		if err != nil || !ok {
			return nil, false, err
		}
		lbs = append(lbs, a)
	}
	return lbs, true, nil
}

// keepGranted maintains a granted cluster: its move to another class while
// there is one, else its node prefixes and its reservation.
func (r *ClusterReconciler) keepGranted(ctx context.Context, c *unstructured.Unstructured, tenantName string) (ctrl.Result, error) {
	if m, err := ReadEtcdRestore(c); err != nil || m != nil {
		return ctrl.Result{}, err // the EtcdRestoreReconciler's until it is done
	}
	if move, err := ReadClassMove(c); err != nil {
		return ctrl.Result{}, err
	} else if move != nil {
		return r.moveClass(ctx, c, move, tenantName)
	}
	if err := r.refreshNodePrefixes(ctx, c, tenantName); err != nil {
		return ctrl.Result{}, err
	}
	return r.lowerReservation(ctx, c)
}

// refreshNodePrefixes writes what syncNodePrefixes changes.
func (r *ClusterReconciler) refreshNodePrefixes(ctx context.Context, c *unstructured.Unstructured, tenantName string) error {
	changed, err := r.syncNodePrefixes(ctx, c, tenantName)
	if err != nil || !changed {
		return err
	}
	return r.Update(ctx, c)
}

// syncNodePrefixes keeps kurnik.network.nodePrefixes of a granted
// cluster equal to the tenant's node pool without the cluster's own API
// endpoint and LoadBalancer addresses: the pool can grow after the grant,
// and clusters granted before the field existed lack it. It changes only c and
// tells whether it did.
func (r *ClusterReconciler) syncNodePrefixes(ctx context.Context, c *unstructured.Unstructured, tenantName string) (bool, error) {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var value map[string]any
	variable(vars, variableKurnik, &value)
	network, _ := value["network"].(map[string]any)
	endpoint, _ := value["controlPlaneEndpoint"].(string)
	if network == nil || endpoint == "" {
		return false, nil
	}
	if ok, err := classTakesNodePrefixes(ctx, r.Client, c); err != nil {
		return false, err
	} else if !ok {
		if found, err := classExists(ctx, r.Client, c); err != nil || !found {
			// A class being re-applied is not a class without the field.
			return false, err
		}
		// A class release that no longer declares the field (an earlier
		// build wrote it): Cluster API refuses every update of the cluster,
		// deletion included, until it is gone.
		return dropUndeclaredNodePrefixes(c), nil
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if len(t.Spec.Network.Subnets) == 0 {
		return false, nil
	}
	exclude := []string{endpoint}
	lbs, _ := value["loadBalancerAddresses"].([]any)
	for _, a := range lbs {
		if s, ok := a.(string); ok {
			exclude = append(exclude, s)
		}
	}
	want, err := nodePrefixes(t.Spec.Network.Subnets[0].Addresses, exclude...)
	if err != nil {
		logf.FromContext(ctx).Error(err, "node addresses of the tenant", "tenant", t.Name)
		if r.Recorder != nil {
			r.Recorder.Eventf(c, corev1.EventTypeWarning, "InvalidNetwork",
				"node addresses not updated: %v; a platform administrator corrects spec.network.subnets[0].addresses of Tenant %s",
				err, t.Name)
		}
		return false, nil
	}
	if have, _ := network["nodePrefixes"].([]any); equalStrings(have, want) {
		return false, nil
	}
	network["nodePrefixes"] = toAny(want)
	if err := setVariable(c, variableKurnik, value); err != nil {
		return false, err
	}
	return true, nil
}

// addNodePrefixes sets network.nodePrefixes, when the cluster's class
// declares it, to the node pool without the excluded addresses. It returns
// invalid when the pool does not parse.
func (r *ClusterReconciler) addNodePrefixes(ctx context.Context, c *unstructured.Unstructured, network map[string]any,
	pool, exclude []string) (invalid, err error) {
	ok, err := classTakesNodePrefixes(ctx, r.Client, c)
	if err != nil || !ok {
		return nil, err
	}
	nodeNet, invalid := nodePrefixes(pool, exclude...)
	if invalid != nil {
		return invalid, nil
	}
	network["nodePrefixes"] = toAny(nodeNet)
	return nil, nil
}

// classTakesNodePrefixes tells whether the cluster's class declares
// kurnik.network.nodePrefixes. Cluster API refuses a variable value with a
// field its class does not declare, so clusters of a class release from
// before the field (standard-v0.1.0) never get it; for them a node pool
// that does not parse is not a reason to refuse, as before the field. The
// read is a live GET unless the manager caches unstructured objects; cheap
// at today's reconcile rate.
func classTakesNodePrefixes(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (bool, error) {
	return classTakes(ctx, r, c, variableKurnik, "network", "nodePrefixes")
}

// classTakesTokenLimit tells whether the cluster's class knows the limit on a
// token's life. A class that is not there, for example while it is applied
// again, is an error, not a class without the limit.
func classTakesTokenLimit(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (bool, error) {
	if found, err := classExists(ctx, r, c); err != nil {
		return false, err
	} else if !found {
		return false, fmt.Errorf("the class of cluster %s/%s is not there", c.GetNamespace(), c.GetName())
	}
	return classTakes(ctx, r, c, VariableOIDC, FieldTokenLifetime)
}

// classTakes tells whether the cluster's class is there and declares a field
// of a variable.
func classTakes(ctx context.Context, r client.Reader, c *unstructured.Unstructured, variable string, field ...string) (bool, error) {
	name, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	ns, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "namespace")
	if name == "" {
		return false, nil
	}
	if ns == "" {
		ns = c.GetNamespace()
	}
	cc := &unstructured.Unstructured{}
	cc.SetGroupVersionKind(gvkClusterClass)
	if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cc); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return ClassDeclares(cc, variable, field...), nil
}

// ClassDeclares tells whether a ClusterClass declares a field of a variable.
func ClassDeclares(cc *unstructured.Unstructured, variable string, field ...string) bool {
	path := make([]string, 0, 2+2*len(field))
	path = append(path, "schema", "openAPIV3Schema")
	for _, f := range field {
		path = append(path, "properties", f)
	}
	vars, _, _ := unstructured.NestedSlice(cc.Object, "spec", "variables")
	for _, v := range vars {
		if m, _ := v.(map[string]any); m["name"] == variable {
			_, found, _ := unstructured.NestedMap(m, path...)
			return found
		}
	}
	return false
}

// classExists tells whether the cluster's class is there.
func classExists(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (bool, error) {
	name, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	ns, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "namespace")
	if name == "" {
		return false, nil
	}
	if ns == "" {
		ns = c.GetNamespace()
	}
	cc := &unstructured.Unstructured{}
	cc.SetGroupVersionKind(gvkClusterClass)
	if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cc); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// dropUndeclaredNodePrefixes removes kurnik.network.nodePrefixes from the
// cluster; call it only when the cluster's class does not declare the
// field. It tells whether there was one to remove.
func dropUndeclaredNodePrefixes(c *unstructured.Unstructured) bool {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var value map[string]any
	variable(vars, variableKurnik, &value)
	network, _ := value["network"].(map[string]any)
	if _, ok := network["nodePrefixes"]; !ok {
		return false
	}
	delete(network, "nodePrefixes")
	return setVariable(c, variableKurnik, value) == nil
}

// variableKurnik is the class variable only the platform writes.
const variableKurnik = "kurnik"

func equalStrings(have []any, want []string) bool {
	if len(have) != len(want) {
		return false
	}
	for i, v := range have {
		if s, _ := v.(string); s != want[i] {
			return false
		}
	}
	return true
}

// worstCase is the cluster's reservation (API contract, section 6): control
// plane plus every pool at its maximum, plus the machines a rollout adds: one
// for the control plane, maxSurge (at least one) for each pool. A hosted
// control plane has no machines and counts as a fixed amount. live is what
// LiveReplicas returns.
func worstCase(c *unstructured.Unstructured, live map[string]int) (kurnikv1.Quota, error) {
	parts, err := clusterParts(c, live)
	if err != nil {
		return kurnikv1.Quota{}, err
	}
	q := kurnikv1.Quota{Clusters: 1}
	// Sizes and counts come from the user, before any schema has checked
	// them at admission: an overflow would wrap to a reservation that fits.
	tooLarge := false
	mulAdd := func(acc *int, s, n int) {
		if n > 0 && s > (math.MaxInt-*acc)/n {
			tooLarge = true
			return
		}
		*acc += s * n
	}
	if Hosted(c) {
		q.VCPUs, q.MemoryGiB, q.DiskGiB = hostedControlPlane.VCPUs, hostedControlPlane.MemoryGiB, hostedControlPlane.DiskGiB
	}
	for _, p := range parts {
		mulAdd(&q.VCPUs, p.size.VCPUs, p.machines)
		mulAdd(&q.MemoryGiB, p.size.MemoryGiB, p.machines)
		mulAdd(&q.DiskGiB, p.size.DiskGiB, p.machines)
	}
	if tooLarge {
		return kurnikv1.Quota{}, fmt.Errorf("the sizes times the replicas add up to more than %d of vCPUs, memory or disk; lower them", math.MaxInt)
	}
	return q, nil
}

// labelControlPlane is on every machine of a control plane.
const labelControlPlane = "cluster.x-k8s.io/control-plane"

// clusterPart is the control plane (pool ""; none when hosted) or a worker pool: how many
// machines it can have, those of a rollout included, and their size.
type clusterPart struct {
	pool     string
	size     Size
	machines int
}

// clusterParts lists the control plane and the worker pools at their largest.
// live is what LiveReplicas returns.
func clusterParts(c *unstructured.Unstructured, live map[string]int) ([]clusterPart, error) {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	cp := Size{VCPUs: 2, MemoryGiB: 4, DiskGiB: 40}
	wk := Size{VCPUs: 4, MemoryGiB: 8, DiskGiB: 60}
	variable(vars, "controlPlaneSize", &cp)
	// An override for the control plane replaces the cluster-wide size.
	if ov, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "controlPlane", "variables", "overrides"); len(ov) > 0 {
		variable(ov, "controlPlaneSize", &cp)
	}
	variable(vars, "workerSize", &wk)
	cpReplicas, found, _ := unstructured.NestedInt64(c.Object, "spec", "topology", "controlPlane", "replicas")
	if !found {
		cpReplicas = 1
	}
	if cpReplicas < 1 || cp.VCPUs < 1 || cp.MemoryGiB < 1 || cp.DiskGiB < 1 {
		return nil, errors.New("the control plane needs at least 1 replica and at least 1 of each size")
	}
	if cpReplicas > maxReplicas {
		return nil, fmt.Errorf("the control plane has %d replicas; at most %d are allowed", cpReplicas, maxReplicas)
	}
	var parts []clusterPart
	if Hosted(c) {
		if cpReplicas > maxHostedReplicas {
			return nil, fmt.Errorf("a hosted control plane has 1 or %d replicas, not %d", maxHostedReplicas, cpReplicas)
		}
	} else {
		parts = append(parts, clusterPart{size: cp, machines: int(cpReplicas) + 1})
	}
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	for _, m := range mds {
		md, _ := m.(map[string]any)
		name, _ := md["name"].(string)
		n, set := poolReplicas(md)
		if !set {
			n = max(1, live[name])
		}
		if n < 0 {
			return nil, fmt.Errorf("pool %v: replicas must be at least 0", md["name"])
		}
		if meta, ok := md["metadata"].(map[string]any); ok {
			if a, ok := meta["annotations"].(map[string]any); ok {
				// The quota covers whichever is larger: the replicas now or
				// what the autoscaler may grow to. Cluster API starts a pool
				// at its min-size, even when that is above its max-size.
				for _, bound := range []string{"max-size", "min-size"} {
					s, ok := a["cluster.x-k8s.io/cluster-api-autoscaler-node-group-"+bound].(string)
					if !ok {
						continue
					}
					v, err := strconv.Atoi(s)
					if err != nil || v < 0 {
						return nil, fmt.Errorf("pool %v: %s %q is not a whole number of at least 0", md["name"], bound, s)
					}
					n = max(n, v)
				}
			}
		}
		if n < 0 {
			return nil, fmt.Errorf("pool %v: replicas must be at least 0", md["name"])
		}
		if n > maxReplicas {
			return nil, fmt.Errorf("pool %v: %d replicas (the largest of replicas and the autoscaler's min-size and max-size); at most %d are allowed", md["name"], n, maxReplicas)
		}
		s := wk
		if vs, ok := md["variables"].(map[string]any); ok {
			if ov, ok := vs["overrides"].([]any); ok {
				variable(ov, "workerSize", &s)
			}
		}
		if s.VCPUs < 1 || s.MemoryGiB < 1 || s.DiskGiB < 1 {
			return nil, fmt.Errorf("pool %v: workerSize must be at least 1 of each", md["name"])
		}
		surge, err := rolloutSurge(md, n)
		if err != nil {
			return nil, fmt.Errorf("pool %v: %w", md["name"], err)
		}
		if n > maxReplicas-surge {
			return nil, fmt.Errorf("pool %v: %d replicas and %d more during a rollout (maxSurge); at most %d are allowed",
				md["name"], n, surge, maxReplicas)
		}
		parts = append(parts, clusterPart{pool: name, size: s, machines: n + surge})
	}
	return parts, nil
}

// poolReplicas is the replicas a pool of the topology sets, and whether it
// sets them.
func poolReplicas(md map[string]any) (int, bool) {
	switch r := md["replicas"].(type) {
	case int64:
		return int(r), true
	case float64: // decoded by encoding/json rather than the API machinery
		return int(r), true
	}
	return 0, false
}

// OverQuota reports whether others plus want is more than quota, for
// amounts of at least 0, without adding them: a sum could overflow and wrap
// to an amount that fits.
func OverQuota(others, want, quota int) bool { return want > quota-others }

// addCapped adds two amounts of at least 0 (a negative one counts as 0) and
// stops at math.MaxInt instead of wrapping, so a sum is never smaller than
// what it adds up.
func addCapped(a, b int) int {
	a, b = max(a, 0), max(b, 0)
	if b > math.MaxInt-a {
		return math.MaxInt
	}
	return a + b
}

// rolloutSurge is how many machines above n a rollout of the pool may have at
// the same time: its rollout strategy's maxSurge, a number or a percentage of
// the replicas (rounded up, as Cluster API does), and at least one.
func rolloutSurge(md map[string]any, n int) (int, error) {
	v, found, _ := unstructured.NestedFieldNoCopy(md, "rollout", "strategy", "rollingUpdate", "maxSurge")
	if !found || v == nil {
		return 1, nil
	}
	tooMany := fmt.Errorf("maxSurge %v is too large; at most %d machines are allowed", v, maxReplicas)
	switch s := v.(type) {
	case int64:
		if s > maxReplicas {
			return 0, tooMany
		}
		return max(1, int(s)), nil
	case float64: // decoded by encoding/json rather than the API machinery
		if s > maxReplicas {
			return 0, tooMany
		}
		return max(1, int(math.Ceil(s))), nil
	case string:
		digits, isPercent := strings.CutSuffix(s, "%")
		p, err := strconv.ParseInt(digits, 10, 32)
		if !isPercent || err != nil {
			return 0, fmt.Errorf("maxSurge %q is neither a number nor a percentage such as 20%%", s)
		}
		// Neither factor is larger than MaxInt32, so this does not overflow.
		surge := (p*int64(n) + 99) / 100
		if surge > maxReplicas {
			return 0, tooMany
		}
		return max(1, int(surge)), nil
	}
	return 0, fmt.Errorf("maxSurge %v is neither a number nor a percentage such as 20%%", v)
}

// maxReplicas is the most replicas a control plane or pool can have: Cluster
// API counts replicas in 32 bits.
const maxReplicas = math.MaxInt32

func condTrue(conds []metav1.Condition, typ string) bool {
	for _, c := range conds {
		if c.Type == typ {
			return c.Status == metav1.ConditionTrue
		}
	}
	return false
}

// SetupWithManager sets up the controller with the Manager.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		// A changed quota may let a waiting cluster in, and changes whether
		// the tenant is within it.
		Watches(&kurnikv1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.clustersOfTenant),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// A new class release makes others older, which the tenants' status says.
		WatchesMetadata(classMetadata(), handler.EnqueueRequestsFromMapFunc(r.oneClusterPerTenant),
			builder.WithPredicates(predicate.LabelChangedPredicate{})).
		Named("cluster-grant").
		Complete(r)
}

var _ = controllerutil.AddFinalizer
