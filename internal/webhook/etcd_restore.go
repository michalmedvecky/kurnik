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
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

const (
	reasonEtcdRestore = "[EtcdRestore]"

	// maxNamed is how many machines or snapshots a refusal names.
	maxNamed = 5
)

// refuseRestore starts every refusal about a restore alike.
func refuseRestore(u *unstructured.Unstructured, format string, args ...any) string {
	return fmt.Sprintf("%s Cluster %q ", reasonEtcdRestore, u.GetName()) + fmt.Sprintf(format, args...)
}

// admitRestore decides an update that asks for a restore of etcd, or that
// comes during one (decision 0039). It admits a restore by writing its state
// into an annotation, for the operator to carry out; started says that it
// changed newU. Without the confirmation it says what will be lost, so that
// neither kubectl nor the console can skip the question.
func (p ClusterPause) admitRestore(ctx context.Context, oldU, newU *unstructured.Unstructured) (started bool, denied string, err error) {
	had, want := oldU.GetAnnotations()[controller.AnnotationRestoreSnapshot], newU.GetAnnotations()[controller.AnnotationRestoreSnapshot]
	running, err := controller.ReadEtcdRestore(oldU)
	if err != nil {
		return false, "", err
	}
	if running != nil {
		return false, duringRestore(oldU, newU, running, had, want), nil
	}
	if want == "" || want == had {
		return false, "", nil
	}
	if denied, err := p.checkRestorable(ctx, oldU, newU); err != nil || denied != "" {
		return false, denied, err
	}
	s, denied, err := p.snapshotFor(ctx, oldU, want)
	if err != nil || denied != "" {
		return false, denied, err
	}
	ann := newU.GetAnnotations()
	if ann[controller.AnnotationRestoreConfirm] != want {
		loss, err := p.lossOf(ctx, oldU, s)
		return false, loss, err
	}
	// A confirmation is good for one restore.
	delete(ann, controller.AnnotationRestoreConfirm)
	newU.SetAnnotations(ann)
	now := metav1.Now()
	return true, "", controller.EtcdRestore{Snapshot: want, Time: s.Spec.Time, Phase: controller.RestoreSaving, Started: now, Since: now}.Write(newU)
}

// duringRestore says what of an update has to wait for the restore under way.
func duringRestore(oldU, newU *unstructured.Unstructured, running *controller.EtcdRestore, had, want string) string {
	switch {
	case className(oldU) != className(newU) || kubernetesVersion(oldU) != kubernetesVersion(newU):
		return refuseRestore(newU, "is being restored from the snapshot %s, and its class and Kubernetes version cannot change meanwhile. "+
			"Wait until its condition %s is no longer Unknown.", running.Snapshot, controller.ConditionEtcdRestore)
	case want == had || (want == "" && running.Cancellable()):
		return ""
	case running.Cancellable():
		return refuseRestore(newU, "is about to be restored from the snapshot %s. Remove annotation %s to cancel that; when the "+
			"condition %s says so, start the other restore.", running.Snapshot, controller.AnnotationRestoreSnapshot, controller.ConditionEtcdRestore)
	}
	return refuseRestore(newU, "is being restored from the snapshot %s, which can no longer be cancelled. Leave annotation %s as it is "+
		"until the condition %s is no longer Unknown.", running.Snapshot, controller.AnnotationRestoreSnapshot, controller.ConditionEtcdRestore)
}

// checkRestorable refuses a restore of a cluster that has no way to it now.
func (p ClusterPause) checkRestorable(ctx context.Context, oldU, newU *unstructured.Unstructured) (string, error) {
	if oldU.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
		return refuseRestore(newU, "does not run yet, so there is nothing to restore."), nil
	}
	if className(oldU) != className(newU) || kubernetesVersion(oldU) != kubernetesVersion(newU) {
		return refuseRestore(newU, "changes its class or Kubernetes version in the same edit. Do one, wait until it is done, then the other."), nil
	}
	if move, err := controller.ReadClassMove(oldU); err != nil {
		return "", err
	} else if move != nil {
		return refuseRestore(newU, "is moving to class %s. Wait until that is done: its condition %s is then gone.", move.To,
			controller.ConditionClassMove), nil
	}
	if isPaused(oldU) || isPaused(newU) {
		return refuseRestore(newU, "is paused, so it cannot be restored. Remove spec.paused first."), nil
	}
	class, denied, err := p.readClass(ctx, className(oldU))
	if err != nil || denied != "" {
		return denied, err
	}
	if class.GetAnnotations()[controller.AnnotationClassRestores] != annotationTrue {
		return refuseRestore(newU, "runs class %s, whose nodes cannot start from a backup. Move the cluster to a newer class release first; "+
			"kubectl get clusterclasses -n %s lists them. If its API is lost, a platform administrator can still take the data out of the "+
			"backup by hand.", className(oldU), ClassNamespace), nil
	}
	return "", nil
}

// snapshotFor reads the snapshot and refuses one that is not of this cluster
// or of too old a Kubernetes.
func (p ClusterPause) snapshotFor(ctx context.Context, u *unstructured.Unstructured, name string) (*kurnikv1.EtcdSnapshot, string, error) {
	s := &kurnikv1.EtcdSnapshot{}
	err := p.Reader.Get(ctx, client.ObjectKey{Namespace: u.GetNamespace(), Name: name}, s)
	if client.IgnoreNotFound(err) != nil {
		return nil, "", err
	}
	if apierrors.IsNotFound(err) || s.Spec.ClusterUID != string(u.GetUID()) {
		have, err := p.newestSnapshots(ctx, u)
		if err != nil {
			return nil, "", err
		}
		why := "has no snapshot %q."
		if s.Spec.ClusterUID != "" {
			why = "is not the one that snapshot %q is of. A cluster is restored only from its own snapshots."
		}
		return nil, refuseRestore(u, why+" %s", name, have), nil
	}
	now, err1 := version.ParseGeneric(kubernetesVersion(u))
	then, err2 := version.ParseGeneric(s.Spec.KubernetesVersion)
	if err1 != nil || err2 != nil {
		return nil, refuseRestore(u, "runs Kubernetes %q and the snapshot is of %q, which cannot be compared.", kubernetesVersion(u),
			s.Spec.KubernetesVersion), nil
	}
	// Kubernetes reads what the minor release before it has stored.
	if now.Major() != then.Major() || then.Minor() > now.Minor() || then.Minor()+1 < now.Minor() {
		return nil, refuseRestore(u, "runs Kubernetes %s, which does not read the data of %s that snapshot %s has. Choose a snapshot "+
			"of the same minor version or the one before.", kubernetesVersion(u), s.Spec.KubernetesVersion, name), nil
	}
	return s, "", nil
}

// newestSnapshots names the cluster's last snapshots.
func (p ClusterPause) newestSnapshots(ctx context.Context, u *unstructured.Unstructured) (string, error) {
	var l kurnikv1.EtcdSnapshotList
	if err := p.Reader.List(ctx, &l, client.InNamespace(u.GetNamespace())); err != nil {
		return "", err
	}
	var names []string
	for _, s := range l.Items {
		if s.Spec.ClusterUID == string(u.GetUID()) {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return "There is no snapshot of this cluster.", nil
	}
	slices.Sort(names) // the time is in the name
	slices.Reverse(names)
	return "Its last snapshots: " + named(names) + ".", nil
}

func named(names []string) string {
	if n := len(names) - maxNamed; n > 0 {
		return strings.Join(names[:maxNamed], ", ") + fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(names, ", ")
}

// lossOf says what a restore from s takes away, and how to go on.
func (p ClusterPause) lossOf(ctx context.Context, u *unstructured.Unstructured, s *kurnikv1.EtcdSnapshot) (string, error) {
	machines := &unstructured.UnstructuredList{}
	machines.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	machines.SetKind("MachineList")
	if err := p.Reader.List(ctx, machines, client.InNamespace(u.GetNamespace()), client.MatchingLabels{labelClusterName: u.GetName()}); err != nil {
		return "", err
	}
	var younger []string
	for i := range machines.Items {
		m := &machines.Items[i]
		created := m.GetCreationTimestamp()
		if _, controlPlane := m.GetLabels()["cluster.x-k8s.io/control-plane"]; !controlPlane && s.Spec.Time.Before(&created) {
			younger = append(younger, m.GetName())
		}
	}
	workers := ""
	if len(younger) > 0 {
		slices.Sort(younger)
		workers = " The cluster will not know the workers made since then and replaces them: " + named(younger) + "."
	}
	return refuseRestore(u, "would go back to its state of %s, %s ago (snapshot %s). All that was made or changed in it since then is "+
		"lost. What was deleted since then comes back, also rights and Secrets that were taken away.%s Volumes keep their present data. "+
		"All control-plane nodes are replaced; for some minutes the API does not answer and nothing is rescheduled. kurnik first takes a "+
		"snapshot of the present state, if etcd still answers. To confirm, set annotation %s to %s together with %s.",
		s.Spec.Time.UTC().Format("2006-01-02 15:04 MST"), age(time.Since(s.Spec.Time.Time)), s.Name, workers,
		controller.AnnotationRestoreConfirm, s.Name, controller.AnnotationRestoreSnapshot), nil
}

// age is a duration in its two largest units.
func age(d time.Duration) string {
	m := max(int(d.Minutes()), 0)
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m < 24*60:
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("%d d %d h", m/60/24, m/60%24)
}
