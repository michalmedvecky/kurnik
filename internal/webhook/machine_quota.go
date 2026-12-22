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
	"fmt"
	"net/http"
	"strconv"

	admissionv1 "k8s.io/api/admission/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// Labels Cluster API's topology controller sets on what it manages.
const (
	labelTopologyOwned  = "topology.cluster.x-k8s.io/owned"
	labelDeploymentName = "topology.cluster.x-k8s.io/deployment-name"
	labelClusterName    = "cluster.x-k8s.io/cluster-name"
	annotationMaxSize   = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size"
	annotationMinSize   = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size"

	reasonManagedTopologyOnly = "[ManagedTopologyOnly]"
	reasonOverPoolMaximum     = "[OverPoolMaximum]"

	groupCluster   = "cluster.x-k8s.io"
	versionCluster = "v1beta2"
)

// MachineQuota keeps MachineDeployments and MachinePools in a tenant
// namespace within what their Cluster reserves (spec 3.3, item 1). Quota is
// reserved per Cluster, from its managed topology, so a worker pool is
// admitted only as part of one: a MachineDeployment the topology does not
// own, or any MachinePool (the platform's classes have none), is refused,
// and a MachineDeployment may not have more replicas than its pool in the
// Cluster allows (its replicas or its autoscaler maximum, whichever is
// larger). An update that does not raise the replicas, a deletion and the
// platform's own controllers (matchConditions) are not checked.
type MachineQuota struct {
	// Reader reads Clusters past the cache.
	Reader client.Reader
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machinedeployments;machinepools,verbs=get;list

// +kubebuilder:webhook:path=/validate-machine-quota,mutating=false,failurePolicy=fail,sideEffects=None,groups=cluster.x-k8s.io,resources=machinedeployments;machinedeployments/scale;machinepools;machinepools/scale,verbs=create;update,versions=v1beta2,name=machine-quota.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (m MachineQuota) Handle(ctx context.Context, req admission.Request) admission.Response {
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if req.Operation == admissionv1.Update && !grew(req, u) {
		return admission.Allowed("")
	}
	if req.SubResource == "scale" {
		// kubectl scale and the autoscaler send a Scale: check the object
		// it scales, at the new replicas.
		replicas, _, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
		var err error
		if u, err = m.scaled(ctx, req, replicas); err != nil {
			return admission.Errored(http.StatusInternalServerError, retry(err))
		}
	}
	if u.GetKind() == "MachinePool" {
		return admission.Denied(fmt.Sprintf("%s The platform's classes have no machine pools, so MachinePool %q "+
			"reserves no quota. Add a worker pool to the Cluster's spec.topology.workers.machineDeployments instead.",
			reasonManagedTopologyOnly, u.GetName()))
	}
	if !owned(u) {
		if req.Operation == admissionv1.Update {
			return admission.Denied(fmt.Sprintf("%s Keep the label %s on MachineDeployment %q: without it the "+
				"MachineDeployment is not part of its Cluster's topology and reserves no quota.",
				reasonManagedTopologyOnly, labelTopologyOwned, u.GetName()))
		}
		return admission.Denied(fmt.Sprintf("%s MachineDeployment %q is not part of a Cluster's managed topology, "+
			"so it reserves no quota. Add it as a worker pool to the Cluster's spec.topology.workers.machineDeployments "+
			"instead.", reasonManagedTopologyOnly, u.GetName()))
	}
	msg, err := m.withinCluster(ctx, req.Namespace, u)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, retry(err))
	}
	if msg != "" {
		return admission.Denied(msg)
	}
	return admission.Allowed("")
}

// scaled reads the MachineDeployment or MachinePool a Scale request is for
// and sets its replicas to the requested number.
func (m MachineQuota) scaled(ctx context.Context, req admission.Request, replicas int64) (*unstructured.Unstructured, error) {
	if m.Reader == nil {
		return nil, fmt.Errorf("no reader to look up %s %s", req.Resource.Resource, req.Name)
	}
	kind := "MachineDeployment"
	if req.Resource.Resource == "machinepools" {
		kind = "MachinePool"
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: kind})
	if err := m.Reader.Get(ctx, client.ObjectKey{Namespace: req.Namespace, Name: req.Name}, u); err != nil {
		return nil, fmt.Errorf("reading %s %s to check its replicas: %w", kind, req.Name, err)
	}
	if err := unstructured.SetNestedField(u.Object, replicas, "spec", "replicas"); err != nil {
		return nil, err
	}
	return u, nil
}

// retry tells the user what to do about an error of the check itself.
func retry(err error) error {
	return fmt.Errorf("checking the worker pool's quota: %w; try again, and if it persists, ask a platform "+
		"administrator", err)
}

// grew tells whether an update raises spec.replicas, removes the topology
// label or moves the object to another cluster or pool; anything else
// (finalizers, other labels, a shrink) is not checked.
func grew(req admission.Request, u *unstructured.Unstructured) bool {
	old := &unstructured.Unstructured{}
	if err := old.UnmarshalJSON(req.OldObject.Raw); err != nil {
		return true
	}
	if owned(old) && !owned(u) {
		return true
	}
	for _, l := range []string{labelClusterName, labelDeploymentName} {
		if old.GetLabels()[l] != u.GetLabels()[l] {
			return true
		}
	}
	o, _, _ := unstructured.NestedInt64(old.Object, "spec", "replicas")
	n, _, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
	return n > o
}

// withinCluster compares the replicas of every MachineDeployment of the
// pool, with this one at its new size, with what the pool in the Cluster's
// topology allows. Summing them keeps a copy of a pool's labels from adding
// machines.
func (m MachineQuota) withinCluster(ctx context.Context, ns string, md *unstructured.Unstructured) (string, error) {
	cluster, pool := md.GetLabels()[labelClusterName], md.GetLabels()[labelDeploymentName]
	replicas, _, _ := unstructured.NestedInt64(md.Object, "spec", "replicas")
	if m.Reader == nil {
		return "", fmt.Errorf("no reader to look up cluster %s", cluster)
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: kindCluster})
	if err := m.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster}, c); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Sprintf("%s MachineDeployment %q names Cluster %q, which does not exist, so it reserves "+
				"no quota. Add it as a worker pool to an existing Cluster instead.",
				reasonManagedTopologyOnly, md.GetName(), cluster), nil
		}
		return "", fmt.Errorf("reading Cluster %s: %w", cluster, err)
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster,
		Kind: "MachineDeploymentList"})
	if err := m.Reader.List(ctx, list, client.InNamespace(ns),
		client.MatchingLabels{labelClusterName: cluster, labelDeploymentName: pool}); err != nil {
		return "", fmt.Errorf("listing the MachineDeployments of pool %s: %w", pool, err)
	}
	for _, other := range list.Items {
		if other.GetName() != md.GetName() && other.GetDeletionTimestamp().IsZero() {
			n, _, _ := unstructured.NestedInt64(other.Object, "spec", "replicas")
			replicas += n
		}
	}
	allowed, ok := poolAllowance(c, pool)
	if !ok {
		return fmt.Sprintf("%s MachineDeployment %q is not a worker pool of Cluster %q, so it reserves no quota. "+
			"Add the pool to the Cluster's spec.topology.workers.machineDeployments instead.",
			reasonManagedTopologyOnly, md.GetName(), cluster), nil
	}
	if replicas > allowed {
		return fmt.Sprintf("%s MachineDeployment %q would bring pool %q of Cluster %q to %d replicas; the pool "+
			"reserves %d at most. Raise the pool's replicas or autoscaler maximum in the Cluster, where the tenant's "+
			"quota is checked.", reasonOverPoolMaximum, md.GetName(), pool, cluster, replicas, allowed), nil
	}
	return "", nil
}

// poolAllowance returns the most replicas the Cluster's quota covers for the
// named pool: its replicas or its autoscaler maximum, whichever is larger.
func poolAllowance(c *unstructured.Unstructured, pool string) (int64, bool) {
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	for _, x := range mds {
		md, _ := x.(map[string]any)
		if md["name"] != pool {
			continue
		}
		n, found, _ := unstructured.NestedInt64(md, "replicas")
		if !found {
			n = 1
		}
		if s, _, _ := unstructured.NestedString(md, "metadata", "annotations", annotationMaxSize); s != "" {
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				n = max(n, v)
			}
		}
		return n, true
	}
	return 0, false
}

// owned tells whether the topology controller manages u; its label has an
// empty value.
func owned(u *unstructured.Unstructured) bool {
	_, ok := u.GetLabels()[labelTopologyOwned]
	return ok
}
