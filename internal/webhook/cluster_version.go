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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// Labels and annotation every ClusterClass of a release carries (console
// contract C5).
const (
	LabelClassFamily       = controller.LabelClassFamily
	LabelRelease           = controller.LabelRelease
	AnnotationKubeVersions = "kurnik.run/kubernetes-versions"

	reasonUnsupportedVersion = "[UnsupportedVersion]"
	reasonClassNotFound      = "[ClassNotFound]"
)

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
	cc, denied, err := p.readClass(ctx, class)
	if err != nil || denied != "" {
		return denied, err
	}
	offered := OfferedVersions(cc.GetAnnotations())
	if offersVersion(offered, version) {
		return "", nil
	}
	return fmt.Sprintf("%s Class %q offers Kubernetes %s, not %s. Set spec.topology.version to one of them; "+
		"the first is recommended.", reasonUnsupportedVersion, class, strings.Join(offered, ", "), version), nil
}

// readClass reads one of the platform's classes; denied says that there is
// none of that name.
func (p ClusterPause) readClass(ctx context.Context, name string) (cc *unstructured.Unstructured, denied string, err error) {
	if p.Reader == nil {
		return nil, "", fmt.Errorf("no reader to look up class %s", name)
	}
	cc = &unstructured.Unstructured{}
	cc.SetGroupVersionKind(schema.GroupVersionKind{Group: groupCluster, Version: versionCluster, Kind: "ClusterClass"})
	if err := p.Reader.Get(ctx, client.ObjectKey{Namespace: ClassNamespace, Name: name}, cc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Sprintf("%s Class %q does not exist. List the offered classes with "+
				"kubectl get clusterclasses -n %s and set spec.topology.classRef.name to one of them.",
				reasonClassNotFound, name, ClassNamespace), nil
		}
		return nil, "", fmt.Errorf("reading class %s: %w", name, err)
	}
	return cc, "", nil
}

// offersVersion tells whether version is one of offered, or offered is nil.
func offersVersion(offered []string, version string) bool {
	return offered == nil || slices.ContainsFunc(offered, func(v string) bool {
		return strings.TrimPrefix(v, "v") == strings.TrimPrefix(version, "v")
	})
}

// OfferedVersions returns the versions a class offers, recommended first,
// or nil when it does not say.
func OfferedVersions(ann map[string]string) []string {
	return listed(ann[AnnotationKubeVersions])
}

// listed splits a comma-separated annotation; an empty one gives nil.
func listed(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
