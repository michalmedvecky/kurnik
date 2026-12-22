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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// conditionAvailable is Cluster API's summary condition of a Cluster.
// `clusterctl describe cluster` shows its reason and message on the
// Cluster's row.
const conditionAvailable = "Available"

// A Cluster that waits for its grant is paused, and Cluster API does not
// reconcile a paused Cluster: it sets only the Paused condition, so
// `clusterctl describe cluster` shows a bare row. While the platform holds
// the Cluster paused, kurnik writes the refusal as Available=False with the
// refusal's reason and message, and removes it at the grant, before Cluster
// API starts and owns the condition again.

// clusterConditions reads status.conditions of an unstructured Cluster.
func clusterConditions(c *unstructured.Unstructured) []metav1.Condition {
	raw, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	conds := make([]metav1.Condition, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var cond metav1.Condition
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &cond); err != nil {
			continue
		}
		conds = append(conds, cond)
	}
	return conds
}

// setClusterConditions writes status.conditions of an unstructured Cluster.
func setClusterConditions(c *unstructured.Unstructured, conds []metav1.Condition) error {
	raw := make([]any, 0, len(conds))
	for i := range conds {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&conds[i])
		if err != nil {
			return err
		}
		raw = append(raw, m)
	}
	return unstructured.SetNestedSlice(c.Object, raw, "status", "conditions")
}

// clusterPaused tells whether the Cluster's spec.paused is true.
func clusterPaused(c *unstructured.Unstructured) bool {
	paused, _, _ := unstructured.NestedBool(c.Object, "spec", "paused")
	return paused
}

// showRefusal writes the refusal into the paused Cluster's Available
// condition. It writes nothing when the condition already says so, and
// nothing on a running Cluster, whose Available condition Cluster API owns.
// A conflict is left to the next reconcile.
func (r *ClusterReconciler) showRefusal(ctx context.Context, c *unstructured.Unstructured, reason, msg string) error {
	if !clusterPaused(c) {
		return nil
	}
	conds := clusterConditions(c)
	if !meta.SetStatusCondition(&conds, metav1.Condition{
		Type:               conditionAvailable,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: c.GetGeneration(),
	}) {
		return nil
	}
	if err := setClusterConditions(c, conds); err != nil {
		return err
	}
	if err := r.Status().Update(ctx, c); err != nil && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

// clearRefusal removes the Available condition that showRefusal wrote on a
// Cluster the platform paused, so
// that a granted Cluster does not show a stale refusal until Cluster API
// first reconciles it. It writes a copy and moves c to the new
// resourceVersion, keeping c's unsaved changes.
func (r *ClusterReconciler) clearRefusal(ctx context.Context, c *unstructured.Unstructured) error {
	// Cluster API never sets Available on a Cluster that was paused since
	// its creation, so any Available=False on it is a refusal of kurnik's,
	// whichever reason it carries.
	if c.GetAnnotations()[AnnotationPausedByPlatform] != valueTrue || !clusterPaused(c) {
		return nil
	}
	conds := clusterConditions(c)
	cond := meta.FindStatusCondition(conds, conditionAvailable)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		return nil
	}
	meta.RemoveStatusCondition(&conds, conditionAvailable)
	s := c.DeepCopy()
	if err := setClusterConditions(s, conds); err != nil {
		return err
	}
	if err := r.Status().Update(ctx, s); err != nil {
		return err
	}
	c.SetResourceVersion(s.GetResourceVersion())
	return nil
}

// ignoreConflict drops the error of a write that lost to another; the next
// reconcile tries again.
func ignoreConflict(err error) error {
	if apierrors.IsConflict(err) {
		return nil
	}
	return err
}
