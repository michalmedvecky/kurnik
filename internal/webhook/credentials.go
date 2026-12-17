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
	"maps"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const reasonForeignCredentials = "[ForeignCredentials]"

// CredentialsNamespace refuses a Proxmox infrastructure object whose
// credentialsRef names a namespace other than its own. CAPMOX follows such a
// reference (spike S3a, learned 3), so an object in one tenant's namespace
// could provision with another tenant's token. The platform's classes write
// the reference with a name only, which CAPMOX resolves in the object's own
// namespace (decision 0019).
//
// Every credentialsRef anywhere in the object is checked, so a credentialsRef
// added to another kind by a later CAPMOX release is covered too. A template
// may name no namespace at all, not even its own: Cluster API copies it into
// every cluster's namespace, where that copy is made by an exempt platform
// controller and is not checked again. The platform's controllers are
// exempt by matchConditions (config/webhook), so CAPMOX and Cluster API never
// wait on the operator.
type CredentialsNamespace struct{}

// +kubebuilder:webhook:path=/validate-credentials-namespace,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=proxmoxclusters;proxmoxclustertemplates;proxmoxmachines;proxmoxmachinetemplates,verbs=create;update,versions=v1alpha2,name=credentials-namespace.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (CredentialsNamespace) Handle(_ context.Context, req admission.Request) admission.Response {
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	// The request's namespace is authoritative: the object's own may be
	// empty on create.
	ns := req.Namespace
	if ns == "" {
		ns = u.GetNamespace()
	}
	template := strings.HasSuffix(u.GetKind(), "Template")
	allowedNS := ns
	if template {
		allowedNS = ""
	}
	foreign := foreignCredentials(u.Object, allowedNS)
	if len(foreign) == 0 {
		return admission.Allowed("")
	}
	broken := make([]string, 0, len(foreign))
	for _, f := range foreign {
		if template {
			broken = append(broken, fmt.Sprintf("%s %s %q: %s.namespace is %q, but a template names no namespace: "+
				"it is copied into each cluster's own namespace, where the Secret is looked up. Remove %s.namespace.",
				reasonForeignCredentials, u.GetKind(), u.GetName(), f.path, f.namespace, f.path))
			continue
		}
		broken = append(broken, fmt.Sprintf("%s %s %q: %s.namespace is %q, but credentials are read only from "+
			"the object's own namespace %q, so that one tenant cannot use another's Proxmox token. Remove %s.namespace; "+
			"the Secret is then looked up in %q.", reasonForeignCredentials, u.GetKind(), u.GetName(), f.path,
			f.namespace, ns, f.path, ns))
	}
	return admission.Denied(denial(broken))
}

type foreignRef struct{ path, namespace string }

// foreignCredentials walks obj and returns every credentialsRef whose
// namespace is set and is not ns, by its path in the object. With ns empty,
// every namespace that is set is foreign.
func foreignCredentials(obj any, ns string) []foreignRef {
	var out []foreignRef
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				p := k
				if path != "" {
					p = path + "." + k
				}
				if strings.EqualFold(k, "credentialsRef") {
					if ref, ok := x[k].(map[string]any); ok {
						if n, found := ref["namespace"]; found {
							// An empty namespace means the object's own.
							s, isString := n.(string)
							if (!isString && n != nil) || (isString && s != "" && s != ns) {
								out = append(out, foreignRef{path: p, namespace: fmt.Sprint(n)})
							}
						}
					}
				}
				walk(x[k], p)
			}
		case []any:
			for i, e := range x {
				walk(e, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	walk(obj, "")
	return out
}
