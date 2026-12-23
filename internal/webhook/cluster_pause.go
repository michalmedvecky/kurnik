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
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// ClusterPause sets spec.paused on every new Cluster in a tenant namespace
// (API contract, section 6, step 2). The operator grants and unpauses it.
// It also drops a `kurnik` variable a user wrote: only the platform sets it.
// On update it refuses any change to the platform's fields: annotations under
// kurnik.run/, the `kurnik` variable, and unpausing a cluster that is not
// granted. Which namespaces it sees is decided by the webhook configuration's
// namespaceSelector; which callers (the platform's controllers) are exempt by
// its matchConditions.
//
// It also answers quota (console contract, C6): a new cluster gets warnings
// with what it reserves and whether it will wait, and a granted cluster
// that grows past the tenant's quota is refused; when the growth fits, its
// reservation is raised in the same request.
type ClusterPause struct {
	// Reader reads Tenants, Namespaces and Clusters past the cache, so it
	// sees reservations raised a moment ago.
	Reader client.Reader
}

// The webhook is not reinvoked (reinvocationPolicy Never, the default): on
// reinvocation checkUpdate would refuse its own raise of kurnik.run/reserved.
// +kubebuilder:webhook:path=/mutate-cluster-pause,reinvocationPolicy=Never,mutating=true,failurePolicy=fail,sideEffects=None,groups=cluster.x-k8s.io,resources=clusters,verbs=create;update,versions=v1beta2,name=cluster-pause.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (p ClusterPause) Handle(ctx context.Context, req admission.Request) admission.Response {
	switch req.Operation {
	case admissionv1.Create:
	case admissionv1.Update:
		return warnTooLate(req, p.checkUpdate(ctx, req))
	default:
		return admission.Allowed("")
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if broken := createRules(u); len(broken) > 0 {
		return admission.Denied(denial(broken))
	}
	if paused, _, _ := unstructured.NestedBool(u.Object, "spec", "paused"); !paused {
		_ = unstructured.SetNestedField(u.Object, true, "spec", "paused")
		ann := u.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		ann[annotationPausedByPlatform] = annotationTrue
		u.SetAnnotations(ann)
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
	if denied, err := p.checkTopology(ctx, req.Namespace, nil, u); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	if _, denied, err := p.checkOIDC(ctx, req, nil, u); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	if denied, err := p.checkWaiting(ctx, req.Namespace, u.GetName()); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	stripOverrides(u)
	out, err := json.Marshal(u.Object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	warnings, err := p.createWarnings(ctx, req.Namespace, u)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, out).WithWarnings(warnings...)
}

const (
	annotationPausedByPlatform = "kurnik.run/paused-by-platform"

	annotationTrue = "true"
	platformPrefix = "kurnik.run/"
	kurnikVar      = "kurnik"
)

// checkUpdate refuses changes to what only the platform may write. Without it
// a tenant owner, who may update its Clusters, could grant itself, move its
// VMIDs or point the volume cleanup at another tenant's volumes.
func (p ClusterPause) checkUpdate(ctx context.Context, req admission.Request) admission.Response {
	oldU, newU := &unstructured.Unstructured{}, &unstructured.Unstructured{}
	if err := oldU.UnmarshalJSON(req.OldObject.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if err := newU.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	oldVar, newVar := kurnikVariable(oldU), kurnikVariable(newU)
	restore := oldVar != nil && newVar == nil
	if broken := updateRules(oldU, newU, restore); len(broken) > 0 {
		return admission.Denied(denial(broken))
	}
	limited, denied, err := p.checkOIDC(ctx, req, oldU, newU)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	oldOIDC, ownOIDC := keepPlatformOIDC(oldU, newU, platformAdmin(req.UserInfo))
	if f := droppedFinalizer(oldU, newU); f != "" && !platformAdmin(req.UserInfo) {
		return admission.Denied(fmt.Sprintf("%s Cluster %q loses finalizer %s, with which the platform cleans up what "+
			"the cluster has outside it. Leave it; the platform removes it when that is done. If the deletion does not "+
			"end, ask a platform administrator.", reasonPlatformField, newU.GetName(), f))
	}
	refs := restorePlatformFields(oldU, newU)
	// Before the version check, whose advice is not for a cluster that moves.
	begun, denied, err := p.admitStateChange(ctx, oldU, newU)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	if denied, err := p.checkTopology(ctx, req.Namespace, oldU, newU); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	} else if denied != "" {
		return admission.Denied(denied)
	}
	raise, denied, err := p.checkGrowth(ctx, req.Namespace, oldU, newU)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if denied != "" {
		return admission.Denied(denied)
	}
	if !restore && oldOIDC == nil && !ownOIDC && !limited && !refs && !begun && raise == "" {
		return admission.Allowed("")
	}
	if raise != "" {
		ann := newU.GetAnnotations()
		ann[controller.AnnotationReserved] = raise
		newU.SetAnnotations(ann)
	}
	// A client-side apply of the user's own file replaces the whole list of
	// variables and so drops the platform's: put them back.
	vars, _, _ := unstructured.NestedSlice(newU.Object, "spec", "topology", "variables")
	if restore {
		vars = append(vars, map[string]any{"name": kurnikVar, "value": oldVar})
	}
	if oldOIDC != nil {
		vars = append(vars, map[string]any{"name": "oidc", "value": oldOIDC})
	}
	if restore || oldOIDC != nil {
		if err := unstructured.SetNestedSlice(newU.Object, vars, "spec", "topology", "variables"); err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
	}
	out, err := json.Marshal(newU.Object)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	return admission.PatchResponseFromRaw(req.Object.Raw, out)
}

// keepPlatformOIDC looks at the platform's variable oidc in an update. It
// returns the old value when the update drops it: it goes back, because
// without it the control plane would roll without sign-in, and the owners
// could not reach their cluster. own says that an owner chose a provider of
// their own, and that newU has lost the platform's mark.
func keepPlatformOIDC(oldU, newU *unstructured.Unstructured, admin bool) (dropped any, own bool) {
	if oldU.GetAnnotations()[controller.AnnotationOIDC] != controller.OIDCFromPlatform {
		return nil, false
	}
	have, now := topologyVariable(oldU, controller.VariableOIDC), topologyVariable(newU, controller.VariableOIDC)
	switch {
	case now == nil:
		return have, false
	case admin || reflect.DeepEqual(now, have):
		return nil, false // An administrator's change is still the platform's choice.
	}
	ann := newU.GetAnnotations()
	delete(ann, controller.AnnotationOIDC)
	newU.SetAnnotations(ann)
	return nil, true
}

// admitStateChange decides what a restore of etcd or a move to another class
// has to say to an update. changed says that it changed newU.
func (p ClusterPause) admitStateChange(ctx context.Context, oldU, newU *unstructured.Unstructured) (changed bool, denied string, err error) {
	restored, denied, err := p.admitRestore(ctx, oldU, newU)
	if err != nil || denied != "" {
		return false, denied, err
	}
	moved, denied, err := p.admitClassMove(ctx, oldU, newU)
	return restored || moved, denied, err
}

// droppedFinalizer returns a finalizer of the platform or of Cluster API that
// an update removes, or "". Without them a Cluster goes at once, and what it
// has on Proxmox and in the management cluster stays, counted by no quota.
func droppedFinalizer(oldU, newU *unstructured.Unstructured) string {
	kept := newU.GetFinalizers()
	for _, f := range oldU.GetFinalizers() {
		if (strings.HasPrefix(f, platformPrefix) || strings.Contains(f, "cluster.x-k8s.io")) && !slices.Contains(kept, f) {
			return f
		}
	}
	return ""
}

// platformAdmin tells whether the user has every right in the management
// cluster: who repairs a deletion that hangs. The groups are kubeadm's.
func platformAdmin(u authenticationv1.UserInfo) bool {
	return slices.Contains(u.Groups, "system:masters") || slices.Contains(u.Groups, "kubeadm:cluster-admins")
}

// changedPlatformAnnotation returns the first annotation of the platform's that
// was added, removed or changed, or "".
func changedPlatformAnnotation(oldA, newA map[string]string) string {
	for k, v := range newA {
		if strings.HasPrefix(k, platformPrefix) && oldA[k] != v && !ownersAnnotation(k) {
			return k
		}
	}
	for k := range oldA {
		if _, ok := newA[k]; strings.HasPrefix(k, platformPrefix) && !ok && !ownersAnnotation(k) {
			return k
		}
	}
	return ""
}

// kurnikVariable returns the value of the topology variable kurnik, or nil.
func kurnikVariable(u *unstructured.Unstructured) any { return topologyVariable(u, kurnikVar) }

// topologyVariable returns the value of a topology variable, or nil.
func topologyVariable(u *unstructured.Unstructured, name string) any {
	vars, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "variables")
	for _, v := range vars {
		if m, ok := v.(map[string]any); ok && m["name"] == name {
			return m["value"]
		}
	}
	return nil
}

// ClassNamespace is where the platform's ClusterClasses live.
const ClassNamespace = "kurnik-system"

// overrideLists returns the paths of every per-part variable override list:
// the control plane's and each worker pool's (Cluster API v1beta2).
func overrideLists(u *unstructured.Unstructured) [][]string {
	mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
	paths := make([][]string, 0, 1+len(mds))
	paths = append(paths, []string{"spec", "topology", "controlPlane", "variables", "overrides"})
	for i := range mds {
		paths = append(paths, []string{"md", strconv.Itoa(i)})
	}
	return paths
}

// overrides returns the override list at a path from overrideLists.
func overrides(u *unstructured.Unstructured, path []string) []any {
	if path[0] != "md" {
		l, _, _ := unstructured.NestedSlice(u.Object, path...)
		return l
	}
	mds, _, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
	i, _ := strconv.Atoi(path[1])
	md, _ := mds[i].(map[string]any)
	l, _, _ := unstructured.NestedSlice(md, "variables", "overrides")
	return l
}

// kurnikOverrides lists every override of the kurnik variable, by part.
func kurnikOverrides(u *unstructured.Unstructured) map[string]any {
	out := map[string]any{}
	for _, p := range overrideLists(u) {
		for _, v := range overrides(u, p) {
			if m, ok := v.(map[string]any); ok && m["name"] == kurnikVar {
				out[strings.Join(p, "/")] = m["value"]
			}
		}
	}
	return out
}

// stripOverrides drops every override of the kurnik variable. The class
// reads the platform's values (VMID range, pool, network) per part, so an
// override would replace them for that part.
func stripOverrides(u *unstructured.Unstructured) {
	drop := func(l []any) []any {
		kept := make([]any, 0, len(l))
		for _, v := range l {
			if m, ok := v.(map[string]any); ok && m["name"] == kurnikVar {
				continue
			}
			kept = append(kept, v)
		}
		return kept
	}
	// Cluster API requires at least one override when the list is there:
	// an emptied list is removed, and so is a variables block left empty.
	set := func(obj map[string]any, l []any, path ...string) {
		if len(l) > 0 {
			_ = unstructured.SetNestedSlice(obj, l, path...)
			return
		}
		unstructured.RemoveNestedField(obj, path...)
		if v, found, _ := unstructured.NestedMap(obj, path[:len(path)-1]...); found && len(v) == 0 {
			unstructured.RemoveNestedField(obj, path[:len(path)-1]...)
		}
	}
	cp := []string{"spec", "topology", "controlPlane", "variables", "overrides"}
	if l, found, _ := unstructured.NestedSlice(u.Object, cp...); found {
		set(u.Object, drop(l), cp...)
	}
	mds, found, _ := unstructured.NestedSlice(u.Object, "spec", "topology", "workers", "machineDeployments")
	if !found {
		return
	}
	for i, m := range mds {
		md, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if l, found, _ := unstructured.NestedSlice(md, "variables", "overrides"); found {
			set(md, drop(l), "variables", "overrides")
			mds[i] = md
		}
	}
	_ = unstructured.SetNestedSlice(u.Object, mds, "spec", "topology", "workers", "machineDeployments")
}
