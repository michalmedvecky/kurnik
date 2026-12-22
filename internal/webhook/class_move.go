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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const (
	// AnnotationMovesFrom lists, on a class release, the releases from which
	// a running cluster may move to it: those whose nodes its add-ons work on
	// and from which a move was tested. A class without it takes none.
	AnnotationMovesFrom = "kurnik.run/moves-from"

	reasonClassChange = "[ClassChange]"
)

// admitClassMove decides an update of a granted cluster that names another
// class, or that comes while the cluster moves (decision 0038). It admits a
// move by pausing the cluster and writing the move's state into its
// annotation, for the operator to carry out; moved says that it changed newU.
// A cluster not granted yet may pick another class freely.
func (p ClusterPause) admitClassMove(ctx context.Context, oldU, newU *unstructured.Unstructured) (moved bool, denied string, err error) {
	if oldU.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
		return false, "", nil
	}
	running, err := controller.ReadClassMove(oldU)
	if err != nil {
		return false, "", err
	}
	if denied := versionDuringMove(oldU, newU, running); denied != "" {
		return false, denied, nil
	}
	oldClass, newClass := className(oldU), className(newU)
	if oldClass == newClass {
		if running != nil && running.Paused() && !isPaused(newU) {
			// The user's own file does not have the platform's pause.
			return true, "", unstructured.SetNestedField(newU.Object, true, "spec", "paused")
		}
		return false, "", nil
	}

	move := controller.ClassMove{From: []string{oldClass}, To: newClass, Phase: controller.MovePreparing, Since: metav1.Now()}
	if running != nil && running.Cancellable() && newClass == running.From[0] {
		move.From, move.To, move.Phase = running.From, running.To, controller.MoveCancelling
	} else {
		if running != nil {
			if denied := cannotRedirect(newU, running, newClass); denied != "" {
				return false, denied, nil
			}
			move.From = append(slices.DeleteFunc(slices.Clone(running.From), func(r string) bool { return r == oldClass }), oldClass)
		}
		if denied, err := p.checkMove(ctx, oldU, newU, running, move.From); err != nil || denied != "" {
			return false, denied, err
		}
	}
	// Paused until the operator has prepared the move, or taken it back.
	if err := unstructured.SetNestedField(newU.Object, true, "spec", "paused"); err != nil {
		return false, "", err
	}
	return true, "", move.Write(newU)
}

// refuseMove starts every refusal of a move alike.
func refuseMove(u *unstructured.Unstructured, format string, args ...any) string {
	return fmt.Sprintf("%s Cluster %q ", reasonClassChange, u.GetName()) + fmt.Sprintf(format, args...)
}

// versionDuringMove refuses a new Kubernetes version together with a move:
// each replaces every node, and only one of them at a time is tested.
func versionDuringMove(oldU, newU *unstructured.Unstructured, running *controller.ClassMove) string {
	have := kubernetesVersion(oldU)
	switch {
	case kubernetesVersion(newU) == have:
		return ""
	case className(oldU) != className(newU):
		return refuseMove(newU, "changes its class and its Kubernetes version in one edit. Do one first, wait until it is done, "+
			"then the other. The version is now %s.", have)
	case running != nil:
		return refuseMove(newU, "is moving to class %s, and its Kubernetes version cannot change meanwhile. Keep "+
			"spec.topology.version %s until the move is done: its condition %s is then gone.", running.To, have,
			controller.ConditionClassMove)
	}
	return ""
}

// cannotRedirect says why a moving cluster cannot be sent to another class
// now. Once its add-ons have begun to change it can go on to a newer release.
func cannotRedirect(u *unstructured.Unstructured, running *controller.ClassMove, newClass string) string {
	switch {
	case running.Phase == controller.MoveCancelling:
		return refuseMove(u, "is still taking back its cancelled move to class %s. Try again in a few seconds.", running.To)
	case running.Cancellable():
		return refuseMove(u, "is about to move to class %s. To move it to %s instead, first set spec.topology.classRef.name "+
			"back to %s, which cancels the move.", running.To, newClass, running.From[0])
	case running.Phase == controller.MovePreparing:
		return refuseMove(u, "is about to move on to class %s. Try again when its condition %s says that the add-ons are being "+
			"updated.", running.To, controller.ConditionClassMove)
	}
	return ""
}

// checkMove refuses a move that the new class does not take, and one of a
// cluster that is not at rest. from lists the releases the cluster's nodes may
// be of; running is the move it is on already, or nil.
func (p ClusterPause) checkMove(ctx context.Context, oldU, newU *unstructured.Unstructured, running *controller.ClassMove,
	from []string) (string, error) {
	oldClass, newClass := className(oldU), className(newU)
	target, denied, err := p.readClass(ctx, newClass)
	if err != nil || denied != "" {
		return denied, err
	}
	accepted := listed(target.GetAnnotations()[AnnotationMovesFrom])
	for _, r := range from {
		if !slices.Contains(accepted, r) {
			return p.refuseRelease(ctx, newU, running, newClass, r)
		}
	}
	// A family's classes differ in more than their release, for example in the
	// number of control-plane nodes.
	source, denied, err := p.readClass(ctx, oldClass)
	if err != nil || denied != "" {
		return denied, err
	}
	if a, b := source.GetLabels()[LabelClassFamily], target.GetLabels()[LabelClassFamily]; a == "" || a != b {
		return refuseMove(newU, "runs a class of family %q, and %s is of family %q. A cluster moves only within its family.",
			a, newClass, b), nil
	}
	if offered := OfferedVersions(target.GetAnnotations()); !offersVersion(offered, kubernetesVersion(newU)) {
		return refuseMove(newU, "runs Kubernetes %s, which class %s does not offer (it offers %s), and a move keeps the version. "+
			"First upgrade the cluster to one of them on its present class, then move it.", kubernetesVersion(newU), newClass,
			strings.Join(offered, ", ")), nil
	}
	// Without its add-ons the move would wait, paused, for an administrator.
	addons := &unstructured.UnstructuredList{}
	addons.SetAPIVersion("addons.cluster.x-k8s.io/v1alpha1")
	addons.SetKind("HelmChartProxyList")
	if err := p.Reader.List(ctx, addons, client.InNamespace(ClassNamespace),
		client.MatchingLabels{controller.LabelAddonSet: newClass}); err != nil {
		return "", fmt.Errorf("listing the add-ons of class %s: %w", newClass, err)
	}
	if len(addons.Items) == 0 {
		return refuseMove(newU, "cannot move to class %s, whose add-ons are not installed. A platform administrator installs them "+
			"with kurnik init.", newClass), nil
	}
	if running != nil {
		return "", nil
	}
	if isPaused(oldU) || isPaused(newU) {
		return refuseMove(newU, "is paused, so it cannot move. Remove spec.paused first."), nil
	}
	if !controller.Settled(oldU) {
		return refuseMove(newU, "is still being changed: not all of its nodes are up to date, or Cluster API has not handled its "+
			"last change. Start the move when the conditions of the cluster show no rollout (RollingOut is False)."), nil
	}
	return "", nil
}

// refuseRelease refuses a move to a class that does not take clusters with
// nodes of release r, and names what does.
func (p ClusterPause) refuseRelease(ctx context.Context, u *unstructured.Unstructured, running *controller.ClassMove,
	newClass, r string) (string, error) {
	if running != nil {
		hint := ""
		if slices.Contains(running.From, newClass) {
			hint = " Its add-ons have begun to change, so it cannot go back."
		}
		return refuseMove(u, "is moving to class %s and cannot be sent on to %s, which does not take clusters with nodes of %s.%s "+
			"The way out of a problem is a newer release that takes them.", running.To, newClass, r, hint), nil
	}
	others, err := p.classesTaking(ctx, r, kubernetesVersion(u))
	if err != nil {
		return "", err
	}
	if len(others) == 0 {
		return refuseMove(u, "runs class %s and cannot move to %s; no class of this installation takes clusters from %s yet. Keep "+
			"spec.topology.classRef.name %s.", r, newClass, r, r), nil
	}
	return refuseMove(u, "runs class %s and cannot move to %s directly. Classes that take it: %s.", r, newClass,
		strings.Join(others, ", ")), nil
}

// classesTaking lists the classes to which a cluster of the class may move:
// those of its family that offer its version.
func (p ClusterPause) classesTaking(ctx context.Context, class, version string) ([]string, error) {
	all := &unstructured.UnstructuredList{}
	all.SetAPIVersion(groupCluster + "/" + versionCluster)
	all.SetKind("ClusterClassList")
	if err := p.Reader.List(ctx, all, client.InNamespace(ClassNamespace)); err != nil {
		return nil, fmt.Errorf("listing the classes that take a cluster of class %s: %w", class, err)
	}
	family := ""
	for i := range all.Items {
		if all.Items[i].GetName() == class {
			family = all.Items[i].GetLabels()[LabelClassFamily]
		}
	}
	var out []string
	for i := range all.Items {
		cc := &all.Items[i]
		if slices.Contains(listed(cc.GetAnnotations()[AnnotationMovesFrom]), class) &&
			cc.GetLabels()[LabelClassFamily] == family && offersVersion(OfferedVersions(cc.GetAnnotations()), version) {
			out = append(out, cc.GetName())
		}
	}
	slices.Sort(out)
	return out, nil
}

// className returns the name of the cluster's class.
func className(u *unstructured.Unstructured) string {
	name, _, _ := unstructured.NestedString(u.Object, "spec", "topology", "classRef", "name")
	return name
}

func isPaused(u *unstructured.Unstructured) bool {
	paused, _, _ := unstructured.NestedBool(u.Object, "spec", "paused")
	return paused
}

func kubernetesVersion(u *unstructured.Unstructured) string {
	version, _, _ := unstructured.NestedString(u.Object, "spec", "topology", "version")
	return version
}
