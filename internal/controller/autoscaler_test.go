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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"maps"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/keyutil"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func testCA(t *testing.T) (cert, key []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"}, IsCA: true,
		NotBefore: time.Unix(0, 0), NotAfter: time.Now().AddDate(10, 0, 0), KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	if key, err = keyutil.MarshalPrivateKeyToPEM(k); err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), key
}

func autoscaledCluster(burst map[string]any) *unstructured.Unstructured {
	c := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"controlPlaneEndpoint": map[string]any{"host": "198.51.100.20", "port": int64(6443)},
		"topology": map[string]any{
			"variables": []any{
				map[string]any{"name": "workerSize", "value": map[string]any{"vcpus": int64(4), "memoryGiB": int64(8), "diskGiB": int64(60)}},
				map[string]any{"name": "kurnik", "value": map[string]any{"environmentName": "main", "allowedNodes": []any{"pve1"}}},
			},
			"workers": map[string]any{"machineDeployments": []any{
				map[string]any{"name": "base", "replicas": int64(1)},
				map[string]any{"name": "burst", "metadata": map[string]any{"annotations": burst},
					"variables": map[string]any{"overrides": []any{map[string]any{"name": "workerSize",
						"value": map[string]any{"vcpus": int64(2), "memoryGiB": int64(2), "diskGiB": int64(20)}}}}},
			}},
		},
	}}}
	c.SetGroupVersionKind(gvkCluster)
	c.SetNamespace(TenantNamespace("team-a"))
	c.SetName("web")
	c.SetUID("web-uid")
	c.SetLabels(map[string]string{LabelTenant: "team-a"})
	c.SetAnnotations(map[string]string{AnnotationGranted: valueTrue})
	return c
}

func poolMD(pool string, ann map[string]string) *unstructured.Unstructured {
	md := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"node.cluster.x-k8s.io/pool": pool, "app": "not-on-the-node"}}}}}}
	md.SetGroupVersionKind(gvkMachineDeploymentList.GroupVersion().WithKind("MachineDeployment"))
	md.SetNamespace(TenantNamespace("team-a"))
	md.SetName("web-" + pool)
	md.SetLabels(map[string]string{LabelClusterName: "web", labelDeploymentName: pool})
	md.SetAnnotations(ann)
	return md
}

func bounds(lo, hi string) map[string]any {
	return map[string]any{annotationPoolMin: lo, annotationMaxSize: hi}
}

func TestAutoscaledPools(t *testing.T) {
	for _, tc := range []struct {
		name string
		ann  map[string]any
		want bool
	}{
		{"both bounds", bounds("0", "2"), true},
		{"a fixed size", bounds("2", "2"), true},
		{"never a node", bounds("0", "0"), false},
		{"minimum above maximum", bounds("3", "1"), false},
		{"up to five", bounds("1", "5"), true},
		{"no minimum", map[string]any{annotationMaxSize: "2"}, false},
		{"no maximum", map[string]any{annotationPoolMin: "0"}, false},
		{"none", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := autoscaledPools(autoscaledCluster(tc.ann))
			size, ok := got["burst"]
			if ok != tc.want || len(got) > 1 || (ok && size != Size{VCPUs: 2, MemoryGiB: 2, DiskGiB: 20}) {
				t.Errorf("autoscaledPools = %v", got)
			}
		})
	}
}

// Cluster API holds a pool with replicas at that size, so nothing scales it.
func TestPoolWithReplicasIsNotAutoscaled(t *testing.T) {
	c := autoscaledCluster(bounds("0", "2"))
	mds, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "workers", "machineDeployments")
	mds[1].(map[string]any)["replicas"] = int64(1)
	if err := unstructured.SetNestedSlice(c.Object, mds, "spec", "topology", "workers", "machineDeployments"); err != nil {
		t.Fatal(err)
	}
	if got := autoscaledPools(c); len(got) != 0 {
		t.Errorf("autoscaledPools = %v", got)
	}
}

func TestAutoscaler(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	caCert, caKey := testCA(t)
	ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-ca"},
		Data: map[string][]byte{corev1.TLSCertKey: caCert, corev1.TLSPrivateKeyKey: caKey}}
	admin := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-kubeconfig"}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(autoscaledCluster(bounds("0", "2")), ca, admin,
		poolMD("base", nil), poolMD("burst", map[string]string{"other": "kept"})).Build()
	now := time.Now()
	r := &AutoscalerReconciler{Client: cl, now: func() time.Time { return now }}
	key := client.ObjectKey{Namespace: ns, Name: "web" + AutoscalerSuffix}
	run := func() ctrl.Result {
		t.Helper()
		res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: "web"}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	annotations := func(pool string) map[string]string {
		t.Helper()
		md := poolMD(pool, nil)
		if err := cl.Get(ctx, client.ObjectKeyFromObject(md), md); err != nil {
			t.Fatal(err)
		}
		return md.GetAnnotations()
	}
	kubeconfig := func() []byte {
		t.Helper()
		var s corev1.Secret
		if err := cl.Get(ctx, key, &s); err != nil {
			t.Fatal(err)
		}
		return s.Data[kubeconfigVolume]
	}

	res := run()
	want := map[string]string{"other": "kept", annotationCapacity + "cpu": "2", annotationCapacity + "memory": "1865782272",
		annotationCapacity + "ephemeral-disk": "16000000000",
		annotationCapacity + "labels":         "node.cluster.x-k8s.io/pool=burst,topology.kubernetes.io/region=main,topology.kubernetes.io/zone=pve1"}
	if got := annotations("burst"); !maps.Equal(got, want) {
		t.Errorf("annotations of burst = %v, want %v", got, want)
	}
	if got := annotations("base"); len(got) != 0 {
		t.Errorf("a pool without bounds got %v", got)
	}
	var dep appsv1.Deployment
	if err := cl.Get(ctx, key, &dep); err != nil {
		t.Fatal(err)
	}
	pod := dep.Spec.Template.Spec
	if pod.ServiceAccountName != AutoscalerServiceAccount ||
		!slices.Contains(pod.Containers[0].Args, "--node-group-auto-discovery=clusterapi:namespace="+ns+",clusterName=web") {
		t.Errorf("autoscaler pod: %+v", pod)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > autoscalerCertTTL-autoscalerCertRenew {
		t.Errorf("comes back after %s, too late to renew the certificate", res.RequeueAfter)
	}

	first := kubeconfig()
	// The same kubeconfig until it is due, then a new one.
	run()
	if string(kubeconfig()) != string(first) {
		t.Error("the kubeconfig was made again without need")
	}
	oldHash := dep.Spec.Template.Annotations["kurnik.run/config-hash"]
	now = now.Add(autoscalerCertTTL - autoscalerCertRenew + time.Hour)
	run()
	if string(kubeconfig()) == string(first) {
		t.Error("the kubeconfig was not renewed")
	}
	if err := cl.Get(ctx, key, &dep); err != nil {
		t.Fatal(err)
	}
	if dep.Spec.Template.Annotations["kurnik.run/config-hash"] == oldHash {
		t.Error("the autoscaler does not restart with the new kubeconfig")
	}

	// The owner's own capacity wins; without bounds both go.
	set := func(ann map[string]any) {
		t.Helper()
		c := autoscaledCluster(ann)
		cur := autoscaledCluster(nil)
		if err := cl.Get(ctx, client.ObjectKeyFromObject(c), cur); err != nil {
			t.Fatal(err)
		}
		c.SetResourceVersion(cur.GetResourceVersion())
		if err := cl.Update(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	own := bounds("0", "2")
	own[annotationCapacity+"memory"] = "1Gi"
	set(own)
	md := poolMD("burst", nil)
	if err := cl.Get(ctx, client.ObjectKeyFromObject(md), md); err != nil {
		t.Fatal(err)
	}
	ann := md.GetAnnotations()
	ann[annotationCapacity+"memory"] = "1Gi" // as Cluster API writes it
	md.SetAnnotations(ann)
	if err := cl.Update(ctx, md); err != nil {
		t.Fatal(err)
	}
	run()
	if got := annotations("burst")[annotationCapacity+"memory"]; got != "1Gi" {
		t.Errorf("the owner's capacity became %q", got)
	}
	set(nil)
	run()
	if got := annotations("burst"); got[annotationCapacity+"cpu"] != "" || got["other"] != "kept" {
		t.Errorf("annotations without bounds: %v", got)
	}
	for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.Secret{}} {
		if err := cl.Get(ctx, key, o); !apierrors.IsNotFound(err) {
			t.Errorf("%T is left: %v", o, err)
		}
	}
}

// The autoscaler goes as soon as its cluster is being deleted, and comes only
// once the cluster is granted and its control plane is up.
func TestAutoscalerFollowsTheCluster(t *testing.T) {
	ctx := context.Background()
	caCert, caKey := testCA(t)
	for _, tc := range []struct {
		name   string
		change func(c *unstructured.Unstructured)
		up     bool
		want   bool
	}{
		{"running", func(*unstructured.Unstructured) {}, true, true},
		{"not granted", func(c *unstructured.Unstructured) { c.SetAnnotations(nil) }, true, false},
		{"no control plane yet", func(*unstructured.Unstructured) {}, false, false},
		{"being deleted", func(c *unstructured.Unstructured) {
			now := metav1.Now()
			c.SetDeletionTimestamp(&now)
			c.SetFinalizers([]string{"cluster.cluster.x-k8s.io"})
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := autoscaledCluster(bounds("0", "2"))
			tc.change(c)
			objs := []client.Object{c, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web-ca"},
				Data: map[string][]byte{corev1.TLSCertKey: caCert, corev1.TLSPrivateKeyKey: caKey}}}
			if tc.up {
				objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web-kubeconfig"}})
			}
			dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web" + AutoscalerSuffix,
				OwnerReferences: []metav1.OwnerReference{{UID: c.GetUID()}}}}
			if !c.GetDeletionTimestamp().IsZero() {
				objs = append(objs, dep)
			}
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
			res, err := (&AutoscalerReconciler{Client: cl}).Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
			if err != nil {
				t.Fatal(err)
			}
			if err := cl.Get(ctx, client.ObjectKeyFromObject(dep), dep); (err == nil) != tc.want {
				t.Errorf("autoscaler: %v, want it %v", err, tc.want)
			}
			if !tc.up && res.RequeueAfter == 0 {
				t.Error("does not look again for the control plane")
			}
		})
	}
}

// The kubeconfig names a user without a group, so not an administrator, and
// is made again when the API address or the CA changes or it is due.
func TestAutoscalerKubeconfig(t *testing.T) {
	const server = "https://198.51.100.20:6443"
	now := time.Now()
	caCert, caKey := testCA(t)
	kc, err := clientKubeconfig(caCert, caKey, server, autoscalerUser, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(cfg.AuthInfos["workload"].ClientCertificateData)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caCert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("client certificate: %v", err)
	}
	if cert.Subject.CommonName != autoscalerUser || len(cert.Subject.Organization) != 0 {
		t.Errorf("client certificate is for %v", cert.Subject)
	}
	otherCA, _ := testCA(t)
	for _, tc := range []struct {
		name   string
		server string
		ca     []byte
		at     time.Time
		want   bool
	}{
		{"fresh", server, caCert, now, true},
		{"due", server, caCert, now.Add(autoscalerCertTTL - autoscalerCertRenew), false},
		{"another address", "https://198.51.100.21:6443", caCert, now, false},
		{"another CA", server, otherCA, now, false},
	} {
		if _, ok := kubeconfigValid(kc, tc.server, tc.ca, tc.at); ok != tc.want {
			t.Errorf("%s: valid = %v, want %v", tc.name, ok, tc.want)
		}
	}
	if _, ok := kubeconfigValid(nil, server, caCert, now); ok {
		t.Error("an empty kubeconfig is valid")
	}
}

// Another object of the same name, for example of a cluster "web-autoscaler",
// is not the autoscaler's to delete.
func TestAutoscalerLeavesForeignObjects(t *testing.T) {
	ctx := context.Background()
	c := autoscaledCluster(nil)
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: "web" + AutoscalerSuffix}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c, other).Build()
	if _, err := (&AutoscalerReconciler{Client: cl}).Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, client.ObjectKeyFromObject(other), other); err != nil {
		t.Errorf("the other object is gone: %v", err)
	}
}

func TestEnsureAutoscalerRBAC(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	ns := TenantNamespace("team-a")
	if err := ensureAutoscalerRBAC(ctx, cl, tenant, ns); err != nil {
		t.Fatal(err)
	}
	var role rbacv1.Role
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: AutoscalerServiceAccount}, &role); err != nil {
		t.Fatal(err)
	}
	for _, rule := range role.Rules {
		if slices.Contains(rule.Resources, "clusters") || slices.Contains(rule.Resources, "secrets") || slices.Contains(rule.Verbs, "*") {
			t.Errorf("the autoscaler may do too much: %+v", rule)
		}
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: AutoscalerServiceAccount}, &cm); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for doc := range strings.SplitSeq(cm.Data["autoscaler.yaml"], "---\n") {
		var o struct{ Kind string }
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, o.Kind)
	}
	if !slices.Equal(kinds, []string{"ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding"}) {
		t.Errorf("objects for the workload cluster: %v", kinds)
	}
}
