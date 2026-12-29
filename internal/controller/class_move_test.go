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
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

const (
	moveNS  = "tenant-a"
	oldRel  = "standard-v0.3.0"
	newRel  = "standard-v0.5.0"
	readyOK = "True"
)

// moveWorld is a management cluster in which the test plays Cluster API and
// CAAPH: play does what they would do between two reconciles.
type moveWorld struct {
	t *testing.T
	client.Client
	rec *record.FakeRecorder
	// failAt makes the operator's write of that number fail; 0 fails none.
	failAt, writes int
	// beforeDelete is what another does just before the operator's delete.
	beforeDelete func(client.Object)
	// broken is a chart of the new set that does not deploy.
	broken string
	// uninstalled are the Helm releases CAAPH removed from the cluster.
	uninstalled []string
	// replacedParts are the parts whose machines were replaced, in order.
	replacedParts []string
}

func obj(gvk schema.GroupVersionKind, ns, name string, labels map[string]string, content map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: content}
	if content == nil {
		u.Object = map[string]any{}
	}
	u.SetGroupVersionKind(gvk)
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetLabels(labels)
	return u
}

func chartProxy(ns, rel, chart string) *unstructured.Unstructured {
	return obj(gvkHelmChartProx, ns, rel+"-"+chart, map[string]string{LabelAddonSet: rel},
		map[string]any{"spec": map[string]any{"releaseName": chart, "namespace": "kube-system"}})
}

func chartRecord(rel, chart, ready string) *unstructured.Unstructured {
	u := obj(gvkChartRecord, moveNS, rel+"-"+chart+"-web", map[string]string{LabelClusterName: "web", labelChartProxy: rel + "-" + chart},
		map[string]any{"spec": map[string]any{"releaseName": chart, "namespace": "kube-system"},
			"status": map[string]any{"observedGeneration": int64(0), "conditions": []any{
				map[string]any{"type": "Ready", "status": ready, "reason": "Test", "message": "chart says " + ready}}}})
	u.SetFinalizers([]string{finalizerChart})
	return u
}

// nodePart is a control plane or pool of one machine. Its spec names the
// release its machines should be of, its status the one they are of.
func nodePart(gvk schema.GroupVersionKind, name string) *unstructured.Unstructured {
	return obj(gvk, moveNS, name, map[string]string{LabelClusterName: "web"}, map[string]any{
		"spec": map[string]any{"replicas": int64(1), "class": oldRel},
		"status": map[string]any{"class": oldRel, "observedGeneration": int64(0), "replicas": int64(1),
			"upToDateReplicas": int64(1), "availableReplicas": int64(1)}})
}

func newMoveWorld(t *testing.T, extra ...client.Object) *moveWorld {
	t.Helper()
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), kurnikv1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	class := func(name string, prefixes bool) *unstructured.Unstructured {
		network := map[string]any{}
		if prefixes {
			network["nodePrefixes"] = map[string]any{"type": "array"}
		}
		return obj(gvkCluster.GroupVersion().WithKind("ClusterClass"), SystemNamespace, name, nil, map[string]any{
			"spec": map[string]any{"variables": []any{map[string]any{"name": variableKurnik, "schema": map[string]any{
				"openAPIV3Schema": map[string]any{"properties": map[string]any{"network": map[string]any{"properties": network}}}}}}}})
	}
	cluster := obj(gvkCluster, moveNS, "web", map[string]string{LabelAddonSet: oldRel, LabelTenant: "a"}, map[string]any{
		"spec": map[string]any{"paused": true, "topology": map[string]any{
			"classRef": map[string]any{"name": newRel, "namespace": SystemNamespace},
			"variables": []any{map[string]any{"name": variableKurnik, "value": map[string]any{
				"controlPlaneEndpoint": "192.0.2.10", "network": map[string]any{"bridge": "v1"}}}}}},
		"status": map[string]any{"phase": "Provisioned"}})
	cluster.SetAnnotations(map[string]string{AnnotationGranted: valueTrue})
	if err := (ClassMove{From: []string{oldRel}, To: newRel, Phase: MovePreparing, Since: metav1.Now()}).Write(cluster); err != nil {
		t.Fatal(err)
	}
	worker := obj(gvkMachine, moveNS, "web-worker", map[string]string{LabelClusterName: "web"}, nil)
	master := obj(gvkMachine, moveNS, "web-cp", map[string]string{LabelClusterName: "web", labelCAPIControlPlane: ""}, nil)
	objs := append(extra,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
			Data: map[string]string{"id": "abcde"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: moveNS, Labels: map[string]string{LabelTenant: "a"}}},
		&kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: kurnikv1.TenantSpec{Network: kurnikv1.TenantNetwork{
			Subnets: []kurnikv1.Subnet{{CIDR: "192.0.2.0/24", Addresses: []string{"192.0.2.10-192.0.2.20"}}}}}},
		cluster, worker, master, class(oldRel, false), class(newRel, true),
		nodePart(gvkControlPlane, "web-cp"), nodePart(gvkPool, "web-pool-1"), nodePart(gvkPool, "web-pool-2"),
		chartRecord(oldRel, "cilium", readyOK), chartRecord(oldRel, "csi", readyOK), chartRecord(oldRel, "gone", readyOK))
	for _, chart := range []string{"cilium", "csi", "added"} {
		objs = append(objs, chartProxy(SystemNamespace, newRel, chart), chartProxy(moveNS, newRel, chart))
	}
	w := &moveWorld{t: t, rec: record.NewFakeRecorder(100)}
	w.Client = fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(cluster).Build()
	return w
}

// reconcile runs the operator once, as a new process would.
func (w *moveWorld) reconcile() error {
	fail := func() error {
		w.writes++
		if w.writes == w.failAt {
			return errors.New("the operator stopped here")
		}
		return nil
	}
	c := interceptor.NewClient(w.Client.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			if err := fail(); err != nil {
				return err
			}
			if w.beforeDelete != nil {
				w.beforeDelete(o)
			}
			return c.Delete(ctx, o, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
			if err := fail(); err != nil {
				return err
			}
			return c.Update(ctx, o, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
			if err := fail(); err != nil {
				return err
			}
			return c.Patch(ctx, o, p, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, o client.Object, opts ...client.SubResourceUpdateOption) error {
			if err := fail(); err != nil {
				return err
			}
			return c.SubResource(sub).Update(ctx, o, opts...)
		},
	})
	r := &ClusterReconciler{Client: c, Recorder: w.rec}
	_, err := r.grant(w.t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: moveNS, Name: "web"}}, "a")
	return err
}

func (w *moveWorld) list(gvk schema.GroupVersionKind) []unstructured.Unstructured {
	w.t.Helper()
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvk)
	if err := w.List(w.t.Context(), l, client.InNamespace(moveNS)); err != nil {
		w.t.Fatal(err)
	}
	return l.Items
}

func (w *moveWorld) cluster() *unstructured.Unstructured {
	w.t.Helper()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := w.Get(w.t.Context(), client.ObjectKey{Namespace: moveNS, Name: "web"}, c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *moveWorld) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// play is one round of Cluster API and CAAPH.
func (w *moveWorld) play() {
	w.t.Helper()
	ctx := w.t.Context()
	c := w.cluster()
	if clusterPaused(c) {
		return
	}
	// CAAPH, told that the cluster is no longer paused, reconciles every record
	// it still has: each gets its finalizer back, whatever it is annotated
	// with, and one of a set the cluster has left is then deleted, which
	// uninstalls the chart.
	set := c.GetLabels()[LabelAddonSet]
	for _, rec := range w.list(gvkChartRecord) {
		if strings.HasPrefix(rec.GetLabels()[labelChartProxy], set) {
			continue
		}
		w.uninstalled = append(w.uninstalled, releaseOf(&rec))
		rec.SetFinalizers(nil)
		w.must(w.Update(ctx, &rec))
		w.must(client.IgnoreNotFound(w.Delete(ctx, &rec)))
	}
	for _, p := range w.list(gvkHelmChartProx) {
		if p.GetLabels()[LabelAddonSet] != set {
			continue
		}
		chart, _, _ := unstructured.NestedString(p.Object, "spec", "releaseName")
		ready := readyOK
		if chart == w.broken {
			ready = "False"
		}
		rec := chartRecord(set, chart, ready)
		w.must(client.IgnoreAlreadyExists(w.Create(ctx, rec)))
	}
	// The topology controller writes the class to every part, held or not.
	class, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	parts := append(w.list(gvkControlPlane), w.list(gvkPool)...)
	for _, p := range parts {
		_ = unstructured.SetNestedField(p.Object, class, "spec", "class")
		if have, _, _ := unstructured.NestedString(p.Object, "status", "class"); have != class {
			if _, held := p.GetAnnotations()[annotationCAPIPaused]; !held {
				_ = unstructured.SetNestedField(p.Object, class, "status", "class")
				w.replacedParts = append(w.replacedParts, p.GetName())
			}
		}
		w.must(w.Update(ctx, &p))
	}
	conds := clusterConditions(c)
	meta.SetStatusCondition(&conds, metav1.Condition{Type: "TopologyReconciled", Status: metav1.ConditionTrue, Reason: "Test",
		ObservedGeneration: c.GetGeneration()})
	w.must(setClusterConditions(c, conds))
	w.must(w.Status().Update(ctx, c))
}

// settle lets the time pass that a phase waits at least.
func (w *moveWorld) settle() {
	c := w.cluster()
	m, err := ReadClassMove(c)
	w.must(err)
	if m == nil {
		return
	}
	m.Since = metav1.NewTime(time.Now().Add(-moveSettle))
	w.must(m.Write(c))
	w.must(w.Update(w.t.Context(), c))
}

// run reconciles and plays until the cluster no longer moves, or rounds end.
func (w *moveWorld) run(rounds int) bool {
	w.t.Helper()
	for range rounds {
		if err := w.reconcile(); err != nil && w.failAt == 0 {
			w.t.Fatal(err)
		}
		w.play()
		w.settle()
		if _, moving := w.cluster().GetAnnotations()[AnnotationClassMove]; !moving {
			return true
		}
	}
	return false
}

func (w *moveWorld) condition() *metav1.Condition {
	return meta.FindStatusCondition(clusterConditions(w.cluster()), ConditionClassMove)
}

// checkMoved checks a cluster whose move is over.
func (w *moveWorld) checkMoved() {
	w.t.Helper()
	c := w.cluster()
	if clusterPaused(c) || c.GetLabels()[LabelAddonSet] != newRel || w.condition() != nil {
		w.t.Errorf("after the move: paused %v, set %s, condition %v", clusterPaused(c), c.GetLabels()[LabelAddonSet], w.condition())
	}
	if want := []string{"kube-system/gone"}; !slices.Equal(w.uninstalled, want) {
		w.t.Errorf("uninstalled %v, want only %v", w.uninstalled, want)
	}
	if want := []string{"web-cp", "web-pool-1", "web-pool-2"}; !slices.Equal(w.replacedParts, want) {
		w.t.Errorf("replaced %v, want %v in this order", w.replacedParts, want)
	}
	for _, p := range append(w.list(gvkControlPlane), w.list(gvkPool)...) {
		if ann := p.GetAnnotations(); ann[annotationCAPIPaused] != "" || ann[annotationHeld] != "" {
			w.t.Errorf("%s is still held: %v", p.GetName(), ann)
		}
	}
	for _, m := range w.list(gvkMachine) {
		if _, hook := m.GetAnnotations()[AnnotationAddressHook]; hook != (m.GetName() == "web-worker") {
			w.t.Errorf("machine %s has the address hook: %v", m.GetName(), hook)
		}
	}
	var value map[string]any
	vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
	variable(vars, variableKurnik, &value)
	if network, _ := value["network"].(map[string]any); network["nodePrefixes"] == nil {
		w.t.Errorf("the variable the new class declares was not written: %v", value)
	}
}

func TestClassMove(t *testing.T) {
	w := newMoveWorld(t)
	if !w.run(20) {
		t.Fatalf("the move did not end: %v", w.condition())
	}
	w.checkMoved()
	close(w.rec.Events)
	var got []string
	for e := range w.rec.Events {
		got = append(got, strings.Fields(e)[1])
	}
	if want := []string{"UpdatingAddons", "ReplacingControlPlane", "ReplacingWorkers", "ClassMoved"}; !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// An operator that stops at any write goes on from there and does no harm.
func TestClassMoveStoppedAtEveryWrite(t *testing.T) {
	whole := newMoveWorld(t)
	if !whole.run(20) {
		t.Fatal("the move did not end")
	}
	if whole.writes < 10 {
		t.Fatalf("only %d writes: the test does not see the operator's writes", whole.writes)
	}
	for n := 1; n <= whole.writes; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			w := newMoveWorld(t)
			w.failAt = n
			if !w.run(25) {
				t.Fatalf("the move did not end: %v", w.condition())
			}
			w.checkMoved()
		})
	}
}

// With a chart that does not deploy, the nodes stay on the old release and
// the condition names the chart.
func TestClassMoveWithBrokenChart(t *testing.T) {
	w := newMoveWorld(t)
	w.broken = "csi"
	if w.run(10) {
		t.Fatal("the move ended although a chart does not deploy")
	}
	if len(w.replacedParts) > 0 {
		t.Errorf("replaced %v although a chart does not deploy", w.replacedParts)
	}
	if c := w.condition(); c == nil || c.Reason != string(MoveUpdatingAddons) || !strings.Contains(c.Message, "kube-system/csi (chart says False)") {
		t.Errorf("condition %v does not name the chart", c)
	}
}

// CAAPH may put its finalizer back between the operator's two writes. The
// record must then stay: deleted, it would take the chart with it.
func TestClassMoveFinalizerPutBack(t *testing.T) {
	w := newMoveWorld(t)
	raced := 0
	w.beforeDelete = func(o client.Object) {
		if raced++; raced > 3 {
			return
		}
		rec := &unstructured.Unstructured{}
		rec.SetGroupVersionKind(gvkChartRecord)
		w.must(w.Get(t.Context(), client.ObjectKeyFromObject(o), rec))
		rec.SetFinalizers([]string{finalizerChart})
		w.must(w.Update(t.Context(), rec))
	}
	w.must(w.reconcile())
	for _, rec := range w.list(gvkChartRecord) {
		if !rec.GetDeletionTimestamp().IsZero() {
			t.Errorf("record %s is being deleted with its finalizer on", rec.GetName())
		}
	}
	if !clusterPaused(w.cluster()) {
		t.Error("the cluster was unpaused although old records are left")
	}
	if !w.run(20) {
		t.Fatalf("the move did not end: %v", w.condition())
	}
	w.checkMoved()
}

// A pool added while the add-ons change waits like the others.
func TestClassMoveHoldsAddedPool(t *testing.T) {
	w := newMoveWorld(t)
	w.broken = "csi"
	w.run(5)
	w.must(w.Create(t.Context(), nodePart(gvkPool, "web-pool-3")))
	w.run(3)
	if len(w.replacedParts) > 0 {
		t.Errorf("replaced %v before the add-ons were ready", w.replacedParts)
	}
}

func TestClassMoveWaitsBeforeTheSwitch(t *testing.T) {
	t.Run("for a rollout", func(t *testing.T) {
		w := newMoveWorld(t)
		p := w.list(gvkPool)[0]
		_ = unstructured.SetNestedField(p.Object, int64(0), "status", "upToDateReplicas")
		w.must(w.Update(t.Context(), &p))
		checkWaits(t, w, "back to "+oldRel)
	})
	t.Run("for a chart", func(t *testing.T) {
		w := newMoveWorld(t, chartRecord(oldRel, "slow", "False"))
		checkWaits(t, w, "kube-system/slow")
	})
	t.Run("for the new add-on set", func(t *testing.T) {
		w := newMoveWorld(t, chartProxy(SystemNamespace, newRel, "late"))
		checkWaits(t, w, newRel+"-late")
	})
}

// A move writes the present settings of the installation's provider, where the
// new class knows them, and leaves an owner's own provider alone.
func TestRefreshOIDC(t *testing.T) {
	inst := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap},
		Data: map[string]string{"id": "abcde", KeyOIDCIssuerURL: "https://idp.example", KeyOIDCClientID: "all",
			KeyOIDCMaxLifetime: "60"}}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: kurnikv1.TenantSpec{OIDCClientID: "only-a"}}
	class := func(name string, fields map[string]any) *unstructured.Unstructured {
		return obj(gvkCluster.GroupVersion().WithKind("ClusterClass"), SystemNamespace, name, nil, map[string]any{
			"spec": map[string]any{"variables": []any{map[string]any{"name": VariableOIDC, "schema": map[string]any{
				"openAPIV3Schema": map[string]any{"properties": fields}}}}}})
	}
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), kurnikv1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	r := &ClusterReconciler{Client: fake.NewClientBuilder().WithScheme(s).WithObjects(inst, tenant,
		class("old", map[string]any{}), class("new", map[string]any{FieldTokenLifetime: map[string]any{"type": "integer"}})).Build()}
	for _, tc := range []struct {
		name, class, mark, issuer string
		limit, wantLimit          any
		wantIssuer, wantClient    string
	}{
		{"the platform's", "new", OIDCFromPlatform, "https://idp.example", nil, int64(60), "https://idp.example", "only-a"},
		{"a limit set by hand", "new", OIDCFromPlatform, "https://idp.example", int64(30), int64(30), "https://idp.example", "only-a"},
		{"a class without the limit", "old", OIDCFromPlatform, "https://idp.example", nil, nil, "https://idp.example", "only-a"},
		{"another provider from the platform", "new", OIDCFromPlatform, "https://old.example", nil, int64(60), "https://old.example", "all"},
		{"the same one, named by an owner", "new", "", "https://idp.example", nil, int64(60), "https://idp.example", "only-a"},
		{"an owner's own", "new", "", "https://own.example", nil, nil, "https://own.example", "all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := map[string]any{"issuerURL": tc.issuer, "clientID": "all"}
			if tc.limit != nil {
				value[FieldTokenLifetime] = tc.limit
			}
			c := obj(gvkCluster, moveNS, "web", nil, map[string]any{"spec": map[string]any{"topology": map[string]any{
				"classRef":  map[string]any{"name": tc.class, "namespace": SystemNamespace},
				"variables": []any{map[string]any{"name": VariableOIDC, "value": value}}}}})
			if tc.mark != "" {
				c.SetAnnotations(map[string]string{AnnotationOIDC: tc.mark})
			}
			i, err := readInstallation(t.Context(), r.Client)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.refreshOIDC(t.Context(), c, i, "a"); err != nil {
				t.Fatal(err)
			}
			vars, _, _ := unstructured.NestedSlice(c.Object, "spec", "topology", "variables")
			got := vars[0].(map[string]any)["value"].(map[string]any)
			if got["issuerURL"] != tc.wantIssuer || got["clientID"] != tc.wantClient || got[FieldTokenLifetime] != tc.wantLimit {
				t.Errorf("got %v", got)
			}
		})
	}
}

// Settings that cannot be used hold what depends on them, and nothing else.
func TestInvalidOIDCSettings(t *testing.T) {
	inst := Installation{OIDCIssuer: "https://idp.example", OIDCErr: errors.New("no client ID")}
	for issuer, refused := range map[string]bool{"": true, "https://idp.example": true, "https://own.example": false} {
		c := obj(gvkCluster, moveNS, "web", nil, map[string]any{"spec": map[string]any{"topology": map[string]any{}}})
		if issuer != "" {
			_ = setVariable(c, VariableOIDC, map[string]any{"issuerURL": issuer, "clientID": "k"})
		}
		if got := oidcRefusal(c, inst, &kurnikv1.Tenant{}); (got != "") != refused {
			t.Errorf("issuer %q: %q", issuer, got)
		}
	}
	w := newMoveWorld(t)
	c := w.cluster()
	w.must(setVariable(c, VariableOIDC, map[string]any{"issuerURL": "https://idp.example", "clientID": "k"}))
	w.must(w.Update(t.Context(), c))
	cm := &corev1.ConfigMap{}
	w.must(w.Get(t.Context(), client.ObjectKey{Namespace: SystemNamespace, Name: InstallationConfigMap}, cm))
	cm.Data[KeyOIDCIssuerURL] = "https://idp.example"
	w.must(w.Update(t.Context(), cm))
	checkWaits(t, w, "identity provider is not usable")
}

// At the grant a cluster that names the installation's provider gets the
// present client ID and limit, whatever it waited with.
func TestSetPlatformOIDC(t *testing.T) {
	class := obj(gvkCluster.GroupVersion().WithKind("ClusterClass"), SystemNamespace, "new", nil, map[string]any{
		"spec": map[string]any{"variables": []any{map[string]any{"name": VariableOIDC, "schema": map[string]any{
			"openAPIV3Schema": map[string]any{"properties": map[string]any{FieldTokenLifetime: map[string]any{"type": "integer"}}}}}}}})
	r := &ClusterReconciler{Client: fake.NewClientBuilder().WithObjects(class).Build()}
	tenant := &kurnikv1.Tenant{Spec: kurnikv1.TenantSpec{OIDCClientID: "only-a"}}
	inst := Installation{OIDC: &OIDC{IssuerURL: "https://idp.example", ClientID: "all", MaxTokenLifetimeMinutes: 60}}
	for _, tc := range []struct {
		name, class string
		have        map[string]any
		platform    bool
		client      any
		limit       any
	}{
		{"none", "new", nil, true, "only-a", int64(60)},
		{"the platform's by name", "new", map[string]any{"issuerURL": "https://idp.example", "clientID": "all"}, false, "only-a", int64(60)},
		{"with an earlier limit", "new", map[string]any{"issuerURL": "https://idp.example", "clientID": "all",
			FieldTokenLifetime: int64(1440)}, false, "only-a", int64(60)},
		{"their own", "new", map[string]any{"issuerURL": "https://own.example", "clientID": "x"}, false, "x", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := obj(gvkCluster, moveNS, "web", nil, map[string]any{"spec": map[string]any{"topology": map[string]any{
				"classRef": map[string]any{"name": tc.class, "namespace": SystemNamespace}}}})
			if tc.have != nil {
				if err := setVariable(c, VariableOIDC, tc.have); err != nil {
					t.Fatal(err)
				}
			}
			platform, err := r.setPlatformOIDC(t.Context(), c, inst, tenant)
			if got := oidcValue(c); err != nil || platform != tc.platform || got["clientID"] != tc.client || got[FieldTokenLifetime] != tc.limit {
				t.Errorf("platform %v, %v (%v)", platform, got, err)
			}
		})
	}
	gone := obj(gvkCluster, moveNS, "web", nil, map[string]any{"spec": map[string]any{"topology": map[string]any{
		"classRef": map[string]any{"name": "gone", "namespace": SystemNamespace}}}})
	if _, err := r.setPlatformOIDC(t.Context(), gone, inst, tenant); err == nil {
		t.Error("a class that is not there counts as one without the limit")
	}
}

func checkWaits(t *testing.T, w *moveWorld, message string) {
	t.Helper()
	w.must(w.reconcile())
	c := w.cluster()
	if !clusterPaused(c) || c.GetLabels()[LabelAddonSet] != oldRel {
		t.Errorf("the cluster was switched: paused %v, set %s", clusterPaused(c), c.GetLabels()[LabelAddonSet])
	}
	if cond := w.condition(); cond == nil || !strings.Contains(cond.Message, message) {
		t.Errorf("condition %v; want it to say %q", cond, message)
	}
	for _, p := range w.list(gvkPool) {
		if _, held := p.GetAnnotations()[annotationCAPIPaused]; held {
			t.Errorf("%s is held although the move cannot begin", p.GetName())
		}
	}
}

// setPhase puts the cluster into a phase, with everything a move holds held.
func (w *moveWorld) setPhase(phase ClassMovePhase) {
	w.t.Helper()
	ctx := w.t.Context()
	for _, gvk := range []schema.GroupVersionKind{gvkControlPlane, gvkPool, gvkChartRecord} {
		for _, o := range w.list(gvk) {
			addHold(&o)
			if gvk == gvkChartRecord {
				o.SetFinalizers(nil)
			}
			w.must(w.Update(ctx, &o))
		}
	}
	c := w.cluster()
	m, err := ReadClassMove(c)
	w.must(err)
	m.Phase = phase
	w.must(m.Write(c))
	if phase == MoveCancelling {
		_ = unstructured.SetNestedField(c.Object, oldRel, "spec", "topology", "classRef", "name")
	}
	w.must(w.Update(ctx, c))
}

func (w *moveWorld) checkNothingHeld() {
	w.t.Helper()
	for _, gvk := range []schema.GroupVersionKind{gvkControlPlane, gvkPool, gvkChartRecord} {
		for _, o := range w.list(gvk) {
			if o.GetAnnotations()[annotationCAPIPaused] != "" || o.GetAnnotations()[annotationHeld] != "" {
				w.t.Errorf("%s %s is still held", o.GetKind(), o.GetName())
			}
		}
	}
	if clusterPaused(w.cluster()) {
		w.t.Error("the cluster is still paused")
	}
}

func TestClassMoveCancelled(t *testing.T) {
	w := newMoveWorld(t)
	w.setPhase(MoveCancelling)
	w.must(w.reconcile())
	w.checkNothingHeld()
	c := w.cluster()
	if _, moving := c.GetAnnotations()[AnnotationClassMove]; moving || c.GetLabels()[LabelAddonSet] != oldRel {
		t.Errorf("after the cancel: %v %v", c.GetAnnotations(), c.GetLabels())
	}
	w.play()
	if len(w.uninstalled) > 0 || len(w.replacedParts) > 0 {
		t.Errorf("a cancelled move uninstalled %v and replaced %v", w.uninstalled, w.replacedParts)
	}
}

// A cluster deleted while it moves must not stay: Cluster API deletes nothing
// that is paused.
func TestClassMoveDeletedCluster(t *testing.T) {
	for _, phase := range []ClassMovePhase{MovePreparing, MoveUpdatingAddons} {
		w := newMoveWorld(t)
		w.setPhase(phase)
		c := w.cluster()
		c.SetFinalizers([]string{"cluster.cluster.x-k8s.io"})
		w.must(w.Update(t.Context(), c))
		w.must(w.Delete(t.Context(), c))
		w.must(w.reconcile())
		w.checkNothingHeld()
	}
}

// A part someone else paused keeps its pause.
func TestClassMoveKeepsOthersPause(t *testing.T) {
	w := newMoveWorld(t)
	p := w.list(gvkPool)[0]
	p.SetAnnotations(map[string]string{annotationCAPIPaused: ""})
	w.must(w.Update(t.Context(), &p))
	if w.run(12) {
		t.Fatal("the move ended although a pool is paused")
	}
	if c := w.condition(); c == nil || !strings.Contains(c.Message, p.GetName()+" (paused by annotation") {
		t.Errorf("condition %v does not say that the pool is paused", c)
	}
}
