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
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
)

// A move takes a running cluster to a newer class release (decision 0038).
// Each release has its own add-on set, and Cluster API's add-on provider
// (CAAPH) uninstalls the charts of a cluster that leaves its set. So the
// webhook pauses a cluster whose class changes, and this file hands the
// charts over to the new set, then lets the control plane be replaced, then
// the workers. Where a move stands is in an annotation; every step can be
// repeated, so an operator that restarts goes on where it was.

// AnnotationClassMove holds the ClassMove of a cluster that is moving. The
// webhook writes it when it admits the move, then only the operator does.
const AnnotationClassMove = "kurnik.run/class-move"

// ConditionClassMove is on a Cluster while it moves; its reason and message
// say what is happening or what the move waits for.
const ConditionClassMove = "ClassMove"

// ClassMovePhase is how far a move is.
type ClassMovePhase string

const (
	// MovePreparing holds the nodes and takes the charts from CAAPH. The
	// cluster is paused and still wholly on the old release; the move can be
	// cancelled, and CAAPH then takes the running charts back.
	MovePreparing ClassMovePhase = "Preparing"
	// MoveCancelling takes back what MovePreparing did.
	MoveCancelling ClassMovePhase = "Cancelling"
	// MoveUpdatingAddons upgrades the charts; the nodes are held.
	MoveUpdatingAddons ClassMovePhase = "UpdatingAddons"
	// MoveReplacingControlPlane replaces the control plane; the pools are held.
	MoveReplacingControlPlane ClassMovePhase = "ReplacingControlPlane"
	// MoveReplacingWorkers replaces the workers.
	MoveReplacingWorkers ClassMovePhase = "ReplacingWorkers"
)

// ClassMove is the state of a move.
type ClassMove struct {
	// From lists the releases the cluster's nodes may be of. It is more than
	// one when a move whose add-ons had begun to change was sent on to a
	// newer release.
	From []string `json:"from"`
	// To is the release the cluster moves to.
	To    string         `json:"to"`
	Phase ClassMovePhase `json:"phase"`
	// Since is when the phase began.
	Since metav1.Time `json:"since"`
}

// Paused tells whether the platform keeps the cluster paused in this phase.
func (m ClassMove) Paused() bool { return m.Phase == MovePreparing || m.Phase == MoveCancelling }

// Cancellable tells whether putting the old class name back still ends the
// move: nothing has changed in the cluster yet.
func (m ClassMove) Cancellable() bool { return m.Phase == MovePreparing && len(m.From) == 1 }

// Write puts the move into the cluster's annotation.
func (m ClassMove) Write(c *unstructured.Unstructured) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ann := c.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnotationClassMove] = string(b)
	c.SetAnnotations(ann)
	return nil
}

// ReadClassMove returns the cluster's move, or nil when it is not moving.
func ReadClassMove(c *unstructured.Unstructured) (*ClassMove, error) {
	s, found := c.GetAnnotations()[AnnotationClassMove]
	if !found {
		return nil, nil
	}
	m := &ClassMove{}
	if err := json.Unmarshal([]byte(s), m); err != nil {
		return nil, fmt.Errorf("annotation %s of cluster %s: %w", AnnotationClassMove, c.GetName(), err)
	}
	return m, nil
}

const (
	// annotationHeld marks a control plane or pool that a move paused, so that
	// the move does not end a pause someone else set.
	annotationHeld = "kurnik.run/held-for-class-move"

	// CAAPH's label and finalizer on a HelmReleaseProxy, its record of one
	// chart in one cluster.
	labelChartProxy = "helmreleaseproxy.addons.cluster.x-k8s.io/helmchartproxy-name"
	finalizerChart  = "helmreleaseproxy.addons.cluster.x-k8s.io"

	movePoll = 5 * time.Second
	// moveSettle is how long after its release a part's own counts are not
	// trusted: Cluster API needs a moment to see that its machines are old.
	moveSettle = time.Minute
)

var (
	gvkChartRecord  = schema.GroupVersionKind{Group: gvkHelmChartProx.Group, Version: gvkHelmChartProx.Version, Kind: "HelmReleaseProxy"}
	gvkControlPlane = schema.GroupVersionKind{Group: "controlplane.cluster.x-k8s.io", Version: versionV1beta2, Kind: "KubeadmControlPlane"}
	gvkPool         = schema.GroupVersionKind{Group: groupCAPI, Version: versionV1beta2, Kind: "MachineDeployment"}
)

// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kubeadmcontrolplanes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=helmreleaseproxies,verbs=get;list;watch;patch;delete

// moveClass does the next step of a move. Every reconcile does all of the
// phase's work again, which changes nothing where it is done already.
func (r *ClusterReconciler) moveClass(ctx context.Context, c *unstructured.Unstructured, m *ClassMove, tenantName string) (ctrl.Result, error) {
	if clusterPaused(c) && !m.Paused() {
		return ctrl.Result{RequeueAfter: movePoll}, r.showMove(ctx, c, m, "the cluster is paused; the move goes on when spec.paused is removed")
	}
	var waiting string
	var err error
	switch m.Phase {
	case MovePreparing:
		waiting, err = r.prepareMove(ctx, c, m, tenantName)
	case MoveCancelling:
		return ctrl.Result{}, r.cancelMove(ctx, c, m)
	case MoveUpdatingAddons:
		waiting, err = r.updateAddons(ctx, c, m)
	case MoveReplacingControlPlane:
		waiting, err = r.replaceControlPlane(ctx, c, m)
	case MoveReplacingWorkers:
		waiting, err = r.replaceWorkers(ctx, c, m)
	default:
		return ctrl.Result{}, fmt.Errorf("cluster %s: unknown phase %q of its class move", c.GetName(), m.Phase)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("moving cluster %s to class %s: %w", c.GetName(), m.To, err)
	}
	if waiting == "" {
		// The phase is done; the update that ended it starts the next one.
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: movePoll}, r.showMove(ctx, c, m, waiting)
}

// prepareMove holds the nodes, takes the charts from CAAPH and switches the cluster
// to the new add-on set. It returns what it waits for, or "" once switched.
func (r *ClusterReconciler) prepareMove(ctx context.Context, c *unstructured.Unstructured, m *ClassMove, tenantName string) (string, error) {
	charts, missing, err := r.newCharts(ctx, c, m.To)
	if err != nil || missing != "" {
		return missing, err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return "", err
	}
	if inst.OIDCErr != nil && oidcValue(c)["issuerURL"] == inst.OIDCIssuer {
		return "the installation's identity provider is not usable: " + inst.OIDCErr.Error() +
			"; a platform administrator corrects it with kurnik init --oidc-...", nil
	}
	if have := oidcValue(c); have != nil && have["issuerURL"] == inst.OIDCIssuer {
		var t kurnikv1.Tenant
		if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); err != nil {
			return "", err
		}
		if msg := inst.SharesConsoleClient(&t); msg != "" {
			return msg, nil
		}
	}
	if waiting, err := r.backupBeforeMove(ctx, c, m); err != nil || waiting != "" {
		return waiting, err
	}
	records, err := r.chartRecords(ctx, c)
	if err != nil {
		return "", err
	}
	parts, err := r.nodeParts(ctx, c)
	if err != nil {
		return "", err
	}
	// The webhook has checked that nothing was going on; the cluster may have
	// changed since. A move sent on to a newer release starts from a cluster
	// that is half way, and may be there because of a broken chart.
	if len(m.From) == 1 {
		for _, p := range parts {
			if have, upToDate := statusCount(p, "replicas"), statusCount(p, "upToDateReplicas"); have != upToDate {
				return fmt.Sprintf("%s %s is still replacing its nodes, which cannot go on while the cluster is paused. "+
					"Set spec.topology.classRef.name back to %s and start the move again when they are replaced.",
					p.GetKind(), p.GetName(), m.From[0]), nil
			}
		}
		var broken []string
		for i := range records {
			if _, detached := records[i].GetAnnotations()[annotationCAPIPaused]; !detached && !chartReady(&records[i]) {
				broken = append(broken, releaseOf(&records[i]))
			}
		}
		if len(broken) > 0 {
			slices.Sort(broken)
			return fmt.Sprintf("the add-ons %s are not ready. The move goes on when they are; to cancel it, set "+
				"spec.topology.classRef.name back to %s.", strings.Join(broken, ", "), m.From[0]), nil
		}
	}
	if err := r.ensureRestoreScript(ctx, c); err != nil {
		return "", err
	}
	if err := r.hold(ctx, parts); err != nil {
		return "", err
	}
	// All old records must be gone before the cluster is unpaused: CAAPH then
	// reconciles every record the cluster has, paused or not, and puts its
	// finalizer back. It makes no new record while the cluster is paused. The
	// switch waits for a round that finds none.
	if left, err := r.dropOldRecords(ctx, charts, records); err != nil || len(left) > 0 {
		return "handing over the add-ons " + strings.Join(left, ", "), err
	}
	// One update, so that CAAPH never sees the cluster in neither set, nor the
	// class without the variables it declares. It fails when the cluster has
	// changed since it was read, for example because the move was cancelled.
	if _, err := r.syncNodePrefixes(ctx, c, tenantName); err != nil {
		return "", err
	}
	if err := r.refreshOIDC(ctx, c, inst, tenantName); err != nil {
		return "", err
	}
	setGrantLabels(c, tenantName)
	_ = unstructured.SetNestedField(c.Object, false, "spec", "paused")
	return "", r.enterPhase(ctx, c, m, MoveUpdatingAddons, "The nodes are held; the add-ons are being updated")
}

// moveBackupWait is how long a move waits for the snapshot before it,
// which is begun twice when the cluster is slow.
const moveBackupWait = quickTime + 5*time.Minute

// backupBeforeMove waits until the cluster's etcd is backed up. A cluster
// without backups, or one whose backup keeps failing, moves all the same: a
// move does not touch the data, and may be what cures the cluster.
func (r *ClusterReconciler) backupBeforeMove(ctx context.Context, c *unstructured.Unstructured, m *ClassMove) (string, error) {
	cond := meta.FindStatusCondition(clusterConditions(c), ConditionEtcdBackup)
	if cond == nil || slices.Contains(backupsOff, cond.Reason) || time.Since(m.Since.Time) > moveBackupWait {
		return "", nil
	}
	var l kurnikv1.EtcdSnapshotList
	if err := r.List(ctx, &l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return "", err
	}
	for _, s := range l.Items {
		if s.Spec.ClusterUID == string(c.GetUID()) && s.Spec.Reason == etcdarchive.ReasonBefore+m.To && !s.Spec.Time.Before(&m.Since) {
			return "", nil
		}
	}
	return "a snapshot of the cluster's etcd is taken first", nil
}

// updateAddons waits until the new set's charts are deployed.
func (r *ClusterReconciler) updateAddons(ctx context.Context, c *unstructured.Unstructured, m *ClassMove) (string, error) {
	charts, missing, err := r.newCharts(ctx, c, m.To)
	if err != nil || missing != "" {
		return missing, err
	}
	records, err := r.chartRecords(ctx, c)
	if err != nil {
		return "", err
	}
	// A pool added meanwhile must not start on the new release before the
	// add-ons are there.
	parts, err := r.nodeParts(ctx, c)
	if err != nil {
		return "", err
	}
	if err := r.hold(ctx, parts); err != nil {
		return "", err
	}
	// None is left unless CAAPH was making one as the cluster was paused.
	waiting, err := r.dropOldRecords(ctx, charts, records)
	if err != nil {
		return "", err
	}
	deployed := map[string]bool{}
	for i := range records {
		rec := &records[i]
		chart := rec.GetLabels()[labelChartProxy]
		if !charts.names[chart] {
			continue
		}
		if rec.GetDeletionTimestamp().IsZero() && chartReady(rec) {
			deployed[chart] = true
		} else {
			waiting = append(waiting, fmt.Sprintf("%s (%s)", releaseOf(rec), chartMessage(rec)))
		}
	}
	if len(waiting) == 0 && len(deployed) < len(charts.names) {
		for name := range charts.names {
			if !deployed[name] {
				waiting = append(waiting, name)
			}
		}
	}
	if len(waiting) > 0 {
		slices.Sort(waiting)
		return "updating the add-ons, the nodes are not replaced yet; waiting for " + strings.Join(waiting, ", "), nil
	}
	// The new templates must have reached the parts before one is let go, or
	// it would look replaced with its old machines.
	if !topologyReconciled(c) {
		return "the add-ons are updated; waiting for Cluster API to take over the new class (condition TopologyReconciled)", nil
	}
	return "", r.enterPhase(ctx, c, m, MoveReplacingControlPlane, "The add-ons are updated; the control plane is being replaced")
}

// replaceControlPlane lets the control plane go and waits until it is new.
func (r *ClusterReconciler) replaceControlPlane(ctx context.Context, c *unstructured.Unstructured, m *ClassMove) (string, error) {
	pools, err := r.partsOf(ctx, c, gvkPool)
	if err != nil {
		return "", err
	}
	if err := r.hold(ctx, pools); err != nil {
		return "", err
	}
	waiting, err := r.replace(ctx, c, m, gvkControlPlane)
	if err != nil || waiting != "" {
		return waiting, err
	}
	return "", r.enterPhase(ctx, c, m, MoveReplacingWorkers, "The control plane is replaced; the workers are being replaced")
}

// replaceWorkers lets the pools go and ends the move once they are new.
func (r *ClusterReconciler) replaceWorkers(ctx context.Context, c *unstructured.Unstructured, m *ClassMove) (string, error) {
	if err := r.addAddressHooks(ctx, c); err != nil {
		return "", err
	}
	waiting, err := r.replace(ctx, c, m, gvkPool)
	if err != nil || waiting != "" {
		return waiting, err
	}
	if err := r.endMove(ctx, c); err != nil {
		return "", err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, "ClassMoved", "The cluster has moved from class %s to %s", strings.Join(m.From, ", "), m.To)
	return "", nil
}

// replace ends the hold on the parts of one kind and returns those whose
// machines are not all new yet.
func (r *ClusterReconciler) replace(ctx context.Context, c *unstructured.Unstructured, m *ClassMove, gvk schema.GroupVersionKind) (string, error) {
	parts, err := r.partsOf(ctx, c, gvk)
	if err != nil {
		return "", err
	}
	var waiting []string
	released := false
	for _, p := range parts {
		_, held := p.GetAnnotations()[annotationHeld]
		released = released || held
		if err := r.letGo(ctx, p); err != nil {
			return "", err
		}
		if _, paused := p.GetAnnotations()[annotationCAPIPaused]; paused {
			waiting = append(waiting, p.GetName()+" (paused by annotation "+annotationCAPIPaused+")")
		} else if !replaced(p) {
			waiting = append(waiting, fmt.Sprintf("%s (%d of %d new)", p.GetName(),
				min(statusCount(p, "upToDateReplicas"), specReplicas(p)), specReplicas(p)))
		}
	}
	what := "the workers"
	if gvk == gvkControlPlane {
		what = "the control plane"
	}
	if released {
		// moveSettle counts from here, not from the start of the phase: the
		// operator may have been down in between.
		m.Since = metav1.Now()
		if err := m.Write(c); err != nil {
			return "", err
		}
		return "replacing " + what, r.Update(ctx, c)
	}
	if len(waiting) > 0 {
		slices.Sort(waiting)
		return "replacing " + what + "; waiting for " + strings.Join(waiting, ", "), nil
	}
	if time.Since(m.Since.Time) < moveSettle {
		return "replacing " + what, nil
	}
	return "", nil
}

// cancelMove takes back what prepareMove did. The class name is the old one
// again; the webhook saw to that.
func (r *ClusterReconciler) cancelMove(ctx context.Context, c *unstructured.Unstructured, m *ClassMove) error {
	if err := r.undoHolds(ctx, c); err != nil {
		return err
	}
	_ = unstructured.SetNestedField(c.Object, false, "spec", "paused")
	if err := r.endMove(ctx, c); err != nil {
		return err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, "ClassMoveCancelled", "The move to class %s was cancelled; the cluster stays on %s",
		m.To, strings.Join(m.From, ", "))
	return nil
}

// releaseMoving lets a moving cluster be deleted: Cluster API deletes nothing
// that is paused.
func (r *ClusterReconciler) releaseMoving(ctx context.Context, c *unstructured.Unstructured) error {
	if _, moving := c.GetAnnotations()[AnnotationClassMove]; !moving {
		return nil
	}
	if err := r.undoHolds(ctx, c); err != nil {
		return err
	}
	// An annotation that does not parse must not keep a cluster from being
	// deleted, so the pause goes whatever the phase.
	if !clusterPaused(c) {
		return nil
	}
	patch := client.MergeFrom(c.DeepCopy())
	_ = unstructured.SetNestedField(c.Object, false, "spec", "paused")
	return r.Patch(ctx, c, patch)
}

// undoHolds lets the control plane and the pools go and gives the records
// that are still there back to CAAPH, which puts its finalizers on them again.
// It makes the others anew, for the charts that kept running.
func (r *ClusterReconciler) undoHolds(ctx context.Context, c *unstructured.Unstructured) error {
	parts, err := r.nodeParts(ctx, c)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := r.letGo(ctx, p); err != nil {
			return err
		}
	}
	records, err := r.chartRecords(ctx, c)
	if err != nil {
		return err
	}
	for i := range records {
		if err := r.letGo(ctx, &records[i]); err != nil {
			return err
		}
	}
	return nil
}

// enterPhase writes the next phase, with every other change made to c.
func (r *ClusterReconciler) enterPhase(ctx context.Context, c *unstructured.Unstructured, m *ClassMove, next ClassMovePhase, msg string) error {
	n := *m
	n.Phase, n.Since = next, metav1.Now()
	if err := n.Write(c); err != nil {
		return err
	}
	if err := r.Update(ctx, c); err != nil {
		return err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, string(next), "Moving to class %s: %s", m.To, msg)
	return nil
}

// endMove removes the condition, then the annotation, so that a restart in
// between only repeats it. It writes the other changes made to c too.
func (r *ClusterReconciler) endMove(ctx context.Context, c *unstructured.Unstructured) error {
	conds := clusterConditions(c)
	if meta.RemoveStatusCondition(&conds, ConditionClassMove) {
		s := c.DeepCopy()
		if err := setClusterConditions(s, conds); err != nil {
			return err
		}
		if err := r.Status().Update(ctx, s); err != nil {
			return err
		}
		c.SetResourceVersion(s.GetResourceVersion())
	}
	ann := c.GetAnnotations()
	delete(ann, AnnotationClassMove)
	c.SetAnnotations(ann)
	return r.Update(ctx, c)
}

// showMove writes what the move is doing into its condition.
func (r *ClusterReconciler) showMove(ctx context.Context, c *unstructured.Unstructured, m *ClassMove, msg string) error {
	conds := clusterConditions(c)
	if !meta.SetStatusCondition(&conds, metav1.Condition{Type: ConditionClassMove, Status: metav1.ConditionTrue,
		Reason: string(m.Phase), Message: fmt.Sprintf("Moving to class %s: %s", m.To, msg), ObservedGeneration: c.GetGeneration()}) {
		return nil
	}
	s := c.DeepCopy()
	if err := setClusterConditions(s, conds); err != nil {
		return err
	}
	// Cluster API writes this status too; the next reconcile tries again.
	return ignoreConflict(r.Status().Update(ctx, s))
}

// chartSet is an add-on set: its HelmChartProxies by name, and the Helm
// releases they make.
type chartSet struct{ names, releases map[string]bool }

// newCharts reads the add-on set of a class from the cluster's namespace,
// where the operator copies it from the platform's. missing says which charts
// have not been copied yet.
func (r *ClusterReconciler) newCharts(ctx context.Context, c *unstructured.Unstructured, class string) (set chartSet, missing string, err error) {
	set = chartSet{names: map[string]bool{}, releases: map[string]bool{}}
	list := func(ns string) ([]unstructured.Unstructured, error) {
		l := &unstructured.UnstructuredList{}
		l.SetGroupVersionKind(gvkHelmChartProx)
		err := r.List(ctx, l, client.InNamespace(ns), client.MatchingLabels{LabelAddonSet: class})
		return l.Items, err
	}
	have, err := list(c.GetNamespace())
	if err != nil {
		return set, "", err
	}
	for i := range have {
		name, _, _ := unstructured.NestedString(have[i].Object, "spec", "releaseName")
		ns, _, _ := unstructured.NestedString(have[i].Object, "spec", "namespace")
		set.names[have[i].GetName()] = true
		set.releases[ns+"/"+name] = true
	}
	want, err := list(SystemNamespace)
	if err != nil {
		return set, "", err
	}
	if len(want) == 0 {
		return set, fmt.Sprintf("the add-on set %s is not installed; a platform administrator runs kurnik init again", class), nil
	}
	for i := range want {
		if !set.names[want[i].GetName()] {
			return set, fmt.Sprintf("the add-on %s has not reached the tenant's namespace yet", want[i].GetName()), nil
		}
	}
	return set, "", nil
}

// chartRecords lists the cluster's HelmReleaseProxies.
func (r *ClusterReconciler) chartRecords(ctx context.Context, c *unstructured.Unstructured) ([]unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkChartRecord)
	err := r.List(ctx, l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()})
	return l.Items, err
}

// releaseOf names the Helm release a record stands for, "<namespace>/<name>".
func releaseOf(rec *unstructured.Unstructured) string {
	name, _, _ := unstructured.NestedString(rec.Object, "spec", "releaseName")
	ns, _, _ := unstructured.NestedString(rec.Object, "spec", "namespace")
	return ns + "/" + name
}

// chartReady tells whether the record's chart is deployed as the record now
// asks.
func chartReady(rec *unstructured.Unstructured) bool {
	g, _, _ := unstructured.NestedInt64(rec.Object, "status", "observedGeneration")
	return g == rec.GetGeneration() && meta.IsStatusConditionTrue(clusterConditions(rec), "Ready")
}

// chartMessage says in short why a record is not ready.
func chartMessage(rec *unstructured.Unstructured) string {
	cond := meta.FindStatusCondition(clusterConditions(rec), "Ready")
	if cond == nil || cond.Status == metav1.ConditionTrue || (cond.Message == "" && cond.Reason == "") {
		return "in progress"
	}
	msg := cond.Reason
	if cond.Message != "" {
		msg = cond.Message
	}
	const most = 300
	if runes := []rune(msg); len(runes) > most {
		msg = string(runes[:most]) + "..."
	}
	return msg
}

// dropOldRecords deletes the records of charts that the new set has too, and
// returns their releases. CAAPH uninstalls a chart when it finds its record
// being deleted with its finalizer on. So the finalizer goes first, and the
// deletion holds only for the record as it is then: if CAAPH has put the
// finalizer back in between, nothing is deleted and the next round tries again.
// A chart the new set no longer has stays CAAPH's, which uninstalls it.
func (r *ClusterReconciler) dropOldRecords(ctx context.Context, charts chartSet, records []unstructured.Unstructured) ([]string, error) {
	var left []string
	for i := range records {
		rec := &records[i]
		if charts.names[rec.GetLabels()[labelChartProxy]] || !charts.releases[releaseOf(rec)] {
			continue
		}
		left = append(left, releaseOf(rec))
		base := client.MergeFromWithOptions(rec.DeepCopy(), client.MergeFromWithOptimisticLock{})
		// The pause keeps CAAPH from reacting to this patch.
		held := addHold(rec)
		if controllerutil.RemoveFinalizer(rec, finalizerChart) || held {
			if err := r.Patch(ctx, rec, base); err != nil {
				if err = ignoreConflict(client.IgnoreNotFound(err)); err != nil {
					return nil, err
				}
				continue
			}
		}
		if !rec.GetDeletionTimestamp().IsZero() {
			continue
		}
		uid, version := rec.GetUID(), rec.GetResourceVersion()
		if err := ignoreConflict(client.IgnoreNotFound(r.Delete(ctx, rec, client.Preconditions{UID: &uid, ResourceVersion: &version}))); err != nil {
			return nil, err
		}
	}
	slices.Sort(left)
	return left, nil
}

// partsOf lists the cluster's objects of one kind.
func (r *ClusterReconciler) partsOf(ctx context.Context, c *unstructured.Unstructured, gvk schema.GroupVersionKind) ([]*unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvk)
	if err := r.List(ctx, l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return nil, err
	}
	parts := make([]*unstructured.Unstructured, 0, len(l.Items))
	for i := range l.Items {
		parts = append(parts, &l.Items[i])
	}
	return parts, nil
}

// nodeParts lists the control plane and the pools.
func (r *ClusterReconciler) nodeParts(ctx context.Context, c *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	cp, err := r.partsOf(ctx, c, gvkControlPlane)
	if err != nil {
		return nil, err
	}
	pools, err := r.partsOf(ctx, c, gvkPool)
	return append(cp, pools...), err
}

// addHold pauses an object in memory and marks the pause as the move's,
// unless the object is paused already. It tells whether it did.
func addHold(o *unstructured.Unstructured) bool {
	ann := o.GetAnnotations()
	if _, paused := ann[annotationCAPIPaused]; paused {
		return false
	}
	if ann == nil {
		ann = map[string]string{}
	}
	ann[annotationCAPIPaused], ann[annotationHeld] = valueTrue, valueTrue
	o.SetAnnotations(ann)
	return true
}

// hold stops Cluster API from replacing the machines of the parts.
func (r *ClusterReconciler) hold(ctx context.Context, parts []*unstructured.Unstructured) error {
	for _, p := range parts {
		base := client.MergeFrom(p.DeepCopy())
		if !addHold(p) {
			continue
		}
		if err := client.IgnoreNotFound(r.Patch(ctx, p, base)); err != nil {
			return err
		}
	}
	return nil
}

// letGo ends a pause that a move set.
func (r *ClusterReconciler) letGo(ctx context.Context, o *unstructured.Unstructured) error {
	ann := o.GetAnnotations()
	if _, held := ann[annotationHeld]; !held {
		return nil
	}
	base := client.MergeFrom(o.DeepCopy())
	delete(ann, annotationCAPIPaused)
	delete(ann, annotationHeld)
	o.SetAnnotations(ann)
	return client.IgnoreNotFound(r.Patch(ctx, o, base))
}

// addAddressHooks gives workers of releases before standard-v0.3.1 the hook
// with which a node hands its LoadBalancer addresses over before it goes. The
// new add-on set, deployed by now, honours the label that follows.
func (r *ClusterReconciler) addAddressHooks(ctx context.Context, c *unstructured.Unstructured) error {
	machines, err := r.partsOf(ctx, c, gvkMachine)
	if err != nil {
		return err
	}
	for _, m := range machines {
		_, controlPlane := m.GetLabels()[labelCAPIControlPlane]
		ann := m.GetAnnotations()
		if _, hook := ann[AnnotationAddressHook]; hook || controlPlane || !m.GetDeletionTimestamp().IsZero() {
			continue
		}
		base := client.MergeFrom(m.DeepCopy())
		if ann == nil {
			ann = map[string]string{}
		}
		ann[AnnotationAddressHook] = ""
		m.SetAnnotations(ann)
		if err := r.Patch(ctx, m, base); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}

func statusCount(p *unstructured.Unstructured, field string) int64 {
	n, _, _ := unstructured.NestedInt64(p.Object, "status", field)
	return n
}

func specReplicas(p *unstructured.Unstructured) int64 {
	n, found, _ := unstructured.NestedInt64(p.Object, "spec", "replicas")
	if !found {
		return 1
	}
	return n
}

// replaced tells whether Cluster API has seen the part's present spec and all
// its machines are of it and available.
func replaced(p *unstructured.Unstructured) bool {
	want := specReplicas(p)
	return statusCount(p, "observedGeneration") == p.GetGeneration() && statusCount(p, "replicas") == want &&
		statusCount(p, "upToDateReplicas") == want && statusCount(p, "availableReplicas") == want
}
