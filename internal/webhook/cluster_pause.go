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

// Package webhook holds the tenant operator's admission webhooks.
package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// ClusterPause sets spec.paused on every new Cluster in a tenant namespace
// (API contract, section 6, step 2). The operator grants and unpauses it.
// It also drops a `kurnik` variable a user wrote: only the platform sets it.
// On update it refuses any change to the platform's fields: annotations under
// kurnik.run/, the `kurnik` variable, and unpausing a cluster that is not
// granted. Which namespaces it sees is decided by the webhook configuration's
// namespaceSelector; which callers (the platform's controllers) are exempt by
// its matchConditions.
type ClusterPause struct{}

// +kubebuilder:webhook:path=/mutate-cluster-pause,mutating=true,failurePolicy=fail,sideEffects=None,groups=cluster.x-k8s.io,resources=clusters,verbs=create;update,versions=v1beta2,name=cluster-pause.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (ClusterPause) Handle(_ context.Context, req admission.Request) admission.Response {
	switch req.Operation {
	case admissionv1.Create:
	case admissionv1.Update:
		return checkUpdate(req)
	default:
		return admission.Allowed("")
	}
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal(req.Object.Raw, &u.Object); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if strings.HasPrefix(u.GetName(), "kurnik-") || strings.HasPrefix(u.GetName(), "proxmox-") {
		return admission.Denied("cluster names starting with kurnik- or proxmox- are reserved for the platform; choose another name")
	}
	if len(u.GetName()) > 32 {
		return admission.Denied("a cluster name has at most 32 characters, because VM names and tags are derived from it")
	}
	if paused, _, _ := unstructured.NestedBool(u.Object, "spec", "paused"); !paused {
		_ = unstructured.SetNestedField(u.Object, true, "spec", "paused")
		ann := u.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		ann["kurnik.run/paused-by-platform"] = "true"
		u.SetAnnotations(ann)
	}
	for k := range u.GetAnnotations() {
		if k == "kurnik.run/granted" || k == "kurnik.run/reserved" || k == "kurnik.run/controller-vmid" {
			return admission.Denied("annotation " + k + " is set by the platform only")
		}
	}
	vars, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "variables")
	kept := make([]any, 0, len(vars))
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == kurnikVar {
			continue
		}
		kept = append(kept, v)
	}
	if len(vars) > 0 {
		_ = unstructured.SetNestedSlice(u.Object, kept, "spec", "topology", "variables")
	}
	out, err := json.Marshal(u.Object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, out)
}

const (
	platformPrefix = "kurnik.run/"
	kurnikVar      = "kurnik"
)

// checkUpdate refuses changes to what only the platform may write. Without it
// a tenant owner, who may update its Clusters, could grant itself, move its
// VMIDs or point the volume cleanup at another tenant's volumes.
func checkUpdate(req admission.Request) admission.Response {
	oldU, newU := &unstructured.Unstructured{}, &unstructured.Unstructured{}
	if err := json.Unmarshal(req.OldObject.Raw, &oldU.Object); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if err := json.Unmarshal(req.Object.Raw, &newU.Object); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if k := changedPlatformAnnotation(oldU.GetAnnotations(), newU.GetAnnotations()); k != "" {
		return admission.Denied("annotation " + k + " is set by the platform only; leave it as it is")
	}
	oldVar, newVar := kurnikVariable(oldU), kurnikVariable(newU)
	restore := oldVar != nil && newVar == nil
	if !restore && !reflect.DeepEqual(oldVar, newVar) {
		return admission.Denied("the topology variable kurnik is set by the platform only; leave it as it is")
	}
	oldPaused, _, _ := unstructured.NestedBool(oldU.Object, "spec", "paused")
	newPaused, _, _ := unstructured.NestedBool(newU.Object, "spec", "paused")
	if oldPaused && !newPaused && oldU.GetAnnotations()[platformPrefix+"granted"] != "true" {
		return admission.Denied("this cluster is paused until the platform grants it; see its conditions for why it is waiting")
	}
	if !restore {
		return admission.Allowed("")
	}
	// A client-side apply of the user's own file replaces the whole list of
	// variables and so drops the platform's: put it back.
	vars, _, _ := unstructured.NestedSlice(newU.Object, "spec", "topology", "variables")
	vars = append(vars, map[string]any{"name": kurnikVar, "value": oldVar})
	if err := unstructured.SetNestedSlice(newU.Object, vars, "spec", "topology", "variables"); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	out, err := json.Marshal(newU.Object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, out)
}

// changedPlatformAnnotation returns the first kurnik.run/ annotation that was
// added, removed or changed, or "".
func changedPlatformAnnotation(oldA, newA map[string]string) string {
	for k, v := range newA {
		if strings.HasPrefix(k, platformPrefix) && oldA[k] != v {
			return k
		}
	}
	for k := range oldA {
		if _, ok := newA[k]; strings.HasPrefix(k, platformPrefix) && !ok {
			return k
		}
	}
	return ""
}

// kurnikVariable returns the value of the topology variable kurnik, or nil.
func kurnikVariable(u *unstructured.Unstructured) any {
	vars, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "variables")
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == kurnikVar {
			return m["value"]
		}
	}
	return nil
}
