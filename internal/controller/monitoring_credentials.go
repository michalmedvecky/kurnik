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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// Credentials of workload clusters for the monitoring gateway (contract
// monitoring.md, section 3).
const (
	// CredentialsNamespace holds the gateway's copies of the credentials
	// and nothing else: the gateway may read every Secret there, and none
	// of the monitoring namespace's (its CA key, the object store's key).
	CredentialsNamespace = "kurnik-monitoring-credentials"
	// GatewayEndpointConfigMap, in the monitoring namespace, holds the
	// gateway's URL as tenant networks reach it (key url). kurnik init
	// writes it.
	GatewayEndpointConfigMap = "kurnik-monitoring-gateway"
	KeyGatewayURL            = "url"
	// GatewayTLSSecret is the gateway's serving certificate; its ca.crt is
	// what collectors trust.
	GatewayTLSSecret = "kurnik-monitoring-gateway-tls"
	KeyCA            = "ca.crt"

	// LabelMonitoringCluster selects a Cluster for its own credential's
	// ClusterResourceSet.
	LabelMonitoringCluster = "kurnik.run/monitoring-cluster"
	// LabelClusterNamespace names the namespace of the Cluster a gateway
	// credential belongs to; LabelClusterName names the Cluster.
	LabelClusterNamespace = "kurnik.run/cluster-namespace"

	// MonitoringSuffix names the cluster's copy: the resource Secret and
	// the ClusterResourceSet <cluster>-monitoring in the tenant namespace.
	MonitoringSuffix = "-monitoring"
	// keyResource is the resource Secret's one key: the manifest applied
	// in the workload cluster.
	keyResource = "credentials.yaml"
	// WorkloadMonitoringNamespace and WorkloadCredentialSecret are where
	// the collector finds its credential in the workload cluster.
	WorkloadMonitoringNamespace = "kurnik-monitoring"
	WorkloadCredentialSecret    = "kurnik-monitoring"
	// Keys of the workload cluster's Secret.
	KeyWorkloadToken = "token"
	KeyWorkloadURL   = "url"

	// variableManagedMonitoring lets a cluster's owner opt out.
	variableManagedMonitoring = "managedMonitoring"
	// resourceSetType is the Secret type ClusterResourceSets apply.
	resourceSetType = "addons.cluster.x-k8s.io/resource-set"
)

// GatewayCredentialName is the gateway's copy of a cluster's credential.
func GatewayCredentialName(namespace, cluster string) string {
	sum := sha256.Sum256([]byte(namespace + "/" + cluster))
	return "cred-" + hex.EncodeToString(sum[:])[:20]
}

// MonitoringCredentialsReconciler issues each granted Cluster of a tenant
// with managed monitoring one write-only token for the gateway, delivers it
// into the cluster and revokes it when the cluster goes or opts out.
type MonitoringCredentialsReconciler struct {
	client.Client
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=secrets;configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=clusterresourcesets,verbs=get;list;watch;create;update;patch;delete

// Reconcile keeps one Cluster's credential in place, or revokes it.
func (r *MonitoringCredentialsReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	err := r.Get(ctx, req.NamespacedName, c)
	if apierrors.IsNotFound(err) || (err == nil && !c.GetDeletionTimestamp().IsZero()) {
		// The cluster's copy goes with the Cluster (owner reference).
		return ctrl.Result{}, r.revokeGateway(ctx, req.Namespace, req.Name)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	tenantName := c.GetLabels()[LabelTenant]
	if c.GetAnnotations()[AnnotationGranted] != valueTrue || tenantName == "" ||
		c.GetNamespace() != TenantNamespace(tenantName) {
		// Not, or no longer, a granted cluster of its tenant.
		return ctrl.Result{}, r.revoke(ctx, c)
	}
	for _, name := range []string{MonitoringNamespace, CredentialsNamespace} {
		var ns corev1.Namespace
		if err := r.Get(ctx, client.ObjectKey{Name: name}, &ns); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err) // not installed
		}
	}
	var t kurnikv1.Tenant
	if err := r.Get(ctx, client.ObjectKey{Name: tenantName}, &t); apierrors.IsNotFound(err) {
		return ctrl.Result{}, r.revoke(ctx, c)
	} else if err != nil {
		return ctrl.Result{}, err
	}
	if !MonitoringEnabled(&t) || !managedMonitoring(c) {
		return ctrl.Result{}, r.revoke(ctx, c)
	}
	url, ca, why, err := r.endpoint(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if why != "" {
		r.event(c, "MonitoringNotReady", "kurnik gives this cluster no managed monitoring yet: "+why)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}

	// The token is kept only in the cluster's copy; the gateway's copy
	// holds its hash. Both must agree, or a new token is made.
	tenantID := MonitoringTenantID(&t)
	res := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + MonitoringSuffix}}
	token, err := r.currentToken(ctx, res, c.GetNamespace(), c.GetName(), tenantID)
	if err != nil {
		return ctrl.Result{}, err
	}
	if token == "" {
		var sum string
		if token, sum, err = monitoring.NewToken(); err != nil {
			return ctrl.Result{}, err
		}
		// The gateway's copy first: a token the cluster holds is always
		// one the gateway knows, once both writes are done.
		if err := r.writeGateway(ctx, t.Name, c.GetNamespace(), c.GetName(), tenantID, sum); err != nil {
			return ctrl.Result{}, err
		}
		logf.FromContext(ctx).Info("issued a monitoring credential", "cluster", req.NamespacedName)
	}
	manifest, err := workloadCredential(token, url, ca)
	if err != nil {
		return ctrl.Result{}, err
	}
	owner := metav1.OwnerReference{APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster,
		Name: c.GetName(), UID: c.GetUID(), Controller: new(true)}
	labels := map[string]string{LabelTenant: t.Name, LabelClusterName: c.GetName()}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, res, func() error {
		res.Labels = labels
		// Cluster API adds the ClusterResourceSet as an owner; keep it.
		res.OwnerReferences = withOwner(res.OwnerReferences, owner)
		res.Type = resourceSetType
		res.Data = map[string][]byte{keyResource: manifest}
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	crs.SetNamespace(c.GetNamespace())
	crs.SetName(c.GetName() + MonitoringSuffix)
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, crs, func() error {
		crs.SetLabels(labels)
		crs.SetOwnerReferences(withOwner(crs.GetOwnerReferences(), owner))
		crs.Object["spec"] = map[string]any{
			"strategy":        "Reconcile",
			"clusterSelector": map[string]any{"matchLabels": map[string]any{LabelMonitoringCluster: c.GetName()}},
			"resources":       []any{map[string]any{fieldKind: kindSecret, fieldName: res.Name}},
		}
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}
	if c.GetLabels()[LabelMonitoringCluster] != c.GetName() {
		patch := client.MergeFrom(c.DeepCopy())
		l := c.GetLabels()
		l[LabelMonitoringCluster] = c.GetName()
		c.SetLabels(l)
		if err := r.Patch(ctx, c, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// withOwner sets owner as the controller and keeps the other references.
func withOwner(refs []metav1.OwnerReference, owner metav1.OwnerReference) []metav1.OwnerReference {
	out := []metav1.OwnerReference{owner}
	for _, o := range refs {
		if o.UID != owner.UID && (o.Controller == nil || !*o.Controller) {
			out = append(out, o)
		}
	}
	return out
}

// managedMonitoring is the cluster's opt-out variable; on unless false.
func managedMonitoring(c *unstructured.Unstructured) bool {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var v any = true
	variable(vars, variableManagedMonitoring, &v)
	return v != false && v != "false"
}

// endpoint is the gateway's URL and CA, or why they are not there yet.
func (r *MonitoringCredentialsReconciler) endpoint(ctx context.Context) (url, ca, why string, err error) {
	var cm corev1.ConfigMap
	err = r.Get(ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap}, &cm)
	if apierrors.IsNotFound(err) {
		return "", "", fmt.Sprintf("ConfigMap %s/%s with the gateway's URL is missing; kurnik init writes it",
			MonitoringNamespace, GatewayEndpointConfigMap), nil
	}
	if err != nil {
		return "", "", "", err
	}
	url = cm.Data[KeyGatewayURL]
	if !strings.HasPrefix(url, "https://") {
		return "", "", fmt.Sprintf("ConfigMap %s/%s: %s %q is not an https:// URL",
			MonitoringNamespace, GatewayEndpointConfigMap, KeyGatewayURL, url), nil
	}
	var tls corev1.Secret
	err = r.Get(ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: GatewayTLSSecret}, &tls)
	if apierrors.IsNotFound(err) || (err == nil && len(tls.Data[KeyCA]) == 0) {
		return "", "", fmt.Sprintf("the gateway's certificate (Secret %s/%s, key %s) is not issued yet",
			MonitoringNamespace, GatewayTLSSecret, KeyCA), nil
	}
	if err != nil {
		return "", "", "", err
	}
	return strings.TrimRight(url, "/"), string(tls.Data[KeyCA]), "", nil
}

// currentToken is the token in the cluster's copy if the gateway's copy
// knows it for this tenant, else "".
func (r *MonitoringCredentialsReconciler) currentToken(ctx context.Context, res *corev1.Secret,
	namespace, cluster, tenantID string) (string, error) {
	if err := r.Get(ctx, client.ObjectKeyFromObject(res), res); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	// The manifest is the Namespace, then the Secret.
	docs := strings.Split(string(res.Data[keyResource]), yamlSeparator)
	var s corev1.Secret
	if err := yaml.Unmarshal([]byte(docs[len(docs)-1]), &s); err != nil || s.Kind != kindSecret {
		return "", nil //nolint:nilerr // an unreadable copy is replaced with a new token
	}
	token := s.StringData[KeyWorkloadToken]
	var gw corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: CredentialsNamespace, Name: GatewayCredentialName(namespace, cluster)}, &gw)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if token == "" || string(gw.Data[monitoring.KeySHA256]) != monitoring.Sum(token) ||
		string(gw.Data[monitoring.KeyTenantID]) != tenantID || string(gw.Data[monitoring.KeyRole]) != monitoring.RoleWrite {
		return "", nil
	}
	return token, nil
}

func (r *MonitoringCredentialsReconciler) writeGateway(ctx context.Context, tenant, namespace, cluster, tenantID, sum string) error {
	gw := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: CredentialsNamespace,
		Name: GatewayCredentialName(namespace, cluster)}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, gw, func() error {
		gw.Labels = map[string]string{monitoring.LabelCredential: valueTrue, LabelTenant: tenant,
			LabelClusterNamespace: namespace, LabelClusterName: cluster}
		gw.Data = map[string][]byte{monitoring.KeySHA256: []byte(sum), monitoring.KeyTenantID: []byte(tenantID),
			monitoring.KeyRole: []byte(monitoring.RoleWrite)}
		return nil
	})
	return err
}

const (
	yamlSeparator = "\n---\n"
	kindSecret    = "Secret"
	fieldKind     = "kind"
)

// workloadCredential is the manifest applied in the workload cluster.
func workloadCredential(token, url, ca string) ([]byte, error) {
	ns := corev1.Namespace{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: WorkloadMonitoringNamespace}}
	s := corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: kindSecret},
		ObjectMeta: metav1.ObjectMeta{Namespace: WorkloadMonitoringNamespace, Name: WorkloadCredentialSecret},
		StringData: map[string]string{KeyWorkloadToken: token, KeyWorkloadURL: url, KeyCA: ca}}
	a, err := yaml.Marshal(ns)
	if err != nil {
		return nil, err
	}
	b, err := yaml.Marshal(s)
	if err != nil {
		return nil, err
	}
	return append(append(a, []byte(yamlSeparator)...), b...), nil
}

// revoke removes both copies of the cluster's credential.
func (r *MonitoringCredentialsReconciler) revoke(ctx context.Context, c *unstructured.Unstructured) error {
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	crs.SetNamespace(c.GetNamespace())
	crs.SetName(c.GetName() + MonitoringSuffix)
	res := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + MonitoringSuffix}}
	for _, o := range []client.Object{crs, res} {
		// Only what kurnik made for this cluster; a user's object of the
		// same name stays.
		if err := r.Get(ctx, client.ObjectKeyFromObject(o), o); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		if o.GetLabels()[LabelClusterName] != c.GetName() || o.GetLabels()[LabelTenant] == "" {
			continue
		}
		if err := r.Delete(ctx, o); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return r.revokeGateway(ctx, c.GetNamespace(), c.GetName())
}

// revokeGateway removes the gateway's copy, which the gateway stops
// accepting at once.
func (r *MonitoringCredentialsReconciler) revokeGateway(ctx context.Context, namespace, cluster string) error {
	gw := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: CredentialsNamespace,
		Name: GatewayCredentialName(namespace, cluster)}}
	err := r.Delete(ctx, gw)
	if err == nil {
		logf.FromContext(ctx).Info("revoked a monitoring credential", "cluster", namespace+"/"+cluster)
	}
	return client.IgnoreNotFound(err)
}

func (r *MonitoringCredentialsReconciler) event(c *unstructured.Unstructured, reason, msg string) {
	logf.Log.Info(msg, "cluster", c.GetName(), "namespace", c.GetNamespace())
	if r.Recorder != nil {
		r.Recorder.Event(c, corev1.EventTypeWarning, reason, msg)
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *MonitoringCredentialsReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	// Every gateway credential maps back to its Cluster: one whose Cluster
	// is gone is revoked, also when that happened while the operator was
	// down (the first list brings every credential).
	credToCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		l := o.GetLabels()
		if o.GetNamespace() != CredentialsNamespace || l[monitoring.LabelCredential] != valueTrue {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: l[LabelClusterNamespace], Name: l[LabelClusterName]}}}
	})
	// The cluster's copy, changed or deleted by someone else.
	resToCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		name, ok := strings.CutSuffix(o.GetName(), MonitoringSuffix)
		if !ok || o.GetLabels()[LabelClusterName] != name || o.GetLabels()[LabelTenant] == "" {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	})
	// The gateway's URL or certificate: every cluster's copy changes.
	endpointToAll := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []ctrl.Request {
		if o.GetNamespace() != MonitoringNamespace || (o.GetName() != GatewayEndpointConfigMap && o.GetName() != GatewayTLSSecret) {
			return nil
		}
		return r.allClusters(ctx)
	})
	clusters := &ClusterControllersReconciler{Client: r.Client}
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Watches(&corev1.Secret{}, credToCluster).
		Watches(&corev1.Secret{}, resToCluster).
		Watches(&corev1.Secret{}, endpointToAll).
		Watches(&corev1.ConfigMap{}, endpointToAll).
		Watches(&corev1.Namespace{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []ctrl.Request {
			if o.GetName() != MonitoringNamespace && o.GetName() != CredentialsNamespace {
				return nil
			}
			return r.allClusters(ctx)
		})).
		Watches(&kurnikv1.Tenant{}, handler.EnqueueRequestsFromMapFunc(clusters.clustersOf),
			builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, deletionChanged))).
		Named("monitoring-credentials").
		Complete(r)
}

func (r *MonitoringCredentialsReconciler) allClusters(ctx context.Context) []ctrl.Request {
	return (&ClusterControllersReconciler{Client: r.Client}).clustersOf(ctx, &kurnikv1.ProxmoxEnvironment{})
}
