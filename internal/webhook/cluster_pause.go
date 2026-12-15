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
	"strings"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// ClusterPause sets spec.paused on every new Cluster in a tenant namespace
// (API contract, section 6, step 2). The operator grants and unpauses it.
// It also drops a `kurnik` variable a user wrote: only the platform sets it.
// Which namespaces it sees is decided by the webhook configuration's
// namespaceSelector; which callers are exempt by its matchConditions.
type ClusterPause struct{}

// +kubebuilder:webhook:path=/mutate-cluster-pause,mutating=true,failurePolicy=fail,sideEffects=None,groups=cluster.x-k8s.io,resources=clusters,verbs=create,versions=v1beta2,name=cluster-pause.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (ClusterPause) Handle(_ context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Create {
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
		if m, ok := v.(map[string]any); ok && m["name"] == "kurnik" {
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
