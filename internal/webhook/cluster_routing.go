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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

const reasonNativeRoutingNotAllowed = "[NativeRoutingNotAllowed]"

// checkTopology refuses a move to another class, a version the class does
// not offer, then native routing the tenant may not use.
func (p ClusterPause) checkTopology(ctx context.Context, ns string, oldU, newU *unstructured.Unstructured) (string, error) {
	if denied := checkClassMove(oldU, newU); denied != "" {
		return denied, nil
	}
	if denied, err := p.checkVersion(ctx, oldU, newU); err != nil || denied != "" {
		return denied, err
	}
	return p.checkRouting(ctx, ns, oldU, newU)
}

// nativeRouting reports whether a Cluster asks for native routing.
func nativeRouting(u *unstructured.Unstructured) bool {
	b, _ := topologyVariable(u, controller.VariableNativeRouting).(bool)
	return b
}

// checkRouting refuses native routing in a tenant whose admin has not allowed
// it. Native routing turns off the Proxmox IP filter on the cluster's VMs, so
// a node taken over could send with another tenant's address (decision 0026).
// A cluster that already routes natively keeps doing so. oldU is nil on
// create. Outside a tenant namespace the admin decides alone.
func (p ClusterPause) checkRouting(ctx context.Context, ns string, oldU, newU *unstructured.Unstructured) (string, error) {
	if !nativeRouting(newU) || (oldU != nil && nativeRouting(oldU)) {
		return "", nil
	}
	t, err := p.tenantOf(ctx, ns)
	if err != nil || t == nil {
		return "", err
	}
	if t.Annotations[controller.AnnotationAllowNativeRouting] == annotationTrue {
		return "", nil
	}
	return reasonNativeRoutingNotAllowed + " tenant " + t.Name + " may not use nativeRouting: it turns off the Proxmox " +
		"IP filter that keeps a node to its tenant's addresses. Leave nativeRouting unset, or ask an admin to set " +
		"the annotation " + controller.AnnotationAllowNativeRouting + `: "true" on the Tenant.`, nil
}
