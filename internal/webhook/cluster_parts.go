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

	admissionv1 "k8s.io/api/admission/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	reasonPartOfCluster = "[PartOfCluster]"
	kindCluster         = "Cluster"

	// AnnotationAllowPartDelete lets an administrator delete one part of a
	// running cluster on purpose, for example a Machine to replace a node.
	AnnotationAllowPartDelete = "kurnik.run/allow-part-delete"
	// annotationDeleteForMove is set by clusterctl move on what it deletes
	// from the source cluster, for webhooks like this one.
	annotationDeleteForMove = "clusterctl.cluster.x-k8s.io/delete-for-move"
)

// ClusterParts refuses to delete an object that belongs to a Cluster while
// the Cluster itself is not being deleted: the ProxmoxCluster, the control
// plane, Machines, worker pools, bootstrap configs, address claims. Deleting
// one of them by hand leaves the cluster half deleted (lab finding: a deleted
// ProxmoxCluster stayed Terminating under a running Cluster). Deleting the
// Cluster deletes its parts in the right order.
//
// An object belongs to a Cluster by Cluster API's label
// cluster.x-k8s.io/cluster-name or an owner reference to a Cluster. Allowed:
// objects of no Cluster, of a Cluster that is gone or being deleted, objects
// annotated kurnik.run/allow-part-delete: "true" or marked by clusterctl move.
// The platform's controllers and Kubernetes' own (garbage collector,
// namespace deletion) are exempt by matchConditions, which also send only
// parts of a Cluster here: deleting a Cluster itself never waits on the
// operator.
type ClusterParts struct {
	// Reader reads Clusters past the cache.
	Reader client.Reader
}

// +kubebuilder:webhook:path=/validate-cluster-parts,mutating=false,failurePolicy=fail,sideEffects=None,groups=cluster.x-k8s.io;infrastructure.cluster.x-k8s.io;controlplane.cluster.x-k8s.io;bootstrap.cluster.x-k8s.io;ipam.cluster.x-k8s.io,resources=*,verbs=delete,versions=*,name=cluster-parts.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (p ClusterParts) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Delete {
		return admission.Allowed("")
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(req.OldObject.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if req.Kind.Group == groupCluster && (req.Kind.Kind == kindCluster || req.Kind.Kind == "ClusterClass") {
		return admission.Allowed("")
	}
	ann := u.GetAnnotations()
	// clusterctl sets its annotation with an empty value.
	_, moving := ann[annotationDeleteForMove]
	if ann[AnnotationAllowPartDelete] == annotationTrue || moving {
		return admission.Allowed("")
	}
	name := owningCluster(u)
	if name == "" {
		return admission.Allowed("")
	}
	if p.Reader == nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("no reader to look up Cluster %s", name))
	}
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: kindCluster})
	ns := req.Namespace
	if ns == "" {
		ns = u.GetNamespace()
	}
	if err := p.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, c); err != nil {
		if apierrors.IsNotFound(err) {
			return admission.Allowed("")
		}
		return admission.Errored(http.StatusInternalServerError,
			fmt.Errorf("reading Cluster %s to check whether it is being deleted: %w; try again", name, err))
	}
	if !c.GetDeletionTimestamp().IsZero() {
		return admission.Allowed("")
	}
	kind := req.Kind.Kind
	if kind == "" {
		kind = u.GetKind()
	}
	return admission.Denied(fmt.Sprintf("%s %s %q is part of Cluster %q, which is not being deleted; deleting "+
		"only this part leaves the cluster half deleted. To remove the cluster, delete the Cluster %q instead. "+
		"An administrator who means to delete this part, for example a Machine to replace a node, first sets "+
		"the annotation %s: \"true\" on it.",
		reasonPartOfCluster, kind, u.GetName(), name, name, AnnotationAllowPartDelete))
}

// owningCluster returns the name of the Cluster u belongs to, or "".
func owningCluster(u *unstructured.Unstructured) string {
	if name := u.GetLabels()[labelClusterName]; name != "" {
		return name
	}
	for _, o := range u.GetOwnerReferences() {
		if o.Kind == kindCluster && strings.HasPrefix(o.APIVersion, groupCluster+"/") {
			return o.Name
		}
	}
	return ""
}
