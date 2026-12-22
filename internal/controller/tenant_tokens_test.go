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
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

const rotUser = "kurnik-x7k2p-team-a@pve"

func rotSecret(comp, name string, created time.Time) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: TenantNamespace("team-a"), Name: SecretName(comp),
			Labels:      map[string]string{LabelTenant: "team-a"},
			Annotations: map[string]string{AnnotationTokenCreationTime: created.UTC().Format(time.RFC3339)}},
		Data: map[string][]byte{"url": []byte("https://pve.example.com:8006"), "token": []byte(rotUser + "!" + name),
			"secret": []byte("s-" + name), "insecure": []byte("false")},
	}
}

// copyFor writes the CSI controller's copy and Deployment of cluster web
// as the cluster controller does for the given token Secret; rolled tells
// whether the Deployment finished its rollout.
func copyFor(t *testing.T, ctx context.Context, cl client.Client, tok *corev1.Secret, rolled bool) {
	t.Helper()
	ns := TenantNamespace("team-a")
	conf, err := cloudConfig("csi", tok, "main", 104990)
	if err != nil {
		t.Fatal(err)
	}
	cp := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-proxmox-csi"}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "web-proxmox-csi"}}
	_ = cl.Delete(ctx, cp)
	_ = cl.Delete(ctx, dep)
	cp.Data = map[string][]byte{"config.yaml": conf}
	dep.Generation = 3
	dep.Spec.Replicas = ptr.To[int32](1)
	dep.Spec.Template.Annotations = map[string]string{"kurnik.run/config-hash": hash(conf)}
	dep.Status = appsv1.DeploymentStatus{ObservedGeneration: 3, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	if !rolled {
		dep.Status = appsv1.DeploymentStatus{ObservedGeneration: 3, Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}
	}
	if err := cl.Create(ctx, cp); err != nil {
		t.Fatal(err)
	}
	if err := cl.Create(ctx, dep); err != nil {
		t.Fatal(err)
	}
}

// One rotation of the CSI token, step by step: it starts at nine tenths of
// tokenMaxAgeDays, the new token is written with the old one named as
// previous, the old one stays while the cluster's CSI controller runs with
// it, and goes once the controller has restarted with the new one.
func TestTokenRotation(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"},
		Spec: kurnikv1.TenantSpec{TokenMaxAgeDays: 30}}
	web := usageCluster("web", nil)
	capmox := rotSecret("capmox", "capmox", t0.Add(5*24*time.Hour))
	csi := rotSecret("csi", "csi", t0)
	ccm := rotSecret("ccm", "ccm-3", t0.Add(10*24*time.Hour))
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tenant, &web, capmox, csi, ccm).Build()
	copyFor(t, ctx, cl, csi, true)
	r := &TenantReconciler{Client: cl}
	env := &kurnikv1.ProxmoxEnvironment{Spec: kurnikv1.ProxmoxEnvironmentSpec{
		Endpoint: kurnikv1.Endpoint{URLs: []string{"https://pve.example.com:8006"}}}}

	// Day 26: before 27 (nine tenths of 30), nothing rotates.
	expectSteady(t, ctx, r, tenant, t0.Add(26*24*time.Hour))

	// Day 27: csi rotates; capmox and ccm, five and ten days younger, do not.
	now := t0.Add(27 * 24 * time.Hour)
	states, err := r.readTokens(ctx, tenant, ns, now)
	if err != nil {
		t.Fatal(err)
	}
	want := tokenWants(states)
	if want["capmox"].Rotate || !want["csi"].Rotate || want["ccm"].Rotate {
		t.Fatalf("day 27 wants %+v", want)
	}
	// What EnsureTenant returns for it.
	pst := &proxmox.TenantState{
		NewTokens: map[string]proxmox.Token{"csi": {ID: rotUser + "!csi-2", Name: "csi-2", Secret: "s-csi-2"}},
		Tokens:    map[string][]string{"capmox": {"capmox"}, "csi": {"csi-2", "csi"}, "ccm": {"ccm-3"}},
	}
	status, next, err := r.writeTokens(ctx, tenant, ns, env, states, pst, now)
	if err != nil {
		t.Fatal(err)
	}
	if next != tokenRotationPoll {
		t.Errorf("next look in %v during a rotation", next)
	}
	var s corev1.Secret
	if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "proxmox-csi"}, &s); err != nil {
		t.Fatal(err)
	}
	if string(s.Data["token"]) != rotUser+"!csi-2" || string(s.Data["secret"]) != "s-csi-2" ||
		s.Annotations[AnnotationPreviousToken] != "csi" || !tokenCreated(&s).Equal(now) {
		t.Errorf("csi Secret after the switch: data %s, annotations %v", s.Data, s.Annotations)
	}
	if status[1].Component != "csi" || status[1].ID != rotUser+"!csi-2" || status[1].Previous != "csi" {
		t.Errorf("status = %+v", status)
	}
	tokensCondition(tenant, states, status, now)
	if c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionTokensRotated); c == nil || c.Reason != "Rotating" {
		t.Errorf("condition when the rotation starts = %+v", c)
	}

	later := now.Add(20 * time.Minute)
	states = waitForConsumers(t, ctx, r, cl, tenant, &s, now, later, status)

	// Rolled out: the old token can go.
	if st := states["csi"]; st.want.Previous != "" || st.want.Rotate || st.want.Current != "csi-2" {
		t.Errorf("rolled out: %+v %q", st.want, st.waiting)
	}
	pst = &proxmox.TenantState{Tokens: map[string][]string{"capmox": {"capmox"}, "csi": {"csi-2"}, "ccm": {"ccm-3"}}}
	status, next, err = r.writeTokens(ctx, tenant, ns, env, states, pst, later)
	if err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: "proxmox-csi"}, &s)
	if _, ok := s.Annotations[AnnotationPreviousToken]; ok || status[1].Previous != "" {
		t.Errorf("previous token still named: %v %+v", s.Annotations, status[1])
	}
	// capmox is due on day 32, ccm on day 37: the periodic look comes first.
	if next != 10*time.Minute {
		t.Errorf("next look in %v after the rotation", next)
	}
	tokensCondition(tenant, states, status, later)
	if c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionTokensRotated); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("condition after the rotation = %+v", c)
	}
}

// expectSteady checks that nothing rotates at the given time.
func expectSteady(t *testing.T, ctx context.Context, r *TenantReconciler, tenant *kurnikv1.Tenant, at time.Time) {
	t.Helper()
	states, err := r.readTokens(ctx, tenant, TenantNamespace("team-a"), at)
	if err != nil {
		t.Fatal(err)
	}
	for comp, st := range states {
		if st.want.Rotate || st.want.Previous != "" {
			t.Errorf("%s: %+v", comp, st.want)
		}
	}
	if got := states["ccm"].want.Current; got != "ccm-3" {
		t.Errorf("ccm current = %q", got)
	}
}

// waitForConsumers walks the CSI token's switch from the grace time to a
// finished rollout and returns the states read at the end.
func waitForConsumers(t *testing.T, ctx context.Context, r *TenantReconciler, cl client.Client, tenant *kurnikv1.Tenant,
	s *corev1.Secret, now, later time.Time, status []kurnikv1.TenantToken) map[string]*tokenState {
	t.Helper()
	ns := TenantNamespace("team-a")
	expectKept := func(label string, at time.Time, why string) map[string]*tokenState {
		states, err := r.readTokens(ctx, tenant, ns, at)
		if err != nil {
			t.Fatal(err)
		}
		if st := states["csi"]; st.want.Previous != "csi" || st.want.Rotate || !strings.Contains(st.waiting, why) {
			t.Errorf("%s: %+v %q", label, st.want, st.waiting)
		}
		return states
	}
	// Five minutes later: the grace time keeps the old token.
	expectKept("in the grace time", now.Add(5*time.Minute), "longer")
	// Twenty minutes later the copy still has the old token: kept.
	states := expectKept("stale copy", later, "cluster web")
	tokensCondition(tenant, states, status, later)
	if c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionTokensRotated); c == nil || c.Reason != "Rotating" {
		t.Errorf("condition = %+v", c)
	}
	// The copy has the new token, the Deployment is still rolling out.
	copyFor(t, ctx, cl, s, false)
	expectKept("rolling out", later, "not restarted")
	copyFor(t, ctx, cl, s, true)
	states, err := r.readTokens(ctx, tenant, ns, later)
	if err != nil {
		t.Fatal(err)
	}
	return states
}

// CAPMOX reads its Secret on every reconcile: past the grace time nothing
// else is waited for.
func TestCAPMOXPreviousTokenAfterGrace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s := rotSecret("capmox", "capmox-2", now)
	s.Annotations[AnnotationPreviousToken] = "capmox"
	web := usageCluster("web", nil)
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(s, &web).Build()
	r := &TenantReconciler{Client: cl}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}
	states, err := r.readTokens(ctx, tenant, TenantNamespace("team-a"), now.Add(tokenSwitchGrace-time.Second))
	if err != nil || states["capmox"].want.Previous != "capmox" {
		t.Fatalf("inside the grace time: %+v, %v", states["capmox"].want, err)
	}
	states, _ = r.readTokens(ctx, tenant, TenantNamespace("team-a"), now.Add(tokenSwitchGrace))
	if states["capmox"].want.Previous != "" {
		t.Errorf("after the grace time: %+v", states["capmox"].want)
	}
	// A lost Secret: nothing held, a new token is made.
	if st := states["csi"]; st.secret != nil || st.want != (proxmox.TokenWant{}) {
		t.Errorf("csi without a Secret: %+v", st.want)
	}
}

// A rotation that keeps waiting is reported once the old token is older
// than tokenMaxAgeDays.
func TestTokenTooOld(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tenant := &kurnikv1.Tenant{Spec: kurnikv1.TenantSpec{TokenMaxAgeDays: 30}}
	states := map[string]*tokenState{"csi": {waiting: "cluster web: ..."}}
	tokens := []kurnikv1.TenantToken{{Component: "csi", ID: rotUser + "!csi-2", CreationTime: metav1.NewTime(t0), Previous: "csi"}}
	tokensCondition(tenant, states, tokens, t0.Add(2*24*time.Hour))
	if c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionTokensRotated); c.Reason != "Rotating" {
		t.Errorf("day 2: %+v", c)
	}
	tokensCondition(tenant, states, tokens, t0.Add(4*24*time.Hour))
	if c := meta.FindStatusCondition(tenant.Status.Conditions, ConditionTokensRotated); c.Reason != "TokenTooOld" ||
		!strings.Contains(c.Message, "cluster web") {
		t.Errorf("day 4: %+v", c)
	}
}

// A Secret without the annotation counts from its own creation, so tenants
// made before rotation existed are rotated too.
func TestTokenCreatedFallback(t *testing.T) {
	ts := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: ts}}
	if !tokenCreated(s).Equal(ts.Time) {
		t.Errorf("tokenCreated = %v", tokenCreated(s))
	}
	if got := rotateAt(ts.Time, tokenMaxAge(&kurnikv1.Tenant{})); !got.Equal(ts.Add(81 * 24 * time.Hour)) {
		t.Errorf("default rotation at %v, want day 81 of 90", got)
	}
}

// A new CSI or cloud controller token wakes every cluster of the tenant;
// the CAPMOX token and other Secrets do not.
func TestTokenSecretWakesClusters(t *testing.T) {
	ctx := context.Background()
	web, db := usageCluster("web", nil), usageCluster("db", nil)
	other := usageCluster("api", nil)
	other.SetNamespace(TenantNamespace("team-b"))
	other.SetLabels(map[string]string{LabelTenant: "team-b"})
	web.SetLabels(map[string]string{LabelTenant: "team-a"})
	db.SetLabels(map[string]string{LabelTenant: "team-a"})
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(&web, &db, &other).Build()
	r := &ClusterControllersReconciler{Client: cl}
	if got := r.secretToClusters(ctx, rotSecret("csi", "csi-2", time.Now())); len(got) != 2 {
		t.Errorf("csi token woke %v", got)
	}
	if got := r.secretToClusters(ctx, rotSecret("capmox", "capmox-2", time.Now())); len(got) != 0 {
		t.Errorf("capmox token woke %v", got)
	}
	foreign := rotSecret("csi", "csi-2", time.Now())
	foreign.Labels[LabelTenant] = "team-b"
	if got := r.secretToClusters(ctx, foreign); len(got) != 0 {
		t.Errorf("a Secret labelled for another tenant woke %v", got)
	}
}

// A changed endpoint reaches the token Secrets without a new token.
func TestEndpointReachesTokenSecrets(t *testing.T) {
	ctx := context.Background()
	ns := TenantNamespace("team-a")
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}, Spec: kurnikv1.TenantSpec{TokenMaxAgeDays: 30}}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tenant,
		rotSecret("capmox", "capmox", now), rotSecret("csi", "csi", now), rotSecret("ccm", "ccm", now)).Build()
	r := &TenantReconciler{Client: cl}
	pst := &proxmox.TenantState{Tokens: map[string][]string{"capmox": {"capmox"}, "csi": {"csi"}, "ccm": {"ccm"}}}
	for _, c := range []struct {
		name          string
		ep            kurnikv1.Endpoint
		url, insecure string
	}{
		{"no check", kurnikv1.Endpoint{URLs: []string{"https://pve.example.com:8006/"}, InsecureSkipVerify: true},
			"https://pve.example.com:8006", "true"},
		{"a CA wins", kurnikv1.Endpoint{URLs: []string{"https://pve2.example.com:8006"}, InsecureSkipVerify: true, CABundle: "PEM"},
			"https://pve2.example.com:8006", "false"},
		{"system roots", kurnikv1.Endpoint{URLs: []string{"https://pve2.example.com:8006"}},
			"https://pve2.example.com:8006", "false"},
	} {
		states, err := r.readTokens(ctx, tenant, ns, now)
		if err != nil {
			t.Fatal(err)
		}
		env := &kurnikv1.ProxmoxEnvironment{Spec: kurnikv1.ProxmoxEnvironmentSpec{Endpoint: c.ep}}
		if _, _, err := r.writeTokens(ctx, tenant, ns, env, states, pst, now); err != nil {
			t.Fatal(err)
		}
		for _, comp := range proxmox.Components {
			var s corev1.Secret
			if err := cl.Get(ctx, client.ObjectKey{Namespace: ns, Name: SecretName(comp)}, &s); err != nil {
				t.Fatal(err)
			}
			_, hasCA := s.Data["root_ca"]
			if string(s.Data["url"]) != c.url || string(s.Data["insecure"]) != c.insecure || string(s.Data["root_ca"]) != c.ep.CABundle ||
				hasCA != (c.ep.CABundle != "") || string(s.Data["token"]) != rotUser+"!"+comp || string(s.Data["secret"]) != "s-"+comp {
				t.Errorf("%s: %s Secret = %s", c.name, comp, s.Data)
			}
		}
	}
}
