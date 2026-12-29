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
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	apiserverv1 "k8s.io/apiserver/pkg/apis/apiserver/v1"
	"k8s.io/client-go/util/keyutil"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/yaml"
)

// ImageHostedEtcd is the datastore of a hosted control plane, the version
// kubeadm gives Kubernetes 1.36. Clusters of 1.37 run on it too; they only
// lack the streamed lists of etcd 3.7.
var ImageHostedEtcd = "registry.k8s.io/etcd:3.6.8-0" +
	"@sha256:397189418d1a00e500c0605ad18d1baf3b541a1004d768448c367e48071622e5"

const (
	// hostedClassPrefix starts the name of every release of the class hosted.
	hostedClassPrefix = "hosted-"
	// HostedEtcdSuffix names a hosted cluster's etcd: its StatefulSet,
	// Service and Secret (<cluster>-etcd).
	HostedEtcdSuffix = "-etcd"
	// HostedEtcdData is where the etcd has its volume, and HostedEtcdDir its
	// data directory in there. kurnik backup and restore use both.
	HostedEtcdData = "/var/lib/etcd"
	HostedEtcdDir  = HostedEtcdData + "/data"
	// HostedFirstPort is the first of the node ports of hosted clusters, two
	// for each of HostedClusters: API server, then Konnectivity. kurnik init
	// publishes them on the management host.
	HostedFirstPort = 30000
	HostedClusters  = 20
	// maxHostedReplicas is what the fixed quota amount is meant for.
	maxHostedReplicas  = 2
	hostedPolicySuffix = "-control-plane"
	// hostedDenySuffix names the policy that closes all control plane pods.
	hostedDenySuffix = "-control-plane-deny"
	// hostedAuthSuffix names the ConfigMap with the API server's
	// authentication configuration, which the class mounts.
	hostedAuthSuffix = "-authentication"
	// hostedAPIServerSuffix names the ConfigMap with the API server's
	// admission and audit settings, which the class mounts from
	// hosted-v0.3.0 on.
	hostedAPIServerSuffix = "-apiserver"
	// finalizerDatastore keeps a hosted Cluster, and so its etcd, until its
	// control plane is gone: Kamaji cleans up in the etcd as the last thing.
	finalizerDatastore = "kurnik.run/datastore"

	kamajiNamespace = "kamaji-system"
	// labelKamajiName is on every pod of a control plane Kamaji runs.
	labelKamajiName = "kamaji.clastix.io/name"
	// labelKamajiDataStore is there too, with the DataStore's name.
	labelKamajiDataStore = "component.kamaji.clastix.io/datastore"

	hostedEtcdPort        = 2379
	hostedEtcdMetricsPort = 2381
	hostedCATTL           = 10 * 365 * 24 * time.Hour
	hostedCertTTL         = 365 * 24 * time.Hour
	hostedCertRenew       = 90 * 24 * time.Hour

	keyServerCert = "server.crt"
	keyServerKey  = "server.key"
	keyCACert     = "ca.crt"
	keyCAKey      = "ca.key"
)

// hostedControlPlane is what a hosted control plane, its etcd included, takes
// from the tenant's quota (decision 0037).
var hostedControlPlane = Size{VCPUs: 1, MemoryGiB: 2, DiskGiB: 10}

var (
	gvkDataStore = schema.GroupVersionKind{Group: "kamaji.clastix.io", Version: versionV1alpha1, Kind: "DataStore"}
	// What Kamaji and its provider make of a cluster's control plane.
	hostedParts = []schema.GroupVersionKind{
		{Group: "controlplane.cluster.x-k8s.io", Version: versionV1alpha2, Kind: "KamajiControlPlaneList"},
		{Group: "kamaji.clastix.io", Version: versionV1alpha1, Kind: "TenantControlPlaneList"},
	}
)

// Hosted tells whether the cluster's class runs its control plane as pods in
// the management cluster.
func Hosted(c *unstructured.Unstructured) bool {
	class, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	return strings.HasPrefix(class, hostedClassPrefix)
}

// HostedDataStore names a cluster's DataStore, which is cluster-scoped. A
// namespace has no dot, so no two clusters share a name. Kamaji puts it in a
// label, so a longer one is cut and gets a hash.
func HostedDataStore(namespace, cluster string) string {
	name := namespace + "." + cluster
	if len(name) <= validation.LabelValueMaxLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return strings.TrimRight(name[:50], ".-") + "-" + hex.EncodeToString(sum[:6])
}

// HostedReconciler gives every granted hosted Cluster an etcd of its own in
// the tenant's namespace, tells Kamaji of it with a DataStore, and closes the
// network around the control plane (proposal 0003, sections 2 and 3).
type HostedReconciler struct {
	client.Client
	// APIReader reads Kamaji's objects, without a watch: an installation
	// without hosted control planes does not have their CRDs.
	APIReader client.Reader
	now       func() time.Time // tests replace it
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=list
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kamaji.clastix.io,resources=datastores,verbs=get;create;delete
// +kubebuilder:rbac:groups=kamaji.clastix.io,resources=tenantcontrolplanes,verbs=list
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kamajicontrolplanes,verbs=list

// Reconcile keeps the datastore of one hosted Cluster in place, or removes it.
func (r *HostedReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !c.GetDeletionTimestamp().IsZero() {
		return r.release(ctx, c)
	}
	tenantName := c.GetLabels()[LabelTenant]
	if !Hosted(c) || c.GetAnnotations()[AnnotationGranted] != valueTrue || tenantName == "" ||
		req.Namespace != TenantNamespace(tenantName) {
		return ctrl.Result{}, nil
	}
	if !controllerutil.ContainsFinalizer(c, finalizerDatastore) {
		patch := client.MergeFromWithOptions(c.DeepCopy(), client.MergeFromWithOptimisticLock{})
		controllerutil.AddFinalizer(c, finalizerDatastore)
		if err := r.Patch(ctx, c, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	// The policies come first: no control plane runs a moment without them.
	if err := r.ensurePolicies(ctx, c, tenantName); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureAuthentication(ctx, c, tenantName); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureAPIServerConfig(ctx, c, tenantName); err != nil {
		return ctrl.Result{}, err
	}
	renew, err := r.ensureEtcd(ctx, c, tenantName)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureDataStore(ctx, c, tenantName); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: renew}, nil
}

// release waits until the control plane is gone, its pods included: Kamaji
// cleans up in the etcd as the last thing, and the policies hold as long as a
// tenant's API server runs. Then it deletes what the operator made, and lets
// the Cluster go once that is gone, so a new cluster of the same name never
// meets it.
func (r *HostedReconciler) release(ctx context.Context, c *unstructured.Unstructured) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(c, finalizerDatastore) {
		return ctrl.Result{}, nil
	}
	wait := ctrl.Result{RequeueAfter: 5 * time.Second}
	for _, gvk := range hostedParts {
		l := &unstructured.UnstructuredList{}
		l.SetGroupVersionKind(gvk)
		if err := r.APIReader.List(ctx, l, client.InNamespace(c.GetNamespace())); meta.IsNoMatchError(err) {
			continue // Kamaji is gone, and what it ran with it
		} else if err != nil {
			return ctrl.Result{}, fmt.Errorf("listing %s of cluster %s: %w", gvk.Kind, c.GetName(), err)
		}
		if slices.ContainsFunc(l.Items, func(o unstructured.Unstructured) bool { return partOf(&o, c) }) {
			return wait, nil
		}
	}
	var pods corev1.PodList
	if err := r.APIReader.List(ctx, &pods, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{labelKamajiDataStore: HostedDataStore(c.GetNamespace(), c.GetName())}); err != nil {
		return ctrl.Result{}, err
	}
	if len(pods.Items) > 0 {
		return wait, nil
	}
	ds := &unstructured.Unstructured{}
	ds.SetGroupVersionKind(gvkDataStore)
	ds.SetName(HostedDataStore(c.GetNamespace(), c.GetName()))
	objects := []client.Object{ds,
		&appsv1.StatefulSet{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(),
			Name: "data-" + c.GetName() + HostedEtcdSuffix + "-0"}},
		&corev1.Service{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)},
		&corev1.Secret{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)},
		&corev1.ConfigMap{ObjectMeta: hostedMeta(c, hostedAuthSuffix)},
		&corev1.ConfigMap{ObjectMeta: hostedMeta(c, hostedAPIServerSuffix)},
		&networkingv1.NetworkPolicy{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)},
		&networkingv1.NetworkPolicy{ObjectMeta: hostedMeta(c, hostedPolicySuffix)},
		&networkingv1.NetworkPolicy{ObjectMeta: hostedMeta(c, hostedDenySuffix)},
	}
	for _, o := range objects {
		// One after the other: Kamaji reads the Secret for the DataStore's
		// last reconcile, and a volume goes after the pod that has it.
		if gone, err := r.deleted(ctx, o, c); err != nil {
			return ctrl.Result{}, err
		} else if !gone {
			return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		}
	}
	patch := client.MergeFromWithOptions(c.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(c, finalizerDatastore)
	return ctrl.Result{}, client.IgnoreNotFound(r.Patch(ctx, c, patch))
}

// deleted deletes an object the operator made for the cluster, and tells
// whether it is gone. One without the cluster's label is somebody else's and
// left alone.
func (r *HostedReconciler) deleted(ctx context.Context, o client.Object, c *unstructured.Unstructured) (bool, error) {
	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(o), o)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	_, claim := o.(*corev1.PersistentVolumeClaim) // labelled by the StatefulSet's selector
	if !claim && o.GetLabels()[LabelClusterName] != c.GetName() {
		return true, nil
	}
	if !o.GetDeletionTimestamp().IsZero() {
		return false, nil
	}
	if err := r.Delete(ctx, o); client.IgnoreNotFound(err) != nil {
		return false, err
	}
	err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(o), o)
	return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
}

// partOf tells whether a control plane object is the Cluster's: by Cluster
// API's label, or by the DataStore it uses.
func partOf(o, c *unstructured.Unstructured) bool {
	ds, _, _ := unstructured.NestedString(o.Object, "spec", "dataStore")
	return o.GetLabels()[LabelClusterName] == c.GetName() || ds == HostedDataStore(c.GetNamespace(), c.GetName())
}

func hostedMeta(c *unstructured.Unstructured, suffix string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + suffix}
}

// own labels an object as the cluster's. It gets no owner reference: whoever
// deletes a Cluster chooses what the garbage collector does with its
// dependents, and could so take the policies and the etcd from under a running
// control plane (foreground) or leave them running (orphan). release deletes
// them; the Cluster's finalizer makes sure of it.
func own(o client.Object, c *unstructured.Unstructured, tenantName string) {
	o.SetLabels(map[string]string{LabelTenant: tenantName, LabelClusterName: c.GetName()})
}

func etcdSelector(c *unstructured.Unstructured) map[string]string {
	return map[string]string{labelAppName: nameEtcd, labelInstance: c.GetName()}
}

// ensurePolicies closes the network around the control plane: its API server
// takes orders from the tenant's administrators, who can make it connect
// where they like. One policy closes every control plane pod in the namespace,
// by a label Kamaji always sets; another opens what this cluster's own pods
// need, by the DataStore they use, so clusters of a tenant do not reach each
// other's etcd either. Everything in the tenant's network is reached through
// Konnectivity, whose agents connect inwards.
func (r *HostedReconciler) ensurePolicies(ctx context.Context, c *unstructured.Unstructured, tenantName string) error {
	anyControlPlane := metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		{Key: labelKamajiName, Operator: metav1.LabelSelectorOpExists}}}
	controlPlane := metav1.LabelSelector{MatchLabels: map[string]string{
		labelKamajiDataStore: HostedDataStore(c.GetNamespace(), c.GetName())}}
	inNamespace := func(name string) *metav1.LabelSelector {
		return &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: name}}
	}
	port := func(p int32, proto corev1.Protocol) networkingv1.NetworkPolicyPort {
		return networkingv1.NetworkPolicyPort{Port: new(intstr.FromInt32(p)), Protocol: &proto}
	}
	etcdPort := []networkingv1.NetworkPolicyPort{port(hostedEtcdPort, corev1.ProtocolTCP)}
	both := []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}

	ports := hostedPorts(c)
	apiPorts := make([]networkingv1.NetworkPolicyPort, 0, len(ports))
	for _, p := range ports {
		apiPorts = append(apiPorts, port(p, corev1.ProtocolTCP))
	}
	specs := map[string]networkingv1.NetworkPolicySpec{
		hostedDenySuffix: {PodSelector: anyControlPlane, PolicyTypes: both},
		hostedPolicySuffix: {
			PodSelector: controlPlane, PolicyTypes: both,
			Ingress: ingressOn(apiPorts),
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{Ports: etcdPort, To: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: etcdSelector(c)}}}},
				{Ports: []networkingv1.NetworkPolicyPort{port(53, corev1.ProtocolUDP), port(53, corev1.ProtocolTCP)},
					To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: inNamespace(metav1.NamespaceSystem),
						PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}}}}},
			},
		},
		HostedEtcdSuffix: {
			PodSelector: metav1.LabelSelector{MatchLabels: etcdSelector(c)}, PolicyTypes: both,
			Ingress: []networkingv1.NetworkPolicyIngressRule{{Ports: etcdPort, From: []networkingv1.NetworkPolicyPeer{
				{PodSelector: &controlPlane}, {NamespaceSelector: inNamespace(kamajiNamespace)}}}},
		},
	}
	for suffix, spec := range specs {
		np := &networkingv1.NetworkPolicy{ObjectMeta: hostedMeta(c, suffix)}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, np, func() error {
			own(np, c, tenantName)
			np.Spec = spec
			return nil
		}); err != nil {
			return err
		}
	}
	// Kamaji runs control planes as the namespace's default account and
	// leaves its token in the pods. Nothing of kurnik uses that account.
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "default"}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
		sa.AutomountServiceAccountToken = new(false)
		return nil
	})
	return err
}

// ingressOn allows the ports from everywhere; without ports, nothing.
func ingressOn(ports []networkingv1.NetworkPolicyPort) []networkingv1.NetworkPolicyIngressRule {
	if len(ports) == 0 {
		return nil
	}
	return []networkingv1.NetworkPolicyIngressRule{{Ports: ports}}
}

// hostedPorts are the ports the platform gave the control plane: API server
// and Konnectivity.
func hostedPorts(c *unstructured.Unstructured) []int32 {
	var kv struct {
		Hosted struct {
			APIPort          int32 `json:"apiPort"`
			KonnectivityPort int32 `json:"konnectivityPort"`
		} `json:"hosted"`
	}
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	variable(vars, variableKurnik, &kv)
	if kv.Hosted.APIPort == 0 || kv.Hosted.KonnectivityPort == 0 {
		return nil
	}
	return []int32{kv.Hosted.APIPort, kv.Hosted.KonnectivityPort}
}

// ensureAuthentication writes the variable oidc as the API server's
// authentication configuration. The flags --oidc-* would do for a control
// plane in the tenant's network; here the API server has to ask the provider
// through Konnectivity (egressSelectorType cluster), so that a tenant's issuer
// URL is reached from the tenant's network and from nowhere else.
func (r *HostedReconciler) ensureAuthentication(ctx context.Context, c *unstructured.Unstructured, tenantName string) error {
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	var o *hostedOIDC
	variable(vars, "oidc", &o)
	if o == nil {
		return nil // the class mounts nothing
	}
	// A cluster of a class without the limit has none, as before.
	if o.MaxTokenLifetimeMinutes == 0 {
		if limit, err := classTakesTokenLimit(ctx, r.Client, c); err != nil {
			return err
		} else if limit {
			o.MaxTokenLifetimeMinutes = MaxTokenLifetimeMinutes
		}
	}
	b, err := authenticationConfiguration(*o)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{ObjectMeta: hostedMeta(c, hostedAuthSuffix)}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		own(cm, c, tenantName)
		cm.Data = map[string]string{"authentication.yaml": string(b)}
		return nil
	})
	return err
}

// The same settings as in the files of class standard, which has them inline
// (TestHardeningIsTheSameInBothClasses).
var (
	//go:embed hosted_admission.yaml
	hostedAdmission string
	//go:embed hosted_audit_policy.yaml
	hostedAuditPolicy string
)

// ensureAPIServerConfig writes the API server's admission and audit settings.
// A change reaches a running API server only when its pod is made again.
func (r *HostedReconciler) ensureAPIServerConfig(ctx context.Context, c *unstructured.Unstructured, tenantName string) error {
	cm := &corev1.ConfigMap{ObjectMeta: hostedMeta(c, hostedAPIServerSuffix)}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		own(cm, c, tenantName)
		cm.Data = map[string]string{"admission.yaml": hostedAdmission, "audit-policy.yaml": hostedAuditPolicy}
		return nil
	})
	return err
}

// hostedOIDC is the class variable oidc.
type hostedOIDC struct {
	IssuerURL      string `json:"issuerURL"`
	ClientID       string `json:"clientID"`
	UsernameClaim  string `json:"usernameClaim"`
	GroupsClaim    string `json:"groupsClaim"`
	UsernamePrefix string `json:"usernamePrefix"`
	GroupsPrefix   string `json:"groupsPrefix"`
	CA             string `json:"ca"`
	// 0 is no limit.
	MaxTokenLifetimeMinutes int64 `json:"maxTokenLifetimeMinutes"`
}

func authenticationConfiguration(o hostedOIDC) ([]byte, error) {
	return yaml.Marshal(authentication(o, apiserverv1.EgressSelectorCluster,
		"the token lives longer than this cluster accepts (variable oidc, maxTokenLifetimeMinutes)"))
}

// ConsoleAuthentication is the authentication file of the management cluster's
// API server, from the data of the installation ConfigMap: it accepts what the
// identity provider issues for the web console, and nothing it issues for a
// workload cluster (decision 0048).
func ConsoleAuthentication(data map[string]string) ([]byte, error) {
	o, err := readOIDC(data)
	if err != nil {
		return nil, err
	}
	clientID := data[KeyConsoleClientID]
	if o == nil || clientID == "" {
		return nil, fmt.Errorf("ConfigMap %s/%s: the web console needs %s and %s", SystemNamespace, InstallationConfigMap,
			KeyOIDCIssuerURL, KeyConsoleClientID)
	}
	return yaml.Marshal(authentication(hostedOIDC{IssuerURL: o.IssuerURL, ClientID: clientID, UsernameClaim: o.UsernameClaim,
		GroupsClaim: o.GroupsClaim, CA: o.CA, MaxTokenLifetimeMinutes: o.MaxTokenLifetimeMinutes}, "",
		"the token lives longer than this installation accepts (--oidc-max-token-lifetime)"))
}

func authentication(o hostedOIDC, egress apiserverv1.EgressSelectorType, tooLong string) apiserverv1.AuthenticationConfiguration {
	// The defaults of the class's schema. A prefix is never left empty: no
	// token may name a built-in group (decision 0025).
	claim := func(name, prefix, otherwise string) apiserverv1.PrefixedClaimOrExpression {
		return apiserverv1.PrefixedClaimOrExpression{Claim: cmp.Or(name, otherwise), Prefix: new(cmp.Or(prefix, OIDCPrefix))}
	}
	var rules []apiserverv1.ClaimValidationRule
	if o.MaxTokenLifetimeMinutes > 0 {
		// The same as in class standard.
		rules = []apiserverv1.ClaimValidationRule{{
			Expression: fmt.Sprintf("claims.exp - claims.iat <= %d * 60", o.MaxTokenLifetimeMinutes),
			Message:    tooLong}}
	}
	return apiserverv1.AuthenticationConfiguration{
		TypeMeta: metav1.TypeMeta{APIVersion: apiserverv1.SchemeGroupVersion.String(), Kind: "AuthenticationConfiguration"},
		JWT: []apiserverv1.JWTAuthenticator{{
			Issuer: apiserverv1.Issuer{URL: o.IssuerURL, Audiences: []string{o.ClientID}, CertificateAuthority: o.CA,
				EgressSelectorType: egress},
			ClaimValidationRules: rules,
			ClaimMappings: apiserverv1.ClaimMappings{
				Username: claim(o.UsernameClaim, o.UsernamePrefix, "email"),
				Groups:   claim(o.GroupsClaim, o.GroupsPrefix, "groups")},
		}},
	}
}

// giveHostedPorts adds the ports of a hosted cluster to the platform's
// variable. It returns false when none is free, and does nothing for other
// clusters.
func (r *ClusterReconciler) giveHostedPorts(ctx context.Context, c *unstructured.Unstructured, value map[string]any) (bool, error) {
	if !Hosted(c) {
		return true, nil
	}
	p, err := r.freeHostedPort(ctx, c)
	if err != nil || p == 0 {
		return false, err
	}
	value["hosted"] = map[string]any{"apiPort": int64(p), "konnectivityPort": int64(p + 1),
		"dataStore": HostedDataStore(c.GetNamespace(), c.GetName())}
	return true, nil
}

// writePlatformValue writes the platform's variable into the Cluster, and a
// hosted cluster's API port where Kamaji's provider reads it.
func writePlatformValue(c *unstructured.Unstructured, value map[string]any) error {
	if err := setVariable(c, variableKurnik, value); err != nil {
		return err
	}
	if ports := hostedPorts(c); len(ports) > 0 {
		return unstructured.SetNestedField(c.Object, int64(ports[0]), "spec", "clusterNetwork", "apiServerPort")
	}
	return nil
}

// freeHostedPort returns the first port of a pair no other cluster of the
// installation has, or 0 when all are taken. Like the controller VMIDs this
// relies on one reconcile at a time.
func (r *ClusterReconciler) freeHostedPort(ctx context.Context, c *unstructured.Unstructured) (int32, error) {
	all := &unstructured.UnstructuredList{}
	all.SetGroupVersionKind(gvkCluster)
	if err := uncached(r.APIReader, r.Client).List(ctx, all); err != nil {
		return 0, fmt.Errorf("listing clusters for a free port: %w", err)
	}
	used := map[int32]bool{}
	for i := range all.Items {
		o := &all.Items[i]
		if ports := hostedPorts(o); len(ports) > 0 && o.GetUID() != c.GetUID() {
			used[ports[0]] = true
		}
	}
	for i := range int32(HostedClusters) {
		if p := HostedFirstPort + 2*i; !used[p] {
			return p, nil
		}
	}
	return 0, nil
}

// ensureEtcd runs the cluster's etcd: one member, as the management cluster
// has one node. It returns when its certificate is to be renewed.
func (r *HostedReconciler) ensureEtcd(ctx context.Context, c *unstructured.Unstructured, tenantName string) (time.Duration, error) {
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	host := c.GetName() + HostedEtcdSuffix + "." + c.GetNamespace() + ".svc"
	sec := &corev1.Secret{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)}
	var renew time.Duration
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sec, func() error {
		own(sec, c, tenantName)
		var err error
		sec.Data, renew, err = etcdCertificates(sec.Data, host, now())
		return err
	}); err != nil {
		return 0, fmt.Errorf("the etcd certificates of cluster %s: %w", c.GetName(), err)
	}
	svc := &corev1.Service{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		own(svc, c, tenantName)
		svc.Spec.Selector = etcdSelector(c)
		svc.Spec.Ports = []corev1.ServicePort{{Name: "client", Port: hostedEtcdPort, Protocol: corev1.ProtocolTCP,
			TargetPort: intstr.FromInt32(hostedEtcdPort)}}
		return nil
	}); err != nil {
		return 0, err
	}
	sts := &appsv1.StatefulSet{ObjectMeta: hostedMeta(c, HostedEtcdSuffix)}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, sts, func() error {
		own(sts, c, tenantName)
		if sts.CreationTimestamp.IsZero() { // immutable
			sts.Spec.ServiceName = svc.Name
			sts.Spec.Selector = &metav1.LabelSelector{MatchLabels: etcdSelector(c)}
			sts.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{
				ObjectMeta: metav1.ObjectMeta{Name: "data"},
				Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse(fmt.Sprintf("%dGi", hostedControlPlane.DiskGiB))}}}}}
		}
		sts.Spec.Replicas = ptr.To[int32](1)
		sts.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
			WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType}
		sts.Spec.Template.Labels = etcdSelector(c)
		sts.Spec.Template.Spec = etcdPodSpec(sec.Name, host)
		return nil
	})
	return renew, err
}

func etcdPodSpec(secret, host string) corev1.PodSpec {
	const certs = "/etc/etcd/pki/"
	probe := func(path string, failures int32) *corev1.Probe {
		return &corev1.Probe{FailureThreshold: failures, PeriodSeconds: 10, TimeoutSeconds: 10,
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path,
				Port: intstr.FromInt32(hostedEtcdMetricsPort)}}}
	}
	return corev1.PodSpec{
		AutomountServiceAccountToken: new(false),
		EnableServiceLinks:           new(false),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: new(true), RunAsUser: ptr.To[int64](65532), RunAsGroup: ptr.To[int64](65532),
			FSGroup:        ptr.To[int64](65532),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
		Volumes: []corev1.Volume{{Name: "pki", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: secret,
			// Not the CA's key.
			Items: []corev1.KeyToPath{{Key: keyCACert, Path: keyCACert}, {Key: keyServerCert, Path: keyServerCert},
				{Key: keyServerKey, Path: keyServerKey}}}}}},
		Containers: []corev1.Container{{
			Name: nameEtcd, Image: ImageHostedEtcd, Command: []string{nameEtcd},
			// No peers, so no peer port: it listens on localhost only.
			// Compaction is the API server's (the DataStore is exclusive).
			Args: []string{
				"--name=etcd-0",
				"--data-dir=" + HostedEtcdDir,
				fmt.Sprintf("--listen-client-urls=https://0.0.0.0:%d", hostedEtcdPort),
				fmt.Sprintf("--advertise-client-urls=https://%s:%d", host, hostedEtcdPort),
				fmt.Sprintf("--listen-metrics-urls=http://0.0.0.0:%d", hostedEtcdMetricsPort),
				"--listen-peer-urls=http://127.0.0.1:2380",
				"--initial-advertise-peer-urls=http://127.0.0.1:2380",
				"--initial-cluster=etcd-0=http://127.0.0.1:2380",
				"--client-cert-auth=true",
				"--trusted-ca-file=" + certs + keyCACert,
				"--cert-file=" + certs + keyServerCert,
				"--key-file=" + certs + keyServerKey,
				fmt.Sprintf("--quota-backend-bytes=%d", 2<<30),
			},
			Ports: []corev1.ContainerPort{{Name: "client", ContainerPort: hostedEtcdPort},
				{Name: "metrics", ContainerPort: hostedEtcdMetricsPort}},
			StartupProbe:   probe("/readyz", 30),
			ReadinessProbe: probe("/readyz", 3),
			LivenessProbe:  probe("/livez", 8),
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"),
					corev1.ResourceMemory: resource.MustParse("100Mi")},
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"),
					corev1.ResourceMemory: resource.MustParse("512Mi")}},
			SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: new(false),
				ReadOnlyRootFilesystem: new(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}}},
			VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: HostedEtcdData},
				{Name: "pki", MountPath: strings.TrimSuffix(certs, "/"), ReadOnly: true}},
		}},
	}
}

// ensureDataStore tells Kamaji of the etcd. Kamaji signs its own client
// certificates, hence the CA's key.
func (r *HostedReconciler) ensureDataStore(ctx context.Context, c *unstructured.Unstructured, tenantName string) error {
	ds := &unstructured.Unstructured{}
	ds.SetGroupVersionKind(gvkDataStore)
	name := HostedDataStore(c.GetNamespace(), c.GetName())
	secret := c.GetName() + HostedEtcdSuffix
	ref := func(key string) map[string]any {
		return map[string]any{"secretReference": map[string]any{"namespace": c.GetNamespace(), fieldName: secret, "keyPath": key}}
	}
	spec := map[string]any{
		"driver":    nameEtcd,
		"exclusive": true,
		"endpoints": []any{fmt.Sprintf("%s.%s.svc:%d", secret, c.GetNamespace(), hostedEtcdPort)},
		"tlsConfig": map[string]any{
			"certificateAuthority": map[string]any{"certificate": ref(keyCACert), "privateKey": ref(keyCAKey)},
			"clientCertificate":    map[string]any{"certificate": ref(keyServerCert), "privateKey": ref(keyServerKey)},
		},
	}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, ds)
	if err == nil {
		return nil // nothing in it changes; the certificates are read from the Secret
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("reading Kamaji's DataStore %s (kurnik init --hosted installs Kamaji): %w", name, err)
	}
	ds.SetName(name)
	ds.SetLabels(map[string]string{LabelTenant: tenantName, LabelClusterName: c.GetName()})
	ds.Object["spec"] = spec
	return client.IgnoreAlreadyExists(r.Create(ctx, ds))
}

// etcdCertificates makes the etcd's CA once, and its certificate again when
// it nears its end. The certificate also serves as the client certificate of
// Kamaji and kurnik backup. It returns the time to the next renewal.
func etcdCertificates(have map[string][]byte, host string, now time.Time) (map[string][]byte, time.Duration, error) {
	data := map[string][]byte{}
	maps.Copy(data, have)
	if len(data[keyCACert]) == 0 || len(data[keyCAKey]) == 0 {
		cert, key, err := newCertificate(&x509.Certificate{
			Subject: pkix.Name{CommonName: host}, NotAfter: now.Add(hostedCATTL), IsCA: true, BasicConstraintsValid: true,
			KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}, nil, nil, now)
		if err != nil {
			return nil, 0, err
		}
		data[keyCACert], data[keyCAKey] = cert, key
		delete(data, keyServerCert)
	}
	if block, _ := pem.Decode(data[keyServerCert]); block != nil {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err == nil && cert.NotAfter.Sub(now) > hostedCertRenew && len(data[keyServerKey]) > 0 {
			return data, cert.NotAfter.Add(-hostedCertRenew).Sub(now), nil
		}
	}
	cert, key, err := newCertificate(&x509.Certificate{
		Subject: pkix.Name{CommonName: "root"}, NotAfter: now.Add(hostedCertTTL), DNSNames: []string{host, "localhost"},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}, data[keyCACert], data[keyCAKey], now)
	if err != nil {
		return nil, 0, err
	}
	data[keyServerCert], data[keyServerKey] = cert, key
	return data, hostedCertTTL - hostedCertRenew, nil
}

// newCertificate signs template with the CA, or with its own key without one,
// and returns certificate and key as PEM.
func newCertificate(template *x509.Certificate, caCert, caKey []byte, now time.Time) ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if template.SerialNumber, err = rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120)); err != nil {
		return nil, nil, err
	}
	template.NotBefore = now.Add(-5 * time.Minute)
	parent, signer := template, any(key)
	if caCert != nil {
		block, _ := pem.Decode(caCert)
		if block == nil {
			return nil, nil, fmt.Errorf("the CA certificate is not PEM")
		}
		if parent, err = x509.ParseCertificate(block.Bytes); err != nil {
			return nil, nil, err
		}
		if signer, err = keyutil.ParsePrivateKeyPEM(caKey); err != nil {
			return nil, nil, fmt.Errorf("the CA key: %w", err)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, key.Public(), signer)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := keyutil.MarshalPrivateKeyToPEM(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), keyPEM, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *HostedReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	toCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		name := o.GetLabels()[LabelClusterName]
		if name == "" || (o.GetName() != name+HostedEtcdSuffix && o.GetName() != name+hostedPolicySuffix &&
			o.GetName() != name+hostedDenySuffix) {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Watches(&appsv1.StatefulSet{}, toCluster).
		Watches(&networkingv1.NetworkPolicy{}, toCluster).
		Watches(&corev1.Secret{}, toCluster).
		Named("hosted-control-plane").
		Complete(r)
}
