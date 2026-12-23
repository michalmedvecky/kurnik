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
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// ConditionWithinQuota on a Tenant is False while its granted clusters
// together reserve more than its quota (console contract, C6).
const ConditionWithinQuota = "WithinQuota"

// writeUsage writes the tenant's clusters, what they reserve and whether the
// total is within the quota into the Tenant's status (console contract, C1,
// C2). It reads past the cache, like decide, so it sees grants just written.
func (r *ClusterReconciler) writeUsage(ctx context.Context, tenantName, ns string) error {
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	reader := uncached(r.APIReader, r.Client)
	if err := reader.List(ctx, all, client.InNamespace(ns)); err != nil {
		return err
	}
	newest, err := newestClasses(ctx, r.Client)
	if err != nil {
		return err
	}
	clusters, reserved := tenantClusters(all.Items, newest)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var t kurnikv1.Tenant
		if err := reader.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
			return client.IgnoreNotFound(err)
		}
		before := t.DeepCopy()
		t.Status.Clusters = clusters
		if t.Status.Usage == nil {
			t.Status.Usage = &kurnikv1.TenantUsage{}
		}
		// Only reserved: measured belongs to the tenant controller.
		t.Status.Usage.Reserved = reserved
		ok, msg := withinQuota(t.Name, reserved, t.Spec.Quota.Quota)
		reason := "WithinQuota"
		if !ok {
			reason = "OverQuota"
		}
		setCond(&t.Status.Conditions, t.Generation, ConditionWithinQuota, ok, reason, msg)
		if equality.Semantic.DeepEqual(before.Status, t.Status) {
			return nil
		}
		// The optimistic lock keeps the tenant controller's conditions:
		// a conflict reads the Tenant again.
		return r.Status().Patch(ctx, &t, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
}

// tenantClusters lists the clusters of a tenant namespace by name, with the
// sum of what the granted ones reserve. newest is what newestClasses returns.
func tenantClusters(items []unstructured.Unstructured, newest map[string]string) ([]kurnikv1.TenantClusterStatus, kurnikv1.Quota) {
	reserved, _ := grantedSoFar(items, "")
	out := make([]kurnikv1.TenantClusterStatus, 0, len(items))
	for _, c := range items {
		ann := c.GetAnnotations()
		s := kurnikv1.TenantClusterStatus{Name: c.GetName(), Granted: ann[AnnotationGranted] == valueTrue}
		s.Class, _, _ = unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
		if n := newest[s.Class]; n != s.Class {
			s.NewerClass = n
		}
		if s.Granted {
			var q kurnikv1.Quota
			if json.Unmarshal([]byte(ann[AnnotationReserved]), &q) == nil {
				s.Reserved = &q
			}
			s.ControllerVMID, _ = strconv.Atoi(ann[AnnotationControllerVMID])
		}
		if refused := ann[AnnotationRefused]; refused != "" {
			s.Reason, s.Message, _ = strings.Cut(refused, ": ")
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b kurnikv1.TenantClusterStatus) int { return strings.Compare(a.Name, b.Name) })
	return out, reserved
}

// withinQuota says whether reserved fits the quota and, when it does not,
// why and what to do (conventions, section 7). The message is read by the
// tenant's owners and names no other tenant.
func withinQuota(tenant string, reserved, quota kurnikv1.Quota) (bool, string) {
	var over []string
	check := func(what string, r, q int) {
		if r > q {
			over = append(over, fmt.Sprintf("%d %s of %d", r, what, q))
		}
	}
	check("vCPUs", reserved.VCPUs, quota.VCPUs)
	check("GiB of memory", reserved.MemoryGiB, quota.MemoryGiB)
	check("GiB of disk", reserved.DiskGiB, quota.DiskGiB)
	check("clusters", reserved.Clusters, quota.Clusters)
	if len(over) == 0 {
		return true, ""
	}
	return false, fmt.Sprintf("Tenant %q has reserved more than its quota: %s. No cluster of the tenant "+
		"can grow until the total is within the quota again; shrink or delete a cluster, or ask a "+
		"platform administrator to raise the quota.", tenant, strings.Join(over, ", "))
}

// clustersOfTenant maps a Tenant to its Clusters, so a changed quota lets a
// waiting cluster in at once and updates the tenant's usage.
func (r *ClusterReconciler) clustersOfTenant(ctx context.Context, o client.Object) []ctrl.Request {
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	ns := TenantNamespace(o.GetName())
	if err := r.List(ctx, all, client.InNamespace(ns)); err != nil {
		logf.FromContext(ctx).Error(err, "listing the clusters of a changed tenant", "tenant", o.GetName())
		return nil
	}
	out := make([]ctrl.Request, 0, len(all.Items))
	for _, c := range all.Items {
		out = append(out, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: c.GetName()}})
	}
	return out
}

// WorstCase is the reservation a cluster needs at its largest; the
// admission webhook decides growth with it. live is what LiveReplicas returns.
func WorstCase(c *unstructured.Unstructured, live map[string]int) (kurnikv1.Quota, error) {
	return worstCase(c, live)
}

// LiveReplicas reads how many replicas the MachineDeployments of the stored
// cluster c have, by pool, when c or a version that is to replace it has a
// pool that leaves its replicas unset; otherwise it returns nil. Cluster API
// lets such a pool keep the replicas it has, which can be more than its
// autoscaler maximum, so the topology alone does not say how many machines it
// has. Replicas that c sets count too, as Cluster API may be about to write
// them, and so does its autoscaler maximum, as a scale up may be under way.
// A MachineDeployment being deleted does not count: its machines are not the
// pool's any more. reader reads past the cache.
func LiveReplicas(ctx context.Context, reader client.Reader, c *unstructured.Unstructured, next ...*unstructured.Unstructured) (map[string]int, error) {
	if !leavesReplicasUnset(c) && !slices.ContainsFunc(next, leavesReplicasUnset) {
		return nil, nil
	}
	mds := &unstructured.UnstructuredList{}
	mds.SetGroupVersionKind(gvkMachineDeploymentList)
	if err := reader.List(ctx, mds, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return nil, fmt.Errorf("listing the MachineDeployments of cluster %s: %w", c.GetName(), err)
	}
	live := map[string]int{}
	for _, md := range mds.Items {
		if !md.GetDeletionTimestamp().IsZero() {
			continue
		}
		n, _, _ := unstructured.NestedInt64(md.Object, "spec", "replicas")
		pool := md.GetLabels()[labelDeploymentName]
		live[pool] = satAdd(live[pool], max(int(n), 0))
	}
	pools, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	for _, p := range pools {
		md, _ := p.(map[string]any)
		name, _ := md["name"].(string)
		n, set := poolReplicas(md)
		if !set {
			s, _, _ := unstructured.NestedString(md, "metadata", "annotations",
				"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size")
			n, _ = strconv.Atoi(s) // c was admitted, so it parses or is not set
		}
		live[name] = max(live[name], n)
	}
	return live, nil
}

// leavesReplicasUnset tells whether a pool of the cluster has no replicas.
func leavesReplicasUnset(c *unstructured.Unstructured) bool {
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	return slices.ContainsFunc(mds, func(m any) bool {
		md, _ := m.(map[string]any)
		_, set := poolReplicas(md)
		return !set
	})
}

// TopologySeen reports whether Cluster API has handled the cluster's current
// generation, successfully or not: from then on it writes nothing of an older
// one to the MachineDeployments, so LiveReplicas can be relied on.
func TopologySeen(c *unstructured.Unstructured) bool {
	_, seen := topologyCondition(c)
	return seen
}

// Growth is what an update of a cluster from oldC to newC can add to the
// machines it already has or may still have. A part (the control plane or a
// pool, by name) that is removed or shrinks gives nothing back here: its
// machines run on until they are deleted, and lowerReservation gives their
// quota back then. A part that changes its size has, while it rolls, machines
// of both. live is what LiveReplicas returns for both versions.
func Growth(oldC, newC *unstructured.Unstructured, live map[string]int) (kurnikv1.Quota, error) {
	var add kurnikv1.Quota
	news, err := clusterParts(newC, live)
	if err != nil {
		return add, err
	}
	// Old parts that do not parse count as none, so everything is growth.
	olds, _ := clusterParts(oldC, live)
	before := make(map[string]clusterPart, len(olds))
	for _, p := range olds {
		before[p.pool] = p
	}
	for _, n := range news {
		o := before[n.pool]
		grow := func(oldSize, newSize int) int {
			had := satMul(oldSize, o.machines)
			// At most this many machines of the larger size, and at most the
			// old machines beside the new ones.
			most := min(satMul(max(oldSize, newSize), max(o.machines, n.machines)), satAdd(had, satMul(newSize, n.machines)))
			return most - had
		}
		add.VCPUs = satAdd(add.VCPUs, grow(o.size.VCPUs, n.size.VCPUs))
		add.MemoryGiB = satAdd(add.MemoryGiB, grow(o.size.MemoryGiB, n.size.MemoryGiB))
		add.DiskGiB = satAdd(add.DiskGiB, grow(o.size.DiskGiB, n.size.DiskGiB))
	}
	return add, nil
}

// AddQuota adds a growth to a reservation, stopping at the largest int
// instead of wrapping.
func AddQuota(q, add kurnikv1.Quota) kurnikv1.Quota {
	return kurnikv1.Quota{VCPUs: satAdd(q.VCPUs, add.VCPUs), MemoryGiB: satAdd(q.MemoryGiB, add.MemoryGiB),
		DiskGiB: satAdd(q.DiskGiB, add.DiskGiB), Clusters: q.Clusters}
}

// satAdd and satMul add and multiply numbers of at least 0, stopping at the
// largest int.
func satAdd(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func satMul(a, b int) int {
	if b > 0 && a > math.MaxInt/b {
		return math.MaxInt
	}
	return a * b
}

// ReservedByOthers sums the reservations of the granted clusters other than
// the named one.
func ReservedByOthers(clusters []unstructured.Unstructured, except string) kurnikv1.Quota {
	q, _ := grantedSoFar(clusters, except)
	return q
}

// Reservation is what a granted cluster reserves, from its annotation.
func Reservation(c *unstructured.Unstructured) (kurnikv1.Quota, bool) {
	var q kurnikv1.Quota
	if c.GetAnnotations()[AnnotationGranted] != valueTrue {
		return q, false
	}
	err := json.Unmarshal([]byte(c.GetAnnotations()[AnnotationReserved]), &q)
	return q, err == nil
}

// Exceeds reports whether a is larger than b in vCPUs, memory or disk.
func Exceeds(a, b kurnikv1.Quota) bool {
	return a.VCPUs > b.VCPUs || a.MemoryGiB > b.MemoryGiB || a.DiskGiB > b.DiskGiB
}

// Larger is the larger of a and b in each of vCPUs, memory and disk; a
// growth keeps what it does not raise until the shrink is done.
func Larger(a, b kurnikv1.Quota) kurnikv1.Quota {
	return kurnikv1.Quota{VCPUs: max(a.VCPUs, b.VCPUs), MemoryGiB: max(a.MemoryGiB, b.MemoryGiB),
		DiskGiB: max(a.DiskGiB, b.DiskGiB), Clusters: max(a.Clusters, b.Clusters)}
}
