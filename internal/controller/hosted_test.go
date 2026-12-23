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
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	apiserverv1 "k8s.io/apiserver/pkg/apis/apiserver/v1"
	auditv1 "k8s.io/apiserver/pkg/apis/audit/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func hostedCluster() *unstructured.Unstructured {
	c := autoscaledCluster(nil)
	_ = unstructured.SetNestedField(c.Object, "hosted-v0.1.0", "spec", "topology", "classRef", "name")
	_ = setVariable(c, variableKurnik, map[string]any{"hosted": map[string]any{"apiPort": int64(30002), "konnectivityPort": int64(30003)}})
	return c
}

func TestHostedReservation(t *testing.T) {
	c := hostedCluster()
	got, err := worstCase(c, nil)
	// Pools: base 1+1 of 4/8/60, burst 1+1 of 2/2/20.
	if want := (kurnikv1.Quota{Clusters: 1, VCPUs: 1 + 8 + 4, MemoryGiB: 2 + 16 + 4, DiskGiB: 10 + 120 + 40}); err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	_ = unstructured.SetNestedField(c.Object, "standard-v0.4.0", "spec", "topology", "classRef", "name")
	if vms, _ := worstCase(c, nil); vms.VCPUs != 4+8+4 {
		t.Errorf("standard: %+v", vms)
	}
}

func reconcileHosted(t *testing.T, cl client.Client, now time.Time) ctrl.Result {
	t.Helper()
	r := &HostedReconciler{Client: cl, APIReader: cl, now: func() time.Time { return now }}
	res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: TenantNamespace("team-a"), Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestHostedDatastore(t *testing.T) {
	ctx, ns, now := t.Context(), TenantNamespace("team-a"), time.Now()
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(hostedCluster(),
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "default"}}).Build()
	reconcileHosted(t, cl, now)

	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web"}, c); err != nil || !slices.Contains(c.GetFinalizers(), finalizerDatastore) {
		t.Fatalf("finalizers %v, %v", c.GetFinalizers(), err)
	}
	etcd := client.ObjectKey{Namespace: ns, Name: "web-etcd"}
	var sec corev1.Secret
	var sts appsv1.StatefulSet
	if err := cl.Get(ctx, etcd, &sec); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, etcd, &sts); err != nil {
		t.Fatal(err)
	}
	for _, i := range sts.Spec.Template.Spec.Volumes[0].Secret.Items {
		if i.Key == keyCAKey {
			t.Error("the etcd pod gets the CA's key")
		}
	}
	// The certificate serves the name Kamaji connects to, and as a client's.
	pair, err := tls.X509KeyPair(sec.Data[keyServerCert], sec.Data[keyServerKey])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(sec.Data[keyCACert])
	for _, use := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "web-etcd." + ns + ".svc", KeyUsages: []x509.ExtKeyUsage{use}}); err != nil {
			t.Error(err)
		}
	}
	ds := &unstructured.Unstructured{}
	ds.SetGroupVersionKind(gvkDataStore)
	if err := cl.Get(ctx, client.ObjectKey{Name: ns + ".web"}, ds); err != nil {
		t.Fatal(err)
	}
	if ep, _, _ := unstructured.NestedStringSlice(ds.Object, "spec", "endpoints"); len(ep) != 1 || ep[0] != "web-etcd."+ns+".svc:2379" {
		t.Errorf("endpoints %v", ep)
	}
	var sa corev1.ServiceAccount
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "default"}, &sa); err != nil || sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken {
		t.Errorf("the default account's token is mounted: %+v, %v", sa, err)
	}

	// Again: nothing new. Near its end: a new certificate from the same CA.
	reconcileHosted(t, cl, now.Add(time.Hour))
	var again corev1.Secret
	_ = cl.Get(ctx, etcd, &again)
	if !bytes.Equal(again.Data[keyServerCert], sec.Data[keyServerCert]) {
		t.Error("the certificate changed without a reason")
	}
	reconcileHosted(t, cl, now.Add(hostedCertTTL-hostedCertRenew+time.Hour))
	_ = cl.Get(ctx, etcd, &again)
	if bytes.Equal(again.Data[keyServerCert], sec.Data[keyServerCert]) || !bytes.Equal(again.Data[keyCACert], sec.Data[keyCACert]) {
		t.Error("want a new certificate from the same CA")
	}
	if b, _ := pem.Decode(again.Data[keyServerCert]); b == nil {
		t.Error("the new certificate is not PEM")
	}
}

func TestHostedPolicies(t *testing.T) {
	ns := TenantNamespace("team-a")
	c := hostedCluster()
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c).Build()
	get := func(name string) networkingv1.NetworkPolicy {
		var np networkingv1.NetworkPolicy
		if err := cl.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, &np); err != nil {
			t.Fatal(err)
		}
		if len(np.Spec.PolicyTypes) != 2 {
			t.Errorf("%s limits only %v", name, np.Spec.PolicyTypes)
		}
		return np
	}
	reconcileHosted(t, cl, time.Now())
	cp := get("web-control-plane")
	if in := cp.Spec.Ingress; len(in) != 1 || len(in[0].Ports) != 2 || in[0].Ports[0].Port.IntVal != 30002 || in[0].Ports[1].Port.IntVal != 30003 {
		t.Errorf("control plane ingress %+v", in)
	}
	for _, e := range cp.Spec.Egress {
		// An empty list would mean everywhere, or every port.
		if len(e.To) == 0 || len(e.Ports) == 0 {
			t.Errorf("open egress rule %+v", e)
		}
	}
	own := map[string]string{labelKamajiDataStore: ns + ".web"}
	if !maps.Equal(cp.Spec.PodSelector.MatchLabels, own) {
		t.Errorf("control plane policy selects %+v", cp.Spec.PodSelector)
	}
	// Closed even without that label.
	if deny := get("web-control-plane-deny").Spec; len(deny.Ingress)+len(deny.Egress) != 0 ||
		len(deny.PodSelector.MatchExpressions) != 1 || deny.PodSelector.MatchExpressions[0].Key != labelKamajiName {
		t.Errorf("deny policy %+v", deny)
	}
	etcd := get("web-etcd")
	if from := etcd.Spec.Ingress[0].From[0].PodSelector; from == nil || !maps.Equal(from.MatchLabels, own) {
		t.Errorf("another cluster's control plane reaches the etcd: %+v", from)
	}
	if len(etcd.Spec.Egress) != 0 || len(etcd.Spec.Ingress) != 1 || len(etcd.Spec.Ingress[0].From) != 2 {
		t.Errorf("etcd policy %+v", etcd.Spec)
	}

	// Without ports nothing gets in, rather than everything.
	if in := ingressOn(nil); in != nil {
		t.Errorf("ingress without ports %+v", in)
	}
}

func TestAuthenticationConfiguration(t *testing.T) {
	b, err := authenticationConfiguration(hostedOIDC{IssuerURL: "https://id.example.org", ClientID: "k", CA: "PEM"})
	if err != nil {
		t.Fatal(err)
	}
	// Strictly, as the API server reads it.
	var got apiserverv1.AuthenticationConfiguration
	if err := yaml.UnmarshalStrict(b, &got); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	j := got.JWT[0]
	if j.Issuer.EgressSelectorType != apiserverv1.EgressSelectorCluster || j.Issuer.CertificateAuthority != "PEM" ||
		j.ClaimMappings.Username.Claim != "email" || *j.ClaimMappings.Username.Prefix != "oidc:" ||
		j.ClaimMappings.Groups.Claim != "groups" || *j.ClaimMappings.Groups.Prefix != "oidc:" {
		t.Errorf("%s", b)
	}
}

// Class standard has the same file as a template; only the way to the provider
// differs. Do not point this test at a newer class: see below.
func TestAuthenticationIsTheSameInBothClasses(t *testing.T) {
	b, err := os.ReadFile("../../classes/standard/standard-v0.7.0.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, text, found := strings.Cut(string(b), "path: /etc/kubernetes/kurnik/authentication.yaml\n")
	_, text, found2 := strings.Cut(text, "content: |\n")
	text, _, found3 := strings.Cut(text, "      - op: add\n")
	if !found || !found2 || !found3 {
		t.Fatal("the class has no authentication file")
	}
	tmpl := template.Must(template.New("").Funcs(template.FuncMap{"quote": strconv.Quote}).Parse(text))
	for _, o := range []hostedOIDC{
		{IssuerURL: "https://id.example.org", ClientID: "k", MaxTokenLifetimeMinutes: 60},
		{IssuerURL: "https://id.example.org", ClientID: "k", CA: "-----BEGIN\nX\n", MaxTokenLifetimeMinutes: MaxTokenLifetimeMinutes},
	} {
		v := OIDC{IssuerURL: o.IssuerURL, ClientID: o.ClientID, UsernameClaim: "email", GroupsClaim: "groups", CA: o.CA,
			MaxTokenLifetimeMinutes: o.MaxTokenLifetimeMinutes}.Variable(o.MaxTokenLifetimeMinutes != MaxTokenLifetimeMinutes)
		if v["ca"] == nil {
			v["ca"] = ""
		}
		var out strings.Builder
		if err := tmpl.Execute(&out, map[string]any{"oidc": v}); err != nil {
			t.Fatal(err)
		}
		var standard, hosted apiserverv1.AuthenticationConfiguration
		if err := yaml.UnmarshalStrict([]byte(out.String()), &standard); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		b, err := authenticationConfiguration(o)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.UnmarshalStrict(b, &hosted); err != nil {
			t.Fatal(err)
		}
		hosted.JWT[0].Issuer.EgressSelectorType = ""
		if !reflect.DeepEqual(standard, hosted) {
			t.Errorf("standard:\n%s\nhosted:\n%s", out.String(), b)
		}
	}
}

// TestHardeningIsTheSameInBothClasses compares the operator's admission and
// audit settings, for hosted control planes, with the files of the class release
// they came with, and reads them strictly, as the API server does.
//
// The operator's files reach every hosted cluster, also those already running,
// so they are released as the class is and never change. Do not point this test
// at a newer class: other settings go into new files for a new class hosted.
func TestHardeningIsTheSameInBothClasses(t *testing.T) {
	class, err := os.ReadFile("../../classes/standard/standard-v0.7.0.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"admission.yaml": hostedAdmission, "audit-policy.yaml": hostedAuditPolicy} {
		var want strings.Builder
		for line := range strings.Lines(content) {
			want.WriteString("            " + line)
		}
		if !strings.Contains(string(class), "/etc/kubernetes/kurnik/"+name+"\n") || !strings.Contains(string(class), want.String()) {
			t.Errorf("%s differs from the released class; it must not change, add a new file for a new class hosted", name)
		}
	}
	var admission apiserverv1.AdmissionConfiguration
	if err := yaml.UnmarshalStrict([]byte(hostedAdmission), &admission); err != nil {
		t.Error(err)
	}
	var policy auditv1.Policy
	if err := yaml.UnmarshalStrict([]byte(hostedAuditPolicy), &policy); err != nil || len(policy.Rules) == 0 {
		t.Errorf("%v %+v", err, policy)
	}
	for _, r := range policy.Rules {
		if r.Level != auditv1.LevelNone && r.Level != auditv1.LevelMetadata {
			t.Errorf("rule %+v logs the content of objects", r)
		}
	}
}

func TestFreeHostedPort(t *testing.T) {
	first := hostedCluster()
	_ = setVariable(first, variableKurnik, map[string]any{"hosted": map[string]any{"apiPort": int64(30000), "konnectivityPort": int64(30001)}})
	other := hostedCluster()
	other.SetNamespace(TenantNamespace("team-b"))
	other.SetUID("other")
	fresh := hostedCluster()
	fresh.SetUID("fresh")
	r := &ClusterReconciler{Client: fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(first, other).Build()}
	if p, err := r.freeHostedPort(t.Context(), fresh); err != nil || p != 30004 {
		t.Errorf("got %d, %v; want 30004", p, err)
	}
	// Its own ports are not in its way.
	if p, err := r.freeHostedPort(t.Context(), first); err != nil || p != 30000 {
		t.Errorf("got %d, %v; want 30000", p, err)
	}
}

func TestHostedReplicas(t *testing.T) {
	c := hostedCluster()
	_ = unstructured.SetNestedField(c.Object, int64(3), "spec", "topology", "controlPlane", "replicas")
	if _, err := worstCase(c, nil); err == nil {
		t.Error("three replicas pass for the fixed amount")
	}
}

func TestHostedLeavesOthersAlone(t *testing.T) {
	standard := hostedCluster()
	_ = unstructured.SetNestedField(standard.Object, "standard-v0.4.0", "spec", "topology", "classRef", "name")
	waiting := hostedCluster()
	waiting.SetAnnotations(nil)
	for name, c := range map[string]*unstructured.Unstructured{"standard": standard, "not granted": waiting} {
		cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c).Build()
		reconcileHosted(t, cl, time.Now())
		var l appsv1.StatefulSetList
		if err := cl.List(t.Context(), &l); err != nil || len(l.Items) != 0 {
			t.Errorf("%s: %d etcds, %v", name, len(l.Items), err)
		}
	}
}

func TestHostedDataStoreName(t *testing.T) {
	if n := HostedDataStore("tenant-team-a", "web"); n != "tenant-team-a.web" {
		t.Error(n)
	}
	long := strings.Repeat("a", 32)
	a, b := HostedDataStore("tenant-"+long, long), HostedDataStore("tenant-"+long, long+"b")
	if a == b || len(validation.IsValidLabelValue(a)) > 0 || len(validation.IsDNS1123Subdomain(a)) > 0 {
		t.Errorf("%q, %q", a, b)
	}
}

// Whoever deletes a Cluster chooses what happens to its dependents, so
// nothing the operator makes for it may be one.
func TestHostedNoDependents(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(hostedCluster()).Build()
	reconcileHosted(t, cl, time.Now())
	n := 0
	for _, l := range []client.ObjectList{&appsv1.StatefulSetList{}, &corev1.SecretList{}, &corev1.ServiceList{},
		&corev1.ConfigMapList{}, &networkingv1.NetworkPolicyList{}} {
		if err := cl.List(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		_ = meta.EachListItem(l, func(o runtime.Object) error {
			n++
			if obj := o.(client.Object); len(obj.GetOwnerReferences()) > 0 {
				t.Errorf("%T %s has an owner", o, obj.GetName())
			}
			return nil
		})
	}
	if n != 7 {
		t.Errorf("%d objects", n)
	}
}

// The etcd stays until Kamaji has cleaned up: control plane, DataStore,
// Cluster, in this order.
func TestHostedRelease(t *testing.T) {
	ctx, ns := t.Context(), TenantNamespace("team-a")
	tcp := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"dataStore": ns + ".web"}}}
	tcp.SetGroupVersionKind(gvkDataStore.GroupVersion().WithKind("TenantControlPlane"))
	tcp.SetNamespace(ns)
	tcp.SetName("web-x7k2p")
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(hostedCluster(), tcp).Build()
	reconcileHosted(t, cl, time.Now())
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	ds := &unstructured.Unstructured{}
	ds.SetGroupVersionKind(gvkDataStore)
	clusterKey, dsKey := client.ObjectKey{Namespace: ns, Name: "web"}, client.ObjectKey{Name: ns + ".web"}
	if err := cl.Get(ctx, clusterKey, c); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, c); err != nil {
		t.Fatal(err)
	}
	if res := reconcileHosted(t, cl, time.Now()); res.RequeueAfter == 0 {
		t.Error("does not wait for the control plane")
	}
	if err := cl.Get(ctx, dsKey, ds); err != nil {
		t.Fatalf("the DataStore went before the control plane: %v", err)
	}
	if err := cl.Delete(ctx, tcp); err != nil {
		t.Fatal(err)
	}
	// Its last pod may still run a tenant's API server.
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-x7k2p-0",
		Labels: map[string]string{labelKamajiDataStore: ns + ".web"}}}
	if err := cl.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if res := reconcileHosted(t, cl, time.Now()); res.RequeueAfter == 0 {
		t.Error("does not wait for the control plane's pods")
	}
	for _, suffix := range []string{HostedEtcdSuffix, hostedPolicySuffix} {
		if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web" + suffix}, &networkingv1.NetworkPolicy{}); err != nil {
			t.Errorf("policy web%s went before the pods: %v", suffix, err)
		}
	}
	if err := cl.Delete(ctx, pod); err != nil {
		t.Fatal(err)
	}
	reconcileHosted(t, cl, time.Now())
	for name, o := range map[string]client.Object{"web" + HostedEtcdSuffix: &appsv1.StatefulSet{},
		"web" + hostedPolicySuffix: &networkingv1.NetworkPolicy{}, "web" + hostedAuthSuffix: &corev1.ConfigMap{},
		"web" + hostedAPIServerSuffix: &corev1.ConfigMap{}} {
		if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, o); !apierrors.IsNotFound(err) {
			t.Errorf("%T %s stays: %v", o, name, err)
		}
	}
	if err := cl.Get(ctx, dsKey, ds); !apierrors.IsNotFound(err) {
		t.Errorf("the DataStore stays: %v", err)
	}
	if err := cl.Get(ctx, clusterKey, c); !apierrors.IsNotFound(err) {
		t.Errorf("the Cluster stays: %v", err)
	}
}
