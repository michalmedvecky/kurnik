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

package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Stable reasons that start every quota warning and refusal (console
// contract, section 5), so a console can tell them apart and translate them.
const (
	reasonOverQuota       = "[OverQuota]"
	reasonReservation     = "[Reservation]"
	reasonInvalidTopology = "[InvalidTopology]"
	reasonTenantNotFound  = "[TenantNotFound]"
	reasonChangePending   = "[ChangePending]"
	reasonTooManyWaiting  = "[TooManyWaiting]"
)

// tenantOf returns the Tenant whose namespace ns is, or nil when ns belongs
// to no tenant.
func (p ClusterPause) tenantOf(ctx context.Context, ns string) (*kurnikv1.Tenant, error) {
	if p.Reader == nil {
		return nil, errors.New("the quota webhook has no API reader")
	}
	var n corev1.Namespace
	if err := p.Reader.Get(ctx, client.ObjectKey{Name: ns}, &n); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	name := n.Labels[controller.LabelTenant]
	if name == "" || controller.TenantNamespace(name) != ns {
		return nil, nil
	}
	var t kurnikv1.Tenant
	if err := p.Reader.Get(ctx, client.ObjectKey{Name: name}, &t); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

// reservedByOthers sums what the namespace's other granted clusters reserve.
func (p ClusterPause) reservedByOthers(ctx context.Context, ns, self string) (kurnikv1.Quota, error) {
	all := &unstructured.UnstructuredList{}
	all.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	all.SetKind("ClusterList")
	if err := p.Reader.List(ctx, all, client.InNamespace(ns)); err != nil {
		return kurnikv1.Quota{}, err
	}
	return controller.ReservedByOthers(all.Items, self), nil
}

// minWaiting is how many clusters any tenant may have waiting for its quota.
const minWaiting = 10

// checkWaiting refuses a new cluster of a tenant that has too many clusters
// waiting for its quota already: twice as many as it may have running, or
// minWaiting when that is more. A waiting cluster reserves nothing, so without
// a limit a tenant could fill the management cluster with them. A waiting
// cluster being deleted counts until it is gone: its owner can hold it with a
// finalizer. Clusters created at the same moment may each fit and together
// pass the limit; every later one is refused. name exists already when a
// create of it is about to fail with AlreadyExists, which says more.
func (p ClusterPause) checkWaiting(ctx context.Context, ns, name string) (string, error) {
	t, err := p.tenantOf(ctx, ns)
	if err != nil || t == nil {
		return "", err
	}
	all := &unstructured.UnstructuredList{}
	all.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	all.SetKind("ClusterList")
	if err := p.Reader.List(ctx, all, client.InNamespace(ns)); err != nil {
		return "", err
	}
	waiting := 0
	for _, c := range all.Items {
		if name != "" && c.GetName() == name {
			return "", nil
		}
		if c.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
			waiting++
		}
	}
	limit := max(minWaiting, 2*min(t.Spec.Quota.Clusters, math.MaxInt/2))
	if waiting < limit {
		return "", nil
	}
	return fmt.Sprintf("%s Cluster %q was not created: tenant %q has %d clusters waiting already, and at most %d may "+
		"wait. Delete some that wait (those without granted: true in kubectl get tenant %s -o "+
		"jsonpath='{.status.clusters}'), or ask a platform administrator to raise the tenant's quota so that they start.",
		reasonTooManyWaiting, name, t.Name, waiting, limit, t.Name), nil
}

// checkGrowth decides an update of a granted cluster (console contract,
// C6). It returns the raised reservation to write when the cluster grows and
// fits, or a refusal when it does not. Shrinks and other changes pass; the
// operator lowers the reservation once a shrink is done.
func (p ClusterPause) checkGrowth(ctx context.Context, ns string, oldU, newU *unstructured.Unstructured) (string, string, error) {
	if oldU.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
		return "", "", nil
	}
	if p.Reader == nil {
		return "", "", errors.New("the quota webhook has no API reader")
	}
	live, err := controller.LiveReplicas(ctx, p.Reader, oldU, newU)
	if err != nil {
		return "", "", err
	}
	reserved, ok := controller.Reservation(oldU)
	if !ok {
		// Only the platform writes the reservation, so it is always
		// readable; if not, fail closed: the cluster keeps what it has, and
		// anything larger is checked against the quota.
		reserved, _ = controller.WorstCase(oldU, live)
	}
	want, err := controller.WorstCase(newU, live)
	if err != nil {
		return "", fmt.Sprintf("%s Cluster %q: %s. Correct spec.topology and apply it again.",
			reasonInvalidTopology, newU.GetName(), err), nil
	}
	add, err := controller.Growth(oldU, newU, live)
	if err != nil {
		return "", "", err // WorstCase has read the same topology
	}
	// Machines of a removed or changed pool run on beside those of a new one,
	// so growth comes on top of the reservation even when the cluster's
	// largest size stays the same.
	raised := controller.Larger(controller.AddQuota(reserved, add), want)
	if !controller.Exceeds(raised, reserved) {
		return "", "", nil
	}
	if live != nil && !controller.TopologySeen(oldU) {
		// The MachineDeployments may still get the replicas of the version
		// before this one, so what they have now does not count.
		return "", fmt.Sprintf("%s Cluster %q cannot grow yet: Cluster API has not handled its last change, and a "+
			"pool without replicas keeps the number it has then. Apply the change again in a few seconds; if it is "+
			"still refused, set replicas on every pool or look at the condition TopologyReconciled of the cluster.",
			reasonChangePending, newU.GetName()), nil
	}
	t, err := p.tenantOf(ctx, ns)
	if err != nil {
		return "", "", err
	}
	if t == nil {
		// A granted cluster always has a tenant: fail closed.
		return "", fmt.Sprintf("%s Cluster %q cannot grow: the tenant of namespace %q was not found. "+
			"Ask a platform administrator to check the tenant.", reasonTenantNotFound, newU.GetName(), ns), nil
	}
	if meta.IsStatusConditionFalse(t.Status.Conditions, controller.ConditionWithinQuota) {
		return "", fmt.Sprintf("%s Cluster %q cannot grow while tenant %q has reserved more than its quota, "+
			"after clusters grew at the same moment (condition %s on the tenant). Shrink or delete a cluster "+
			"first, or ask a platform administrator to raise the tenant's quota.",
			reasonOverQuota, newU.GetName(), t.Name, controller.ConditionWithinQuota), nil
	}
	others, err := p.reservedByOthers(ctx, ns, newU.GetName())
	if err != nil {
		return "", "", err
	}
	// Growth adds no cluster: only vCPUs, memory and disk are checked.
	grown := raised
	grown.Clusters = 0
	others.Clusters = 0
	if overQuota(others, grown, t.Spec.Quota.Quota) != "" {
		return "", fmt.Sprintf("%s Cluster %q cannot grow: with the machines it still has it would reserve %s, but tenant %q "+
			"can give it at most %s. Lower the replicas, the node sizes, the autoscaler maximum or a pool's maxSurge, or ask a "+
			"platform administrator to raise the tenant's quota. After a shrink or the removal of a pool, its quota "+
			"is free again once its machines are gone.",
			reasonOverQuota, newU.GetName(), amounts(raised), t.Name, atMost(others, grown, t.Spec.Quota.Quota)), nil
	}
	b, err := json.Marshal(raised)
	return string(b), "", err
}

// createWarnings tells the creator of a cluster what it will reserve and,
// when it does not fit, that it will wait (console contract, C6). A dry run
// returns the same warnings, so a console can ask before it creates.
func (p ClusterPause) createWarnings(ctx context.Context, ns string, u *unstructured.Unstructured) ([]string, error) {
	t, err := p.tenantOf(ctx, ns)
	if err != nil || t == nil {
		return nil, err
	}
	want, err := controller.WorstCase(u, nil)
	if err != nil {
		return []string{fmt.Sprintf("%s Cluster %q will not start: %s. Correct spec.topology and apply it again.",
			reasonInvalidTopology, u.GetName(), err)}, nil
	}
	others, err := p.reservedByOthers(ctx, ns, u.GetName())
	if err != nil {
		return nil, err
	}
	left := remaining(others, t.Spec.Quota.Quota)
	out := []string{fmt.Sprintf("%s Cluster %q reserves %s at its largest; tenant %q has %s left.",
		reasonReservation, u.GetName(), amounts(want), t.Name, amounts(left))}
	if over := overQuota(others, want, t.Spec.Quota.Quota); over != "" {
		out = append(out, fmt.Sprintf("%s Cluster %q will wait, paused, until it fits: tenant %q has %s. "+
			"Lower the replicas, the node sizes, the autoscaler maximum or a pool's maxSurge, delete another cluster, or ask a "+
			"platform administrator to raise the tenant's quota.", reasonOverQuota, u.GetName(), t.Name, over))
	}
	return out, nil
}

// overQuota describes each amount where others plus want exceeds the quota,
// as "<left> of <amount> left", or returns "".
func overQuota(others, want, quota kurnikv1.Quota) string {
	var over []string
	check := func(unit string, o, w, q int) {
		if exceeds(o, w, q) {
			over = append(over, fmt.Sprintf("%d %s left of %d", max(q-o, 0), unit, q))
		}
	}
	check("vCPUs", others.VCPUs, want.VCPUs, quota.VCPUs)
	check("GiB of memory", others.MemoryGiB, want.MemoryGiB, quota.MemoryGiB)
	check("GiB of disk", others.DiskGiB, want.DiskGiB, quota.DiskGiB)
	check("clusters", others.Clusters, want.Clusters, quota.Clusters)
	return strings.Join(over, ", ")
}

// atMost describes, for each amount the growth exceeds, the most the cluster
// can have: the quota less what the tenant's other clusters reserve.
func atMost(others, want, quota kurnikv1.Quota) string {
	var out []string
	check := func(unit string, o, w, q int) {
		if exceeds(o, w, q) {
			out = append(out, fmt.Sprintf("%d %s (quota %d, other clusters %d)", max(q-o, 0), unit, q, o))
		}
	}
	check("vCPUs", others.VCPUs, want.VCPUs, quota.VCPUs)
	check("GiB of memory", others.MemoryGiB, want.MemoryGiB, quota.MemoryGiB)
	check("GiB of disk", others.DiskGiB, want.DiskGiB, quota.DiskGiB)
	return strings.Join(out, ", ")
}

// exceeds reports whether others plus want is more than the quota, without
// adding them: a sum could overflow and wrap to an amount that fits.
func exceeds(others, want, quota int) bool { return controller.OverQuota(others, want, quota) }

// remaining is what the quota has left after others.
func remaining(others, quota kurnikv1.Quota) kurnikv1.Quota {
	return kurnikv1.Quota{VCPUs: max(quota.VCPUs-others.VCPUs, 0), MemoryGiB: max(quota.MemoryGiB-others.MemoryGiB, 0),
		DiskGiB: max(quota.DiskGiB-others.DiskGiB, 0), Clusters: max(quota.Clusters-others.Clusters, 0)}
}

// amounts writes vCPUs, memory and disk in the order the console relies on.
func amounts(q kurnikv1.Quota) string {
	return fmt.Sprintf("%d vCPUs, %d GiB of memory and %d GiB of disk", q.VCPUs, q.MemoryGiB, q.DiskGiB)
}
