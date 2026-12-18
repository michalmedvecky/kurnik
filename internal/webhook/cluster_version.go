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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Labels and annotation every ClusterClass of a release carries (console
// contract C5).
const (
	LabelClassFamily       = "kurnik.run/class-family"
	LabelRelease           = "kurnik.run/release"
	AnnotationKubeVersions = "kurnik.run/kubernetes-versions"

	reasonUnsupportedVersion = "[UnsupportedVersion]"
	reasonClassNotFound      = "[ClassNotFound]"
	reasonClassChange        = "[ClassChange]"
)

// checkClassMove refuses to move a granted cluster to another class
// (decision 0033). Each class release has its own add-on set, selected by a
// label the operator sets at the grant; handing a running cluster from one
// set to the other would uninstall its add-ons, Cilium among them, before
// the new set installs them again. A cluster not granted yet may still pick
// another class. oldU is nil on create.
func checkClassMove(oldU, newU *unstructured.Unstructured) string {
	if oldU == nil || oldU.GetAnnotations()[controller.AnnotationGranted] != annotationTrue {
		return ""
	}
	oldClass, _, _ := unstructured.NestedString(oldU.Object, "spec", "topology", "classRef", "name")
	newClass, _, _ := unstructured.NestedString(newU.Object, "spec", "topology", "classRef", "name")
	if oldClass == newClass {
		return ""
	}
	return fmt.Sprintf("%s Cluster %s runs class %s and cannot move to %s yet: moving a running cluster to another "+
		"class release is not supported in this kurnik release. Keep spec.topology.classRef.name %s, or create a new "+
		"cluster with class %s and move the workloads to it.", reasonClassChange, newU.GetName(), oldClass, newClass,
		oldClass, newClass)
}

// checkVersion refuses a Kubernetes version the cluster's class does not
// offer. It runs on create, and on update only when the version or the class
// changes, so a cluster on a version a newer release dropped can still be
// scaled. oldU is nil on create. A class without the annotation offers any
// version; a cluster without a version is left to Cluster API, which
// requires one.
func (p ClusterPause) checkVersion(ctx context.Context, oldU, newU *unstructured.Unstructured) (string, error) {
	version, _, _ := unstructured.NestedString(newU.Object, "spec", "topology", "version")
	class, _, _ := unstructured.NestedString(newU.Object, "spec", "topology", "classRef", "name")
	if version == "" || class == "" {
		return "", nil
	}
	if oldU != nil {
		oldVersion, _, _ := unstructured.NestedString(oldU.Object, "spec", "topology", "version")
		oldClass, _, _ := unstructured.NestedString(oldU.Object, "spec", "topology", "classRef", "name")
		if oldVersion == version && oldClass == class {
			return "", nil
		}
	}
	if p.Reader == nil {
		return "", fmt.Errorf("no reader to look up class %s", class)
	}
	cc := &unstructured.Unstructured{}
	cc.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: "ClusterClass"})
	if err := p.Reader.Get(ctx, client.ObjectKey{Namespace: ClassNamespace, Name: class}, cc); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Sprintf("%s Class %q does not exist. List the offered classes with "+
				"kubectl get clusterclasses -n %s and set spec.topology.classRef.name to one of them.",
				reasonClassNotFound, class, ClassNamespace), nil
		}
		return "", fmt.Errorf("reading class %s to check its Kubernetes versions: %w", class, err)
	}
	offered := OfferedVersions(cc.GetAnnotations())
	if offered == nil {
		return "", nil
	}
	want := strings.TrimPrefix(version, "v")
	for _, v := range offered {
		if strings.TrimPrefix(v, "v") == want {
			return "", nil
		}
	}
	return fmt.Sprintf("%s Class %q offers Kubernetes %s, not %s. Set spec.topology.version to one of them; "+
		"the first is recommended.", reasonUnsupportedVersion, class, strings.Join(offered, ", "), version), nil
}

// OfferedVersions returns the versions a class offers, recommended first,
// or nil when it does not say.
func OfferedVersions(ann map[string]string) []string {
	var out []string
	for v := range strings.SplitSeq(ann[AnnotationKubeVersions], ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
