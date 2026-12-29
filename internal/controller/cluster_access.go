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

package controller

import (
	"context"
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// Console contract C7: how a tenant's owners reach their workload clusters.
const (
	// AccessSuffix names the ConfigMap <cluster>-access in the tenant
	// namespace: what a console or a CLI needs to build a kubeconfig.
	AccessSuffix = "-access"
	// Keys of the access ConfigMap.
	KeyAccessServer        = "server"
	KeyAccessCA            = "ca.crt"
	KeyAccessOIDCIssuerURL = "oidcIssuerURL"
	KeyAccessOIDCClientID  = "oidcClientID"
	// KeyAccessOIDCCA is the provider's CA certificate, if not a public one.
	KeyAccessOIDCCA = "oidcCA"
	// KeyAccessOIDCScopes are the scopes to ask the installation's provider
	// for. Absent for an owner's own provider, whose scopes kurnik cannot know.
	KeyAccessOIDCScopes = "oidcScopes"

	// ownersName names the ConfigMap and ClusterResourceSet that make a
	// tenant's owners cluster-admin in each of its workload clusters.
	ownersName = "kurnik-owners"

	fieldName     = "name"
	kindConfigMap = "ConfigMap"
)

var gvkClusterResourceSet = schema.GroupVersionKind{Group: "addons.cluster.x-k8s.io", Version: versionV1beta2,
	Kind: "ClusterResourceSet"}

// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=clusterresourcesets,verbs=get;list;watch;create;update;patch;delete

// ensureWorkloadOwners makes the tenant's owners cluster-admin in every
// granted cluster of the tenant, under the installation's OIDC prefix
// (decided by the product owner on 2026-12-16; decision 0025). Cluster API
// applies the binding through a ClusterResourceSet and keeps it in step
// with the owners. Without an identity provider both objects are removed;
// what Cluster API applied stays in the clusters.
func ensureWorkloadOwners(ctx context.Context, c client.Client, t *kurnikv1.Tenant, ns string, inst Installation) error {
	if inst.OIDCErr != nil {
		return nil // left as it is until the setting is corrected; grants say why
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: ownersName}}
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	crs.SetNamespace(ns)
	crs.SetName(ownersName)
	if inst.OIDC == nil {
		for _, o := range []client.Object{crs, cm} {
			if err := c.Delete(ctx, o); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
		return nil
	}
	binding, err := ownersBinding(t.Spec.Owners)
	if err != nil {
		return err
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, cm, func() error {
		cm.Labels = tenantLabels(t)
		cm.Data = map[string]string{"owners.yaml": string(binding)}
		return nil
	}); err != nil {
		return err
	}
	_, err = controllerutil.CreateOrUpdate(ctx, c, crs, func() error {
		crs.SetLabels(tenantLabels(t))
		crs.Object["spec"] = resourceSetSpec(LabelTenant, t.Name, kindConfigMap, ownersName)
		return nil
	})
	return err
}

// resourceSetSpec is the spec of a ClusterResourceSet that keeps one object,
// a ConfigMap or Secret of manifests, applied in the clusters with a label.
func resourceSetSpec(label, value, kind, name string) map[string]any {
	return map[string]any{
		"strategy":        "Reconcile",
		"clusterSelector": map[string]any{"matchLabels": map[string]any{label: value}},
		"resources":       []any{map[string]any{fieldKind: kind, fieldName: name}},
	}
}

// ensureWorkloadAccess gives the tenant's owners and its autoscalers their
// rights in the tenant's workload clusters.
func ensureWorkloadAccess(ctx context.Context, c client.Client, t *kurnikv1.Tenant, ns string, inst Installation) error {
	if err := ensureWorkloadOwners(ctx, c, t, ns, inst); err != nil {
		return err
	}
	return ensureAutoscalerRBAC(ctx, c, t, ns)
}

// ownersBinding is the ClusterRoleBinding applied in each workload cluster.
// It is written also without owners, so removing an owner removes access.
func ownersBinding(owners []string) ([]byte, error) {
	subjects := ownerSubjects(owners, false)
	for i := range subjects {
		subjects[i].Name = OIDCPrefix + subjects[i].Name
	}
	crb := rbacv1.ClusterRoleBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: "kurnik:tenant-owners"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindClusterRole, Name: "cluster-admin"},
		Subjects:   subjects,
	}
	b, err := yaml.Marshal(crb)
	if err != nil || len(subjects) > 0 {
		return b, err
	}
	// subjects is omitempty: spell out the empty list, so an update to the
	// cluster removes the last owner too.
	return append(b, []byte("subjects: []\n")...), nil
}

// ClusterAccessReconciler writes <cluster>-access for every granted Cluster
// in a tenant namespace: the API address, the cluster's CA certificate
// (never its key) and the OIDC issuer and client ID the cluster trusts.
// Owners may read it; they cannot read Secrets.
type ClusterAccessReconciler struct {
	client.Client
}

// Reconcile writes the access ConfigMap of one Cluster.
func (r *ClusterAccessReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if err := r.removeStale(ctx, c); err != nil {
		return ctrl.Result{}, err
	}
	if !c.GetDeletionTimestamp().IsZero() || c.GetAnnotations()[AnnotationGranted] != valueTrue {
		return ctrl.Result{}, nil
	}
	host, _, _ := unstructured.NestedString(c.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(c.Object, "spec", "controlPlaneEndpoint", "port")
	if host == "" || port == 0 {
		return ctrl.Result{}, nil // the Cluster is watched; it comes back when the address is set
	}
	var ca corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-ca"}, &ca); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil // the Secret is watched
		}
		return ctrl.Result{}, err
	}
	data := map[string]string{
		KeyAccessServer: "https://" + host + ":" + strconv.FormatInt(port, 10),
		KeyAccessCA:     string(ca.Data[corev1.TLSCertKey]),
	}
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var o struct {
		IssuerURL string `json:"issuerURL"`
		ClientID  string `json:"clientID"`
		CA        string `json:"ca"`
	}
	variable(vars, "oidc", &o)
	keepScopes := false
	if o.IssuerURL != "" {
		data[KeyAccessOIDCIssuerURL] = o.IssuerURL
		data[KeyAccessOIDCClientID] = o.ClientID
		if o.CA != "" {
			data[KeyAccessOIDCCA] = o.CA
		}
		if c.GetAnnotations()[AnnotationOIDC] == OIDCFromPlatform {
			inst, err := readInstallation(ctx, r.Client)
			if err != nil {
				return ctrl.Result{}, err
			}
			data[KeyAccessOIDCScopes] = platformScopes(inst, o.IssuerURL)
			// Settings that cannot be read say nothing about the scopes.
			keepScopes = inst.OIDCErr != nil
		}
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + AccessSuffix}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		if cm.Labels == nil {
			cm.Labels = map[string]string{}
		}
		cm.Labels[LabelClusterName] = c.GetName()
		cm.Labels["app.kubernetes.io/managed-by"] = "kurnik"
		if old := cm.Data[KeyAccessOIDCScopes]; keepScopes && old != "" {
			data[KeyAccessOIDCScopes] = old
		}
		cm.Data = data
		return controllerutil.SetOwnerReference(c, cm, r.Scheme())
	}); err != nil {
		return ctrl.Result{}, fmt.Errorf("writing ConfigMap %s: %w", cm.Name, err)
	}
	return ctrl.Result{}, nil
}

// platformScopes are the scopes of the installation's provider, if a cluster
// still uses that one: a cluster keeps its provider when the installation
// gets another.
func platformScopes(inst Installation, issuer string) string {
	if inst.OIDC == nil || inst.OIDC.IssuerURL != issuer || inst.OIDC.Scopes == "" {
		return DefaultOIDCScopes
	}
	return inst.OIDC.Scopes
}

// removeStale deletes a ConfigMap left by an earlier Cluster of the same
// name: until this Cluster has an address, there is nothing to say about it.
func (r *ClusterAccessReconciler) removeStale(ctx context.Context, c *unstructured.Unstructured) error {
	var cm corev1.ConfigMap
	key := client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + AccessSuffix}
	if err := r.Get(ctx, key, &cm); err != nil {
		return client.IgnoreNotFound(err)
	}
	for _, o := range cm.OwnerReferences {
		if o.UID == c.GetUID() {
			return nil
		}
	}
	return client.IgnoreNotFound(r.Delete(ctx, &cm, client.Preconditions{UID: &cm.UID}))
}

// clustersOfInstallation asks for every Cluster when the installation's
// settings change. If the list fails, a Cluster gets the new scopes with its
// next event or the next resync.
func (r *ClusterAccessReconciler) clustersOfInstallation(ctx context.Context, o client.Object) []ctrl.Request {
	if o.GetNamespace() != SystemNamespace || o.GetName() != InstallationConfigMap {
		return nil
	}
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkCluster)
	if err := r.List(ctx, l); err != nil {
		logf.FromContext(ctx).Error(err, "listing Clusters")
		return nil
	}
	reqs := make([]ctrl.Request, 0, len(l.Items))
	for i := range l.Items {
		reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&l.Items[i])})
	}
	return reqs
}

// SetupWithManager watches granted Clusters, their CA Secrets and the
// installation's settings.
func (r *ClusterAccessReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	caOfCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		name := o.GetLabels()[LabelClusterName]
		if name == "" || o.GetName() != name+"-ca" {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Owns(&corev1.ConfigMap{}).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.clustersOfInstallation),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.Secret{}, caOfCluster, builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Named("cluster-access").
		Complete(r)
}
