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
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const (
	reasonRetainedVolumes = "[RetainedVolumes]"
	reasonVolumesUnknown  = "[VolumesUnknown]"

	// askCluster bounds the question to the cluster's API server. It is
	// shorter than the webhook's own time, so that the user gets an answer.
	askCluster = 8 * time.Second
	// maxNamedVolumes is how many volumes a refusal names.
	maxNamedVolumes = 5
)

// ClusterDelete refuses to delete a Cluster that has volumes with reclaim
// policy Retain: the operator deletes every volume with the cluster, and
// Retain says that its user wants to keep the data. When the cluster cannot
// say which volumes it has, that is a refusal too, because losing data is
// worse than asking once more. The owner agrees to the loss with the
// annotation kurnik.run/allow-delete-with-retained-volumes: "true".
type ClusterDelete struct {
	// Reader reads Secrets past the cache.
	Reader client.Reader
	// Retained is for tests; nil asks the cluster.
	Retained func(context.Context, client.Reader, *unstructured.Unstructured) ([]string, error)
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
	retained := d.Retained
	if retained == nil {
		retained = controller.RetainedVolumes
	}
	ctx, cancel := context.WithTimeout(ctx, askCluster)
	defer cancel()
	disks, err := retained(ctx, d.Reader, c)
	agree := fmt.Sprintf("kubectl -n %s annotate cluster %s %s=true", c.GetNamespace(), c.GetName(), controller.AnnotationDeleteRetained)
	switch {
	case err != nil:
		return admission.Denied(fmt.Sprintf("%s Cluster %q did not say whether it has volumes with reclaim policy Retain (%v), "+
			"and deleting the cluster deletes all its volumes. Try again when its API answers. If no data of the cluster is "+
			"needed, agree to the loss, then delete it: %s", reasonVolumesUnknown, c.GetName(), err, agree))
	case len(disks) > 0:
		named := strings.Join(disks[:min(len(disks), maxNamedVolumes)], ", ")
		if more := len(disks) - maxNamedVolumes; more > 0 {
			named += fmt.Sprintf(" and %d more", more)
		}
		return admission.Denied(fmt.Sprintf("%s Cluster %q has %d volumes with reclaim policy Retain (%s), and deleting the "+
			"cluster deletes them too. Copy the data you need. Then agree to the loss and delete the cluster: %s",
			reasonRetainedVolumes, c.GetName(), len(disks), named, agree))
	}
	return admission.Allowed("")
}
