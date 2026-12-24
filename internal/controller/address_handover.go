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
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	// AnnotationAddressHook is the Cluster API pre-drain hook that a class
	// puts on its worker Machines: a Machine being deleted is not drained
	// before the operator removes it.
	AnnotationAddressHook = "pre-drain.delete.hook.machine.cluster.x-k8s.io/kurnik-addresses"
	// LabelNodeLeaving goes on a Machine being deleted. Cluster API copies
	// labels of this domain to the Node, and the add-on set's announcement
	// policy skips nodes that carry it. The value is when it was set, in
	// seconds since 1970.
	LabelNodeLeaving = "node.cluster.x-k8s.io/kurnik-leaving"
	// LabelNodeSettled goes on a worker's Machine, and so on its node, when the
	// node can take addresses. MetalLB announces only from nodes that have it.
	// The value is when it was set, in seconds since 1970.
	LabelNodeSettled = "node.cluster.x-k8s.io/kurnik-settled"
	// addressHandover is how long a leaving node has to give its addresses
	// up: the label reaches the node, Cilium there releases its leases, and
	// another node takes them at its next try, every 2 seconds.
	addressHandover = 10 * time.Second
	// nodeSettle is how long a node must have been Ready before it takes
	// addresses, and before a leaving one gives them up. A node is Ready
	// before Cilium has loaded its programs onto the network device, and an
	// address it has until then is silent. That took 24 seconds in issue #176
	// and over two minutes on a busier host (#261), so Cilium is asked too.
	nodeSettle = 45 * time.Second
	// settleGiveUp is when a node that is Ready takes addresses although
	// Cilium did not answer: its port can be closed, and an address that no
	// node may have is worse.
	settleGiveUp = 4 * time.Minute
	// maxSettleWait bounds that wait from the Machine's deletion, so a node
	// that never gets Ready does not keep another from being removed. Time
	// in which the operator was down or the cluster paused counts too. It is
	// longer than settleGiveUp, so that a node which got Ready about when the
	// old one was deleted has the address before that one gives it up.
	maxSettleWait = 5 * time.Minute
	settlePoll    = 5 * time.Second
)

const labelCAPIControlPlane = "cluster.x-k8s.io/control-plane"

// annotationCAPIPaused stops Cluster API's controllers on the object that has it.
const annotationCAPIPaused = "cluster.x-k8s.io/paused"

var gvkMachine = gvkCluster.GroupVersion().WithKind("Machine")

// AddressHandoverReconciler moves LoadBalancer addresses off a node before it
// is removed. One node announces an address; when that node just goes, the
// address is silent until the lease runs out. It waits until the cluster's
// other workers can take over, unless the node is dead, then a fixed time.
// Both waits are bounded. Only a paused cluster waits longer: nothing moves
// there. It also marks the workers that can take addresses.
type AddressHandoverReconciler struct {
	client.Client
	Recorder record.EventRecorder
	// NetworkUp returns nil when the network of the cluster's node works.
	NetworkUp func(ctx context.Context, cluster *unstructured.Unstructured, node string) error
	// Now is time.Now, except in tests.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch;patch

// Reconcile labels a worker's Machine when its node can take addresses. It
// labels a Machine being deleted, then lets its drain begin.
func (r *AddressHandoverReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	m := newMachine()
	if err := r.Get(ctx, req.NamespacedName, m); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !awaitsHandover(m) && !awaitsSettling(m) {
		return ctrl.Result{}, nil
	}
	// Cluster API copies no label to the node of a paused cluster.
	c, paused, err := r.clusterOf(ctx, m)
	if err != nil || paused {
		return ctrl.Result{RequeueAfter: addressHandover}, err
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	if !awaitsHandover(m) {
		return r.settle(ctx, m, c, now())
	}
	base := client.MergeFrom(m.DeepCopy())
	since, err := strconv.ParseInt(m.GetLabels()[LabelNodeLeaving], 10, 64)
	// A missing or unreadable time, or one in the future, starts the wait anew.
	left := time.Unix(since, 0).Add(addressHandover).Sub(now())
	if err != nil || left > addressHandover {
		// The leases of a dead node have run out: nothing to wait for.
		_, alive := nodeReadySince(m)
		if alive && now().Before(m.GetDeletionTimestamp().Add(maxSettleWait)) {
			if settled, err := r.othersSettled(ctx, m, now()); err != nil || !settled {
				return ctrl.Result{RequeueAfter: settlePoll}, err
			}
		}
		labels := m.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		// Rounded up, so the wait is never shorter than addressHandover.
		labels[LabelNodeLeaving] = strconv.FormatInt(now().Add(time.Second-time.Nanosecond).Unix(), 10)
		m.SetLabels(labels)
		if err := r.Patch(ctx, m, base); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{RequeueAfter: addressHandover + time.Second}, nil
	}
	if left > 0 {
		return ctrl.Result{RequeueAfter: left}, nil
	}
	ann := m.GetAnnotations()
	delete(ann, AnnotationAddressHook)
	m.SetAnnotations(ann)
	if err := r.Patch(ctx, m, base); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(fmt.Errorf("letting the drain of machine %s begin: %w", m.GetName(), err))
	}
	r.Recorder.Eventf(m, corev1.EventTypeNormal, "AddressHandoverDone",
		"The node had %s to give up the LoadBalancer addresses it announces; its drain can begin", addressHandover)
	return ctrl.Result{}, nil
}

// clusterOf returns the Machine's Cluster, nil when it is gone, and whether
// one of the two is paused.
func (r *AddressHandoverReconciler) clusterOf(ctx context.Context, m *unstructured.Unstructured) (*unstructured.Unstructured, bool, error) {
	if _, found := m.GetAnnotations()[annotationCAPIPaused]; found {
		return nil, true, nil
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	key := client.ObjectKey{Namespace: m.GetNamespace(), Name: m.GetLabels()[LabelClusterName]}
	if err := r.Get(ctx, key, c); err != nil {
		return nil, false, client.IgnoreNotFound(err)
	}
	return c, clusterPaused(c), nil
}

// settle labels the Machine once its node has been Ready for nodeSettle and
// its network works, or at once when no other worker can have the cluster's
// addresses.
func (r *AddressHandoverReconciler) settle(ctx context.Context, m, c *unstructured.Unstructured, now time.Time) (ctrl.Result, error) {
	since, ready := nodeReadySince(m)
	if !ready {
		return ctrl.Result{}, nil // The Machine changes when its node is.
	}
	if now.Before(since.Add(settleGiveUp)) {
		others, err := r.otherWorkers(ctx, m)
		if err != nil {
			return ctrl.Result{}, err
		}
		if slices.ContainsFunc(others, func(o *unstructured.Unstructured) bool {
			_, settled := o.GetLabels()[LabelNodeSettled]
			_, leaving := o.GetLabels()[LabelNodeLeaving]
			_, alive := nodeReadySince(o)
			return settled && !leaving && alive
		}) {
			if now.Before(since.Add(nodeSettle)) || c == nil {
				return ctrl.Result{RequeueAfter: settlePoll}, nil
			}
			node, _, _ := unstructured.NestedString(m.Object, "status", "nodeRef", "name")
			if err := r.NetworkUp(ctx, c, node); err != nil {
				logf.FromContext(ctx).Info("A new worker takes no addresses yet: nothing says that its network works", "node", node, "reason", printable(brief(err)))
				return ctrl.Result{RequeueAfter: settlePoll}, nil
			}
		}
	}
	base := client.MergeFrom(m.DeepCopy())
	labels := m.GetLabels()
	labels[LabelNodeSettled] = strconv.FormatInt(now.Unix(), 10)
	m.SetLabels(labels)
	return ctrl.Result{}, client.IgnoreNotFound(r.Patch(ctx, m, base))
}

// otherWorkers lists the workers of the Machine's cluster that have a node.
func (r *AddressHandoverReconciler) otherWorkers(ctx context.Context, m *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkMachine.GroupVersion().WithKind("MachineList"))
	if err := r.List(ctx, l, client.InNamespace(m.GetNamespace()),
		client.MatchingLabels{LabelClusterName: m.GetLabels()[LabelClusterName]}); err != nil {
		return nil, fmt.Errorf("listing the machines of the cluster: %w", err)
	}
	var others []*unstructured.Unstructured
	for i := range l.Items {
		o := &l.Items[i]
		_, controlPlane := o.GetLabels()[labelCAPIControlPlane]
		node, _, _ := unstructured.NestedString(o.Object, "status", "nodeRef", "name")
		if o.GetName() != m.GetName() && !controlPlane && node != "" {
			others = append(others, o)
		}
	}
	return others, nil
}

// othersSettled tells whether every other worker that has a node, and is not
// leaving too, is Ready and has been able to take addresses for
// addressHandover: any of them may take one. Control-plane nodes announce none.
func (r *AddressHandoverReconciler) othersSettled(ctx context.Context, m *unstructured.Unstructured, now time.Time) (bool, error) {
	others, err := r.otherWorkers(ctx, m)
	if err != nil {
		return false, err
	}
	for _, o := range others {
		if !o.GetDeletionTimestamp().IsZero() {
			continue
		}
		_, ready := nodeReadySince(o)
		at, err := strconv.ParseInt(o.GetLabels()[LabelNodeSettled], 10, 64)
		if !ready || err != nil || now.Before(time.Unix(at, 0).Add(addressHandover)) {
			logf.FromContext(ctx).Info("Address hand-over waits for a worker to settle", "worker", o.GetName(), "ready", ready)
			return false, nil
		}
	}
	return true, nil
}

// nodeReadySince returns since when the Machine's node is Ready, by the
// node's own clock: nodes are expected to keep time, as TLS needs it too.
func nodeReadySince(m *unstructured.Unstructured) (time.Time, bool) {
	conditions, _, _ := unstructured.NestedSlice(m.Object, "status", "conditions")
	for _, c := range conditions {
		c, ok := c.(map[string]any)
		if !ok || c["type"] != "NodeReady" || c["status"] != "True" {
			continue
		}
		at, _ := c["lastTransitionTime"].(string)
		since, err := time.Parse(time.RFC3339, at)
		return since, err == nil
	}
	return time.Time{}, false
}

// awaitsHandover tells whether the Machine is being deleted and still holds
// the hook.
func awaitsHandover(o client.Object) bool {
	_, hook := o.GetAnnotations()[AnnotationAddressHook]
	return hook && !o.GetDeletionTimestamp().IsZero()
}

// awaitsSettling tells whether the Machine is a worker that stays and is not
// known yet to be able to take addresses.
func awaitsSettling(o client.Object) bool {
	_, controlPlane := o.GetLabels()[labelCAPIControlPlane]
	_, settled := o.GetLabels()[LabelNodeSettled]
	_, ofCluster := o.GetLabels()[LabelClusterName]
	return ofCluster && !controlPlane && !settled && o.GetDeletionTimestamp().IsZero()
}

func newMachine() *unstructured.Unstructured {
	m := &unstructured.Unstructured{}
	m.SetGroupVersionKind(gvkMachine)
	return m
}

// SetupWithManager registers the controller.
func (r *AddressHandoverReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("address-handover").
		For(newMachine(), builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			return awaitsHandover(o) || awaitsSettling(o)
		}))).
		// A tenant's clusters are asked one at a time, so one that answers
		// slowly takes one of these and does not hold up other tenants.
		WithOptions(controller.Options{MaxConcurrentReconciles: questions}).
		Complete(r)
}
