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
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const (
	reasonRetainedVolumes = "[RetainedVolumes]"
	reasonVolumesUnknown  = "[VolumesUnknown]"

	// askCluster bounds the question to the cluster's API server. It is
	// shorter than the webhook's own time, so that the user gets an answer.
	askCluster = 8 * time.Second
)

// ClusterDelete refuses to delete a Cluster that has volumes with reclaim
// policy Retain. They stay, count against the tenant's quota and keep one of
// its controller VMIDs, so the owner should know. When the cluster cannot say
// which volumes it has, that is a refusal too: all of them would stay. The
// owner agrees with the annotation
// kurnik.run/allow-delete-with-retained-volumes: "true".
type ClusterDelete struct {
	// Retained names the volumes of a cluster that its user wants to keep, ""
	// for none.
	Retained func(context.Context, *unstructured.Unstructured) (string, error)
}

// +kubebuilder:webhook:path=/validate-cluster-delete,mutating=false,failurePolicy=fail,sideEffects=None,timeoutSeconds=15,groups=cluster.x-k8s.io,resources=clusters,verbs=delete,versions=v1beta2,name=cluster-delete.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (d ClusterDelete) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Delete {
		return admission.Allowed("")
	}
	c := &unstructured.Unstructured{}
	if err := c.UnmarshalJSON(req.OldObject.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	_, moving := c.GetAnnotations()[annotationDeleteForMove]
	if moving || !c.GetDeletionTimestamp().IsZero() || c.GetAnnotations()[controller.AnnotationDeleteRetained] == annotationTrue {
		return admission.Allowed("")
	}
	ctx, cancel := context.WithTimeout(ctx, askCluster)
	defer cancel()
	disks, err := d.Retained(ctx, c)
	agree := fmt.Sprintf("kubectl -n %s annotate cluster %s %s=true", c.GetNamespace(), c.GetName(), controller.AnnotationDeleteRetained)
	switch {
	case err != nil:
		return admission.Denied(fmt.Sprintf("%s Cluster %q did not say which reclaim policy its volumes have (%v). If it is deleted "+
			"without an answer, all its volumes stay and count against the tenant's quota, until you delete them as RetainedVolumes. "+
			"Try again when its API answers. If it never will, agree, then delete it: %s", reasonVolumesUnknown, c.GetName(), err, agree))
	case disks != "":
		return admission.Denied(fmt.Sprintf("%s Cluster %q has volumes with reclaim policy Retain: %s. They stay when the cluster "+
			"is deleted, count against the tenant's quota and keep one of its places for clusters, until you delete them as "+
			"RetainedVolumes. Agree, then delete the cluster: %s", reasonRetainedVolumes, c.GetName(), disks, agree))
	}
	return admission.Allowed("")
}
