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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/keyutil"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// ImageAutoscaler is the cluster autoscaler. Its minor version is that of the
// newest Kubernetes version the classes offer.
var ImageAutoscaler = "registry.k8s.io/autoscaling/cluster-autoscaler:v1.37.0" +
	"@sha256:bad6629616b9544dc5e358ee030f6d1d4047192e484d2e15bffb0c9fcd90b949"

const (
	// AutoscalerSuffix names a cluster's autoscaler and the Secret with its
	// kubeconfig for the workload cluster: <cluster>-autoscaler.
	AutoscalerSuffix = "-autoscaler"
	// AutoscalerServiceAccount is the autoscalers' identity in a tenant
	// namespace. It is not exempt from the webhook that keeps a pool within
	// what its Cluster reserves.
	AutoscalerServiceAccount = "kurnik-autoscaler"
	// autoscalerUser is the autoscaler's user in the workload clusters.
	autoscalerUser = "kurnik:cluster-autoscaler"

	annotationPoolMin  = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size"
	annotationCapacity = "capacity.cluster-autoscaler.kubernetes.io/"

	autoscalerCertTTL   = 90 * 24 * time.Hour
	autoscalerCertRenew = 30 * 24 * time.Hour
)

// capacityKeys are the annotations kurnik writes on an autoscaled pool, so
// that the autoscaler knows a node of it while it has none (spike S4: CAPMOX
// reports no capacity, and a class cannot compute an annotation).
var capacityKeys = []string{annotationCapacity + "cpu", annotationCapacity + "memory",
	annotationCapacity + "ephemeral-disk", annotationCapacity + "labels"}

// AutoscalerReconciler runs the cluster autoscaler of every granted Cluster
// with a node pool that has a minimum and a maximum, next to it in the tenant
// namespace, so a workload cluster never holds credentials for the management
// cluster (spec section 5). It also writes the pools' capacity annotations.
type AutoscalerReconciler struct {
	client.Client
	Recorder record.EventRecorder
	now      func() time.Time // tests replace it
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machinedeployments,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile keeps the autoscaler of one Cluster in place, or removes it.
func (r *AutoscalerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	tenantName := c.GetLabels()[LabelTenant]
	if !c.GetDeletionTimestamp().IsZero() {
		// A pool must not grow while its cluster goes; owner references
		// would remove the autoscaler only after the Cluster is gone.
		return ctrl.Result{}, r.remove(ctx, c)
	}
	if c.GetAnnotations()[AnnotationGranted] != valueTrue || tenantName == "" || req.Namespace != TenantNamespace(tenantName) {
		return ctrl.Result{}, nil
	}
	pools := autoscaledPools(c)
	if err := r.writeCapacity(ctx, c, pools); err != nil {
		return ctrl.Result{}, err
	}
	if len(pools) == 0 {
		return ctrl.Result{}, r.remove(ctx, c)
	}
	return r.deploy(ctx, c, tenantName)
}

// autoscaledPools maps the pools the autoscaler scales, those with both
// bounds, to their machine size. The webhook refuses bounds that do not work,
// and bounds beside replicas, with which Cluster API would set the size back
// each time; a pool from before it did is left out here.
func autoscaledPools(c *unstructured.Unstructured) map[string]Size {
	parts, err := clusterParts(c, nil)
	if err != nil {
		return nil // refused at admission
	}
	sizes := make(map[string]Size, len(parts))
	for _, p := range parts {
		sizes[p.pool] = p.size
	}
	fixed := map[string]bool{}
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	for _, m := range mds {
		if md, ok := m.(map[string]any); ok && md["replicas"] != nil {
			name, _ := md["name"].(string)
			fixed[name] = true
		}
	}
	pools := map[string]Size{}
	for name, ann := range poolAnnotations(c) {
		lo, errLo := strconv.Atoi(ann[annotationPoolMin])
		hi, errHi := strconv.Atoi(ann[annotationMaxSize])
		if errLo == nil && errHi == nil && hi >= lo && hi > 0 && !fixed[name] {
			pools[name] = sizes[name]
		}
	}
	return pools
}

// poolAnnotations are the annotations the topology sets on each worker pool.
func poolAnnotations(c *unstructured.Unstructured) map[string]map[string]string {
	out := map[string]map[string]string{}
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	for _, m := range mds {
		md, _ := m.(map[string]any)
		name, _ := md["name"].(string)
		ann, _, _ := unstructured.NestedStringMap(md, "metadata", "annotations")
		out[name] = ann
	}
	return out
}

// nodeCapacity is what a node of the given size offers to pods, estimated a
// little low: a pod the autoscaler thinks fits, and that does not, would make
// it add nodes for nothing. The guest's kernel and the kubelet's eviction
// threshold take the difference. Once a pool has a node, the autoscaler goes
// by that node instead.
func nodeCapacity(s Size, labels string) map[string]string {
	const gb = 1000 * 1000 * 1000
	return map[string]string{
		annotationCapacity + "cpu":            strconv.Itoa(s.VCPUs),
		annotationCapacity + "memory":         strconv.Itoa(s.MemoryGiB*gb - 128<<20),
		annotationCapacity + "ephemeral-disk": strconv.Itoa(s.DiskGiB * gb / 10 * 8),
		annotationCapacity + "labels":         labels,
	}
}

// nodeLabels are the labels a node of the pool will have, as far as they are
// known before it exists: the region and, with one Proxmox node, the zone the
// Proxmox cloud controller sets, which volumes are bound to, and the pool's own
// labels that Cluster API copies to nodes. (The autoscaler looks for the
// latter itself, but not where a MachineDeployment has them.)
func nodeLabels(c, md *unstructured.Unstructured) string {
	var kv struct {
		EnvironmentName string   `json:"environmentName"`
		AllowedNodes    []string `json:"allowedNodes"`
	}
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	variable(vars, variableKurnik, &kv)
	var out []string
	if kv.EnvironmentName != "" {
		out = append(out, corev1.LabelTopologyRegion+"="+kv.EnvironmentName)
	}
	if len(kv.AllowedNodes) == 1 {
		out = append(out, corev1.LabelTopologyZone+"="+kv.AllowedNodes[0])
	}
	labels, _, _ := unstructured.NestedStringMap(md.Object, "spec", "template", "metadata", "labels")
	for k, v := range labels {
		domain, _, _ := strings.Cut(k, "/")
		if domain == "node-role.kubernetes.io" || slices.ContainsFunc([]string{"node-restriction.kubernetes.io", "node.cluster.x-k8s.io"},
			func(d string) bool { return domain == d || strings.HasSuffix(domain, "."+d) }) {
			out = append(out, k+"="+v)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

// writeCapacity writes the capacity annotations of the autoscaled pools on
// their MachineDeployments and removes them from other pools. The Cluster
// stays as its owner wrote it: Cluster API's topology controller leaves
// annotations alone that the topology does not set. One the topology does set
// is the owner's and wins.
func (r *AutoscalerReconciler) writeCapacity(ctx context.Context, c *unstructured.Unstructured, pools map[string]Size) error {
	mds := &unstructured.UnstructuredList{}
	mds.SetGroupVersionKind(gvkMachineDeploymentList)
	if err := r.List(ctx, mds, client.InNamespace(c.GetNamespace()),
		client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return fmt.Errorf("listing the MachineDeployments of cluster %s: %w", c.GetName(), err)
	}
	owners := poolAnnotations(c)
	for i := range mds.Items {
		md := &mds.Items[i]
		pool := md.GetLabels()[labelDeploymentName]
		if pool == "" || !md.GetDeletionTimestamp().IsZero() {
			continue
		}
		var want map[string]string
		if size, ok := pools[pool]; ok {
			want = nodeCapacity(size, nodeLabels(c, md))
		}
		patch := client.MergeFrom(md.DeepCopy())
		ann := md.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		changed := false
		for _, k := range capacityKeys {
			if _, own := owners[pool][k]; own {
				continue
			}
			have, found := ann[k]
			switch v, wanted := want[k]; {
			case wanted && have != v:
				ann[k], changed = v, true
			case !wanted && found:
				delete(ann, k)
				changed = true
			}
		}
		if !changed {
			continue
		}
		md.SetAnnotations(ann)
		if err := r.Patch(ctx, md, patch); err != nil {
			return fmt.Errorf("writing the capacity of pool %s of cluster %s: %w", pool, c.GetName(), err)
		}
	}
	return nil
}

// deploy runs the cluster's autoscaler.
func (r *AutoscalerReconciler) deploy(ctx context.Context, c *unstructured.Unstructured, tenantName string) (ctrl.Result, error) {
	var ca corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-ca"}, &ca); err != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, client.IgnoreNotFound(err)
	}
	host, _, _ := unstructured.NestedString(c.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(c.Object, "spec", "controlPlaneEndpoint", "port")
	// Cluster API's own kubeconfig appears once the control plane is up.
	var admin corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-kubeconfig"}, &admin); err != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, client.IgnoreNotFound(err)
	}
	if host == "" || port == 0 {
		return ctrl.Result{}, nil // the Cluster is watched
	}
	server := "https://" + host + ":" + strconv.FormatInt(port, 10)
	now := time.Now
	if r.now != nil {
		now = r.now
	}

	owner := metav1.OwnerReference{APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster,
		Name: c.GetName(), UID: c.GetUID(), Controller: new(true)}
	labels := map[string]string{LabelTenant: tenantName, LabelClusterName: c.GetName()}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + AutoscalerSuffix}}
	var renew time.Time
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sec, func() error {
		sec.Labels = labels
		sec.OwnerReferences = []metav1.OwnerReference{owner}
		expires, ok := kubeconfigValid(sec.Data[kubeconfigVolume], server, ca.Data[corev1.TLSCertKey], now())
		if !ok {
			kc, err := clientKubeconfig(ca.Data[corev1.TLSCertKey], ca.Data[corev1.TLSPrivateKeyKey], server, autoscalerUser, now())
			if err != nil {
				return fmt.Errorf("making the autoscaler's kubeconfig for cluster %s: %w", c.GetName(), err)
			}
			sec.Data = map[string][]byte{kubeconfigVolume: kc}
			expires = now().Add(autoscalerCertTTL)
		}
		renew = expires.Add(-autoscalerCertRenew)
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + AutoscalerSuffix}}
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
		dep.Labels = labels
		dep.OwnerReferences = []metav1.OwnerReference{owner}
		sel := map[string]string{labelAppName: "cluster-autoscaler", labelInstance: c.GetName()}
		dep.Spec.Replicas = ptr.To[int32](1)
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: sel}
		// Never two at once: they run without a leader election.
		dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		dep.Spec.Template.Labels = sel
		dep.Spec.Template.Annotations = map[string]string{"kurnik.run/config-hash": hash(sec.Data[kubeconfigVolume])}
		dep.Spec.Template.Spec = autoscalerPod(c.GetNamespace(), c.GetName())
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if op == controllerutil.OperationResultCreated && r.Recorder != nil {
		r.Recorder.Event(c, corev1.EventTypeNormal, "AutoscalerStarted",
			"kurnik runs a cluster autoscaler for the node pools of this cluster that have a minimum and a maximum")
	}
	return ctrl.Result{RequeueAfter: max(renew.Sub(now()), time.Minute)}, nil
}

// remove deletes the cluster's autoscaler and its kubeconfig.
func (r *AutoscalerReconciler) remove(ctx context.Context, c *unstructured.Unstructured) error {
	key := client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + AutoscalerSuffix}
	for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.Secret{}} {
		if err := r.Get(ctx, key, o); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		// Only what kurnik made for this very cluster.
		if !slices.ContainsFunc(o.GetOwnerReferences(), func(ref metav1.OwnerReference) bool { return ref.UID == c.GetUID() }) {
			continue
		}
		if err := r.Delete(ctx, o); client.IgnoreNotFound(err) != nil {
			return err
		}
		logf.FromContext(ctx).Info("removed the cluster autoscaler", "cluster", key.Namespace+"/"+c.GetName(), "object", fmt.Sprintf("%T", o))
	}
	return nil
}

func autoscalerPod(namespace, cluster string) corev1.PodSpec {
	const port = 8085
	return corev1.PodSpec{
		ServiceAccountName: AutoscalerServiceAccount,
		// The account's token is for the management cluster, the mounted
		// kubeconfig for the workload cluster.
		AutomountServiceAccountToken: new(true),
		EnableServiceLinks:           new(false),
		Volumes: []corev1.Volume{{Name: kubeconfigVolume, VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: cluster + AutoscalerSuffix}}}},
		Containers: []corev1.Container{{
			Name: "cluster-autoscaler", Image: ImageAutoscaler, Command: []string{"/cluster-autoscaler"},
			Args: []string{
				"--v=2",
				"--cloud-provider=clusterapi",
				"--kubeconfig=/etc/kubernetes/" + kubeconfigVolume,
				// The account in this cluster, not the kubeconfig, for
				// Cluster API's objects.
				"--clusterapi-cloud-config-authoritative",
				"--node-group-auto-discovery=clusterapi:namespace=" + namespace + ",clusterName=" + cluster,
				// A raised minimum takes effect without a pending pod.
				"--enforce-node-group-min-size=true",
				"--leader-elect=false",
				// A node has it until Cilium runs there. It says nothing about
				// the nodes to come, so do not add more for it.
				"--startup-taint=node.cilium.io/agent-not-ready",
			},
			Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
			LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path: "/health-check", Port: intstr.FromInt32(port)}}, InitialDelaySeconds: 60, PeriodSeconds: 60},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"),
					corev1.ResourceMemory: resource.MustParse("64Mi")},
				// It works through whatever pods the workload cluster has.
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"),
					corev1.ResourceMemory: resource.MustParse("600Mi")},
			},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				ReadOnlyRootFilesystem:   new(true),
				RunAsNonRoot:             new(true),
				RunAsUser:                ptr.To[int64](65532),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}},
				SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			VolumeMounts: []corev1.VolumeMount{{Name: kubeconfigVolume, MountPath: "/etc/kubernetes", ReadOnly: true}},
		}},
	}
}

// clientKubeconfig is a kubeconfig whose client certificate, signed by the
// cluster's CA, names user and no group: it may do what a binding in the
// cluster gives that user, unlike Cluster API's administrator kubeconfig.
func clientKubeconfig(caCert, caKey []byte, server, user string, now time.Time) ([]byte, error) {
	block, _ := pem.Decode(caCert)
	if block == nil {
		return nil, errors.New("the cluster's CA certificate is not PEM")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	parsed, err := keyutil.ParsePrivateKeyPEM(caKey)
	if err != nil {
		return nil, fmt.Errorf("the cluster's CA key: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: user},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(autoscalerCertTTL),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca, key.Public(), parsed)
	if err != nil {
		return nil, err
	}
	keyPEM, err := keyutil.MarshalPrivateKeyToPEM(key)
	if err != nil {
		return nil, err
	}
	const name = "workload"
	return clientcmd.Write(clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{name: {Server: server, CertificateAuthorityData: caCert}},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{name: {ClientKeyData: keyPEM,
			ClientCertificateData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}},
		Contexts:       map[string]*clientcmdapi.Context{name: {Cluster: name, AuthInfo: name}},
		CurrentContext: name,
	})
}

// kubeconfigValid tells whether a kubeconfig clientKubeconfig made is still
// good for this server and CA for a while, and until when.
func kubeconfigValid(b []byte, server string, caCert []byte, now time.Time) (time.Time, bool) {
	cfg, err := clientcmd.Load(b)
	if err != nil || len(b) == 0 {
		return time.Time{}, false
	}
	cl, user := cfg.Clusters["workload"], cfg.AuthInfos["workload"]
	if cl == nil || user == nil || cl.Server != server || !bytes.Equal(cl.CertificateAuthorityData, caCert) {
		return time.Time{}, false
	}
	block, _ := pem.Decode(user.ClientCertificateData)
	if block == nil {
		return time.Time{}, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.Subject.CommonName != autoscalerUser || cert.NotAfter.Sub(now) <= autoscalerCertRenew {
		return time.Time{}, false
	}
	return cert.NotAfter, true
}

// ensureAutoscalerRBAC gives the tenant's autoscalers their account in the
// tenant namespace and, through a ClusterResourceSet, their rights in the
// workload clusters.
func ensureAutoscalerRBAC(ctx context.Context, c client.Client, t *kurnikv1.Tenant, ns string) error {
	meta := metav1.ObjectMeta{Namespace: ns, Name: AutoscalerServiceAccount}
	sa := &corev1.ServiceAccount{ObjectMeta: meta}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, sa, func() error {
		sa.Labels = tenantLabels(t)
		sa.AutomountServiceAccountToken = new(false)
		return nil
	}); err != nil {
		return err
	}
	role := &rbacv1.Role{ObjectMeta: meta}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, role, func() error {
		role.Labels = tenantLabels(t)
		role.Rules = []rbacv1.PolicyRule{
			{APIGroups: []string{groupCAPI}, Resources: []string{"machinedeployments", "machinesets", "machinepools", resourceMachines}, Verbs: readVerbs()},
			// It scales a pool through its MachineDeployment only.
			{APIGroups: []string{groupCAPI}, Resources: []string{"machinedeployments/scale"}, Verbs: []string{verbGet, verbUpdate, "patch"}},
			// It marks the machine that is to go when a pool shrinks.
			{APIGroups: []string{groupCAPI}, Resources: []string{resourceMachines}, Verbs: []string{verbUpdate}},
			{APIGroups: []string{"infrastructure.cluster.x-k8s.io"}, Resources: []string{"proxmoxmachinetemplates"}, Verbs: readVerbs()},
		}
		return nil
	}); err != nil {
		return err
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: meta}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, rb, func() error {
		rb.Labels = tenantLabels(t)
		rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kindRole, Name: role.Name}
		rb.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: ns, Name: sa.Name}}
		return nil
	}); err != nil {
		return err
	}
	cm := &corev1.ConfigMap{ObjectMeta: meta}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, cm, func() error {
		cm.Labels = tenantLabels(t)
		cm.Data = map[string]string{"autoscaler.yaml": autoscalerWorkloadRBAC}
		return nil
	}); err != nil {
		return err
	}
	crs := &unstructured.Unstructured{}
	crs.SetGroupVersionKind(gvkClusterResourceSet)
	crs.SetNamespace(ns)
	crs.SetName(AutoscalerServiceAccount)
	_, err := controllerutil.CreateOrUpdate(ctx, c, crs, func() error {
		crs.SetLabels(tenantLabels(t))
		crs.Object["spec"] = resourceSetSpec(LabelTenant, t.Name, kindConfigMap, cm.Name)
		return nil
	})
	return err
}

// autoscalerWorkloadRBAC is what the autoscaler may do in a workload cluster:
// upstream's rules for its Cluster API provider (examples/deployment.yaml of
// v1.37.0), but of ConfigMaps only its own status, and no leases.
const autoscalerWorkloadRBAC = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: "` + autoscalerUser + `"}
rules:
- apiGroups: [""]
  resources: [namespaces, persistentvolumeclaims, persistentvolumes, pods, replicationcontrollers, services]
  verbs: [get, list, watch]
- {apiGroups: [""], resources: [nodes], verbs: [get, list, watch, update, patch]}
- {apiGroups: [""], resources: [pods/eviction], verbs: [create]}
- {apiGroups: [""], resources: [events], verbs: [create, patch]}
- {apiGroups: [policy], resources: [poddisruptionbudgets], verbs: [get, list, watch]}
- apiGroups: [storage.k8s.io]
  resources: [csinodes, storageclasses, csidrivers, csistoragecapacities, volumeattachments]
  verbs: [get, list, watch]
- {apiGroups: [batch], resources: [jobs], verbs: [get, list, watch]}
- {apiGroups: [apps], resources: [daemonsets, replicasets, statefulsets], verbs: [get, list, watch]}
- {apiGroups: [resource.k8s.io], resources: [resourceslices, deviceclasses, resourceclaims], verbs: [get, list, watch]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: "` + autoscalerUser + `"}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: "` + autoscalerUser + `"}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: "` + autoscalerUser + `"}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: "` + autoscalerUser + `", namespace: kube-system}
rules:
# A create cannot be limited by name.
- {apiGroups: [""], resources: [configmaps], verbs: [create]}
- {apiGroups: [""], resources: [configmaps], resourceNames: [cluster-autoscaler-status], verbs: [get, update, delete]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: "` + autoscalerUser + `", namespace: kube-system}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: "` + autoscalerUser + `"}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: "` + autoscalerUser + `"}]
`

// SetupWithManager sets up the controller with the Manager.
func (r *AutoscalerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	md := &unstructured.Unstructured{}
	md.SetGroupVersionKind(gvkMachineDeploymentList.GroupVersion().WithKind("MachineDeployment"))
	toCluster := func(name string, o client.Object) []ctrl.Request {
		if name == "" {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(u).
		Owns(&appsv1.Deployment{}).
		// A new pool gets its capacity at once.
		Watches(md, handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
			return toCluster(o.GetLabels()[LabelClusterName], o)
		})).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
			name := o.GetLabels()[LabelClusterName]
			switch o.GetName() {
			case name + "-ca", name + "-kubeconfig", name + AutoscalerSuffix:
				return toCluster(name, o)
			}
			return nil
		})).
		Named("cluster-autoscaler").
		Complete(r)
}
