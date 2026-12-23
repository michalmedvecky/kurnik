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
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// restoreWorld is a management cluster with the cluster web of three
// control-plane nodes, in which the test plays Cluster API and the cluster.
type restoreWorld struct {
	*backupFixture
	r        *EtcdRestoreReconciler
	rec      *record.FakeRecorder
	snapshot string
	// apiUp is whether the cluster's API answers, nodes what it has.
	apiUp      bool
	keepsNodes bool
	nodes      []etcdsnapshot.Node
	volumes    []string
	disks      []string
}

func newRestoreWorld(t *testing.T) *restoreWorld {
	t.Helper()
	w := &restoreWorld{backupFixture: newBackupFixture(t, "web"), rec: record.NewFakeRecorder(100), apiUp: true}
	w.now = time.Now().Add(-10 * time.Hour)
	c := w.get()
	c.SetCreationTimestamp(metav1.NewTime(w.now.Add(-time.Hour)))
	ns := c.GetNamespace()
	conds := []metav1.Condition{{Type: "ControlPlaneInitialized", Status: metav1.ConditionTrue, Reason: "Initialized"}}
	if err := setClusterConditions(c, conds); err != nil {
		t.Fatal(err)
	}
	w.do(w.cl.Status().Update(t.Context(), c))
	w.do(w.cl.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{LabelTenant: "team-a"}}}))
	w.do(w.cl.Create(t.Context(), &kurnikv1.ProxmoxEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "env"}}))
	tenant := &kurnikv1.Tenant{}
	w.do(w.cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, tenant))
	tenant.Spec.EnvironmentName = "env"
	w.do(w.cl.Update(t.Context(), tenant))
	w.do(w.cl.Create(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap},
		Data: map[string]string{KeyGatewayURL: "https://192.0.2.1:30443/"}}))
	w.do(w.cl.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayTLSSecret},
		Data: map[string][]byte{KeyCA: []byte("the gateway's CA\n")}}))
	w.do(w.cl.Create(t.Context(), restoreSecret(c, noRestore)))
	for _, name := range []string{"web-cp-1", "web-cp-2", "web-cp-3"} {
		w.machine(name, true)
	}
	w.machine("web-worker", false)
	kcp := w.plane()
	kcp.Object["spec"] = map[string]any{"replicas": int64(3)}
	w.do(w.cl.Update(t.Context(), kcp))
	kcp.Object["status"] = map[string]any{"version": "v1.36.7", "initialization": map[string]any{"controlPlaneInitialized": true},
		"replicas": int64(3), "upToDateReplicas": int64(3), "availableReplicas": int64(3), "observedGeneration": int64(0)}
	w.do(w.cl.Status().Update(t.Context(), kcp))

	w.round() // the first scheduled snapshot
	w.snapshot = w.names()[0]
	w.now = time.Now()
	w.db = []byte("the newer database")

	answers := func(f func()) error {
		if !w.apiUp {
			return errors.New("no answer")
		}
		f()
		return nil
	}
	w.r = &EtcdRestoreReconciler{Client: w.cl, Live: w.cl, Recorder: w.rec, Backups: w.backupFixture.r,
		Answers: func(context.Context, *rest.Config) error { return answers(func() {}) },
		Nodes: func(context.Context, *rest.Config) (n []etcdsnapshot.Node, err error) {
			return n, answers(func() { n = slices.Clone(w.nodes) })
		},
		DeleteNode: func(_ context.Context, _ *rest.Config, n etcdsnapshot.Node) error {
			if w.keepsNodes {
				return errors.New("a policy of the cluster refuses it")
			}
			w.nodes = slices.DeleteFunc(w.nodes, func(o etcdsnapshot.Node) bool { return o.Name == n.Name })
			return nil
		},
		Volumes: func(context.Context, *rest.Config, string) ([]string, error) { return slices.Clone(w.volumes), nil },
		Disks:   func(context.Context, *unstructured.Unstructured) ([]string, error) { return slices.Clone(w.disks), nil }}
	return w
}

func (w *restoreWorld) do(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *restoreWorld) get() *unstructured.Unstructured {
	w.t.Helper()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	w.do(w.cl.Get(w.t.Context(), client.ObjectKey{Namespace: TenantNamespace("team-a"), Name: "web"}, c))
	return c
}

func (w *restoreWorld) plane() *unstructured.Unstructured {
	w.t.Helper()
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(gvkControlPlane)
	w.do(w.cl.Get(w.t.Context(), client.ObjectKey{Namespace: TenantNamespace("team-a"), Name: "web"}, p))
	return p
}

// machine makes a Machine as Cluster API does, and its Node.
func (w *restoreWorld) machine(name string, controlPlane bool) {
	w.t.Helper()
	m := obj(gvkMachine, TenantNamespace("team-a"), name, map[string]string{LabelClusterName: "web"},
		map[string]any{"spec": map[string]any{"bootstrap": map[string]any{"dataSecretName": name}}})
	if controlPlane {
		m.SetLabels(map[string]string{LabelClusterName: "web", labelCAPIControlPlane: ""})
		m.SetAnnotations(map[string]string{annotationEtcdHook: ""})
	}
	m.SetFinalizers([]string{"machine.cluster.x-k8s.io"})
	w.do(w.cl.Create(w.t.Context(), m))
	n := etcdsnapshot.Node{Name: name}
	n.Annotations.Cluster, n.Annotations.Namespace, n.Annotations.Machine = "web", TenantNamespace("team-a"), name
	w.nodes = append(w.nodes, n)
}

func (w *restoreWorld) names() (names []string) {
	w.t.Helper()
	var l kurnikv1.EtcdSnapshotList
	w.do(w.cl.List(w.t.Context(), &l))
	for _, s := range l.Items {
		names = append(names, s.Name)
	}
	return names
}

// ask starts a restore as the webhook does.
func (w *restoreWorld) ask(snapshot string) {
	w.t.Helper()
	c := w.get()
	ann := c.GetAnnotations()
	ann[AnnotationRestoreSnapshot] = snapshot
	c.SetAnnotations(ann)
	now := metav1.Now()
	w.do(EtcdRestore{Snapshot: snapshot, Time: metav1.NewTime(backupStart), Phase: RestoreSaving, Started: now, Since: now}.Write(c))
	w.do(w.cl.Update(w.t.Context(), c))
}

func (w *restoreWorld) step() {
	w.t.Helper()
	_, err := w.r.Reconcile(w.t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(w.get())})
	w.do(err)
}

// until reconciles until the phase is reached; "" is the end.
func (w *restoreWorld) until(phase EtcdRestorePhase) {
	w.t.Helper()
	for range 10 {
		if w.phase() == phase {
			return
		}
		w.step()
	}
	w.t.Fatalf("phase %q after 10 rounds, want %q; %+v", w.phase(), phase, w.condition())
}

// state changes the restore under way.
func (w *restoreWorld) state(change func(*EtcdRestore)) {
	w.t.Helper()
	c := w.get()
	m, err := ReadEtcdRestore(c)
	w.do(err)
	change(m)
	w.do(m.Write(c))
	w.do(w.cl.Update(w.t.Context(), c))
}

func (w *restoreWorld) phase() EtcdRestorePhase {
	w.t.Helper()
	m, err := ReadEtcdRestore(w.get())
	w.do(err)
	if m == nil {
		return ""
	}
	return m.Phase
}

func (w *restoreWorld) condition() metav1.Condition {
	w.t.Helper()
	if c := meta.FindStatusCondition(clusterConditions(w.get()), ConditionEtcdRestore); c != nil {
		return *c
	}
	return metav1.Condition{}
}

func (w *restoreWorld) script() string {
	w.t.Helper()
	s := restoreSecret(w.get(), "")
	w.do(w.cl.Get(w.t.Context(), client.ObjectKeyFromObject(s), s))
	return string(s.Data[keyRestoreScript])
}

func (w *restoreWorld) controlPlane() []*unstructured.Unstructured {
	w.t.Helper()
	m, err := w.r.controlPlaneMachines(w.t.Context(), w.get())
	w.do(err)
	return m
}

func (w *restoreWorld) download() *corev1.Secret {
	w.t.Helper()
	s := downloadSecret(w.get())
	err := w.cl.Get(w.t.Context(), client.ObjectKeyFromObject(s), s)
	if apierrors.IsNotFound(err) {
		return nil
	}
	w.do(err)
	return s
}

func (w *restoreWorld) prepared() (keys []string) {
	for k := range w.store.objects {
		if strings.HasPrefix(k, "etcd-restore/") {
			keys = append(keys, k)
		}
	}
	return keys
}

func TestRestore(t *testing.T) {
	w := newRestoreWorld(t)
	w.ask(w.snapshot)

	// The present state is saved first.
	w.step()
	if c := w.condition(); w.phase() != RestoreSaving || c.Status != metav1.ConditionUnknown || !strings.Contains(c.Message, "present state") {
		t.Fatalf("phase %s, condition %+v", w.phase(), c)
	}
	w.round()
	saved := slices.DeleteFunc(w.names(), func(n string) bool { return n == w.snapshot })
	if len(saved) != 1 {
		t.Fatalf("snapshots before the restore: %v", saved)
	}

	w.laidOut()
	w.oldGone()
	w.begunAnew()
	w.nodesCleaned()
	w.reported(saved[0])
}

// laidOut checks that the snapshot waits for the node, encrypted.
func (w *restoreWorld) laidOut() {
	t := w.t
	t.Helper()
	w.until(RestoreRemoving)
	script, download := w.script(), w.download()
	if left := regexp.MustCompile(`@[A-Z0-9]+@`).FindAllString(script, -1); len(left) > 0 {
		t.Errorf("not filled in: %v", left)
	}
	for _, want := range []string{`url = "https://192.0.2.1:30443/etcd-restore/v1/snapshot"`, "the gateway's CA\nPEM", w.snapshot} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	_, token, _ := strings.Cut(script, "Bearer ")
	token, _, _ = strings.Cut(token, `"`)
	if download == nil || string(download.Data[monitoring.KeySHA256]) != monitoring.Sum(token) || download.Labels[monitoring.LabelDownload] != valueTrue {
		t.Fatalf("the gateway's side %+v", download)
	}
	object := strings.TrimSuffix(strings.TrimPrefix(string(download.Data[monitoring.KeyURL]), "https://store.example.com/"), "?signed")
	stored := w.store.objects[object]
	if len(w.prepared()) != 1 || len(stored) == 0 || bytes.Contains(stored, []byte("database")) {
		t.Errorf("prepared %v, %d bytes at %s", w.prepared(), len(stored), object)
	}
	if got, log := runScript(t, script, stored, "init"); got != "the database" {
		t.Errorf("the node's etcd holds %q\n%s", got, log)
	}

}

// oldGone checks that all of the old control plane goes before the new one
// starts.
func (w *restoreWorld) oldGone() {
	t := w.t
	t.Helper()
	w.step()
	if _, held := w.plane().GetAnnotations()[annotationCAPIPaused]; !held {
		t.Error("the control plane is not held while its machines go")
	}
	for _, m := range w.controlPlane() {
		ann := m.GetAnnotations()
		if _, hook := ann[annotationEtcdHook]; hook || m.GetDeletionTimestamp() == nil || ann[annotationNoDrain] == "" || ann[annotationAllowDelete] != valueTrue {
			t.Errorf("machine %s: %v, deleted %v", m.GetName(), ann, m.GetDeletionTimestamp())
		}
	}
	w.apiUp = false
	w.gone("web-cp-1", "web-cp-2")
	w.step()
	if !initialised(w.get()) || w.phase() != RestoreRemoving || !strings.Contains(w.condition().Message, "web-cp-3") {
		t.Fatalf("went on with a machine left: %s %+v", w.phase(), w.condition())
	}
	w.gone("web-cp-3")
	w.until(RestoreStarting)

}

// begunAnew checks that Cluster API runs kubeadm init, also when a controller
// writes the old status back.
func (w *restoreWorld) begunAnew() {
	t := w.t
	t.Helper()
	w.step()
	conds := clusterConditions(w.get())
	if initialised(w.plane()) || initialised(w.get()) || meta.IsStatusConditionTrue(conds, "ControlPlaneInitialized") {
		t.Error("still initialised")
	}
	if _, held := w.plane().GetAnnotations()[annotationCAPIPaused]; held {
		t.Error("the control plane is still held")
	}
	w.initialise()
	w.step()
	if initialised(w.plane()) || initialised(w.get()) {
		t.Error("initialised again before the first node")
	}
	if w.script() == noRestore {
		t.Error("the script is gone too early")
	}
	w.round()
	if len(w.names()) != 2 {
		t.Errorf("a snapshot was taken in the middle: %v", w.names())
	}
	w.machine("web-cp-4", true)
	w.step()
	if w.phase() != RestoreStarting || !strings.Contains(w.condition().Message, "waiting for the cluster's API") {
		t.Errorf("phase %s, %+v", w.phase(), w.condition())
	}

}

// nodesCleaned checks that lost nodes go as the API answers, and others stay.
func (w *restoreWorld) nodesCleaned() {
	t := w.t
	t.Helper()
	w.apiUp = true
	foreign, own := etcdsnapshot.Node{Name: "foreign"}, etcdsnapshot.Node{Name: "by-hand"}
	foreign.Annotations.Cluster, foreign.Annotations.Namespace, foreign.Annotations.Machine = "web", "tenant-other", "x"
	w.nodes = append(w.nodes, foreign, own)
	applied := appliedRecord(w.get())
	w.do(w.cl.Create(t.Context(), applied))
	w.until(RestoreCompleting)
	w.step() // which closes the download
	left := make([]string, 0, len(w.nodes))
	for _, n := range w.nodes {
		left = append(left, n.Name)
	}
	if strings.Join(left, " ") != "web-worker web-cp-4 foreign by-hand" {
		t.Errorf("nodes left: %v", left)
	}
	if w.script() != noRestore || w.download() != nil || len(w.prepared()) != 0 {
		t.Errorf("the download is still open: %v %v", w.download(), w.prepared())
	}
	// The owners' rights went back in time too.
	if err := w.cl.Get(t.Context(), client.ObjectKeyFromObject(applied), applied); !apierrors.IsNotFound(err) {
		t.Errorf("Cluster API will not apply the rights again: %v", err)
	}

}

// reported checks the end: the rest of the control plane, and the volumes.
func (w *restoreWorld) reported(saved string) {
	t := w.t
	t.Helper()
	w.initialise()
	p := w.plane()
	_ = unstructured.SetNestedField(p.Object, int64(1), "status", "availableReplicas")
	w.do(w.cl.Status().Update(t.Context(), p))
	w.step()
	if !strings.Contains(w.condition().Message, "1 of 3 control-plane nodes") {
		t.Errorf("condition %+v", w.condition())
	}
	_ = unstructured.SetNestedField(p.Object, int64(3), "status", "availableReplicas")
	w.do(w.cl.Status().Update(t.Context(), p))
	w.volumes = []string{"region/n1/s/vm-1-kept", "region/n1/s/vm-1-lost"}
	w.disks = []string{"n1/s/vm-1-kept", "n1/s/vm-1-young"}
	w.until("")
	c := w.condition()
	if c.Status != metav1.ConditionTrue || c.Reason != ReasonRestored {
		t.Errorf("condition %+v", c)
	}
	for _, want := range []string{"2026-12-21 18:00 UTC", saved, "deletes only with the cluster: n1/s/vm-1-young.", "do not start: n1/s/vm-1-lost."} {
		if !strings.Contains(c.Message, want) {
			t.Errorf("the report lacks %q: %s", want, c.Message)
		}
	}
}

// gone finishes the deletion of machines, as Cluster API does.
func (w *restoreWorld) gone(names ...string) {
	w.t.Helper()
	for _, m := range w.controlPlane() {
		if slices.Contains(names, m.GetName()) {
			m.SetFinalizers(nil)
			w.do(w.cl.Update(w.t.Context(), m))
		}
	}
}

func (w *restoreWorld) initialise() {
	w.t.Helper()
	for _, o := range []*unstructured.Unstructured{w.plane(), w.get()} {
		_ = unstructured.SetNestedField(o.Object, true, "status", "initialization", "controlPlaneInitialized")
		w.do(w.cl.Status().Update(w.t.Context(), o))
	}
}

// A cluster whose etcd is dead is restored without the snapshot of its
// present state.
func TestRestoreWithoutPresentState(t *testing.T) {
	w := newRestoreWorld(t)
	w.takeErr, w.apiUp = errors.New("etcd is dead"), false
	probePause = 0
	t.Cleanup(func() { probePause = 5 * time.Second })
	w.ask(w.snapshot)
	w.step()
	if w.phase() != RestoreSaving {
		t.Fatalf("phase %s before the snapshot was tried", w.phase())
	}
	w.round()
	w.until(RestoreRemoving)
}

// While the snapshot of a slow cluster waits, only a cluster that is silent
// when it is asked is restored without it.
func TestRestoreWaitsForSlowCopy(t *testing.T) {
	probePause = 0
	t.Cleanup(func() { probePause = 5 * time.Second })
	for _, tc := range []struct {
		waited time.Duration
		up     bool
		want   EtcdRestorePhase
	}{
		{askAfter - time.Second, false, RestoreSaving},
		{askAfter, true, RestoreSaving},
		{askAfter, false, RestorePreparing},
		{askAfter + askFor, false, RestoreSaving},
		{saveFor, false, RestorePreparing},
		{saveFor, true, ""},
	} {
		w := newRestoreWorld(t)
		w.apiUp = tc.up
		w.ask(w.snapshot)
		w.step()
		w.state(func(m *EtcdRestore) { m.Since = metav1.NewTime(time.Now().Add(-tc.waited)) })
		w.step()
		if got := w.phase(); got != tc.want {
			t.Errorf("after %s, up %v: phase %q, want %q", tc.waited, tc.up, got, tc.want)
		}
	}
}

// One whose etcd lives is not, unless its owner has agreed to that.
func TestRestoreNeedsItsCopy(t *testing.T) {
	w := newRestoreWorld(t)
	w.takeErr = errStore
	w.ask(w.snapshot)
	w.round()
	w.until("")
	if c := w.condition(); c.Reason != ReasonNotRestored || !strings.Contains(c.Message, "no snapshot of its present state could be stored") {
		t.Errorf("condition %+v", c)
	}
	if n := len(w.controlPlane()); n != 3 {
		t.Errorf("%d control-plane machines", n)
	}

	w.ask(w.snapshot)
	w.state(func(m *EtcdRestore) { m.WithoutCopy = true })
	w.step()
	if w.phase() != RestorePreparing {
		t.Errorf("phase %s although the owner wants no copy", w.phase())
	}
}

// When the new control plane is lost, the restore begins again. Then nothing
// calls it off, because there is no cluster to go back to.
func TestRestoreAgain(t *testing.T) {
	w := newRestoreWorld(t)
	w.keepsNodes = true // which must hold up nothing
	w.ask(w.snapshot)
	w.round()
	w.until(RestoreRemoving)
	w.step()
	w.gone("web-cp-1", "web-cp-2", "web-cp-3")
	w.until(RestoreStarting)
	w.machine("web-cp-4", true)
	p := w.plane()
	_ = unstructured.SetNestedField(p.Object, int64(1), "status", "availableReplicas")
	w.do(w.cl.Status().Update(t.Context(), p))
	w.until(RestoreCompleting)
	w.state(func(m *EtcdRestore) { m.Since = metav1.NewTime(time.Now().Add(-time.Hour)) })
	w.step()
	if msg := w.condition().Message; !strings.Contains(msg, "restore the snapshot again") {
		t.Errorf("no way on: %s", msg)
	}

	w.state(func(m *EtcdRestore) { m.Phase, m.Again = RestorePreparing, true })
	objects := maps.Clone(w.store.objects)
	clear(w.store.objects)
	w.step()
	if msg := w.condition().Message; w.phase() != RestorePreparing || !strings.Contains(msg, "has no snapshot") || !strings.Contains(msg, "another snapshot") {
		t.Errorf("phase %s: %s", w.phase(), msg)
	}
	maps.Copy(w.store.objects, objects)
	w.until(RestoreRemoving)
	if w.script() == noRestore || w.download() == nil {
		t.Error("the snapshot is not laid out again")
	}
	w.step()
	w.gone("web-cp-4")
	w.until(RestoreStarting)
	w.machine("web-cp-5", true)
	w.until(RestoreCompleting)
	p = w.plane()
	_ = unstructured.SetNestedField(p.Object, int64(3), "status", "availableReplicas")
	w.do(w.cl.Status().Update(t.Context(), p))
	w.initialise()
	w.until("")
	if c := w.condition(); c.Reason != ReasonRestored || !strings.Contains(c.Message, "could not be deleted") ||
		!strings.Contains(c.Message, "before the restore is in the snapshot") {
		t.Errorf("condition %+v", c)
	}
}

// stopsBeforeCompleting fails the write that ends the phase before.
type stopsBeforeCompleting struct{ client.Client }

func (s stopsBeforeCompleting) Update(ctx context.Context, o client.Object, opts ...client.UpdateOption) error {
	if strings.Contains(o.GetAnnotations()[AnnotationEtcdRestore], string(RestoreCompleting)) {
		return errors.New("the operator is stopped here")
	}
	return s.Client.Update(ctx, o, opts...)
}

// When the first node is lost just as its API has answered, and the operator
// has not written that down, the next one must not begin an empty cluster.
func TestRestoreKeepsItsScriptUntilThePhaseIsWritten(t *testing.T) {
	w := newRestoreWorld(t)
	w.ask(w.snapshot)
	w.round()
	w.until(RestoreRemoving)
	w.step()
	w.gone("web-cp-1", "web-cp-2", "web-cp-3")
	w.until(RestoreStarting)
	w.machine("web-cp-4", true)
	w.r.Client = stopsBeforeCompleting{w.cl}
	for range 3 {
		_, _ = w.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(w.get())})
	}
	if w.phase() != RestoreStarting || w.script() == noRestore || w.download() == nil || len(w.prepared()) != 1 {
		t.Errorf("phase %s, download %v, script %.40q", w.phase(), w.download(), w.script())
	}
}

// A restore that took the place of one that had brought the API back, and
// cannot be prepared, leaves the field to that one.
func TestRestoreFallsBackToTheReplacedOne(t *testing.T) {
	w := newRestoreWorld(t)
	w.ask(w.snapshot)
	w.state(func(m *EtcdRestore) {
		first := *m
		first.Phase = RestoreCompleting
		*m = EtcdRestore{Snapshot: "nope", Phase: RestorePreparing, Started: m.Started, Since: m.Since, Again: true, Replaced: &first}
	})
	w.step()
	m, err := ReadEtcdRestore(w.get())
	w.do(err)
	if m == nil || m.Phase != RestoreCompleting || m.Snapshot != w.snapshot {
		t.Errorf("restore %+v", m)
	}
}

// The gateway's address of the snapshot does not expire while a node is
// waited for.
func TestRestoreSignsAgain(t *testing.T) {
	w := newRestoreWorld(t)
	w.ask(w.snapshot)
	w.round()
	w.until(RestoreRemoving)
	d := w.download()
	// The store has got a certificate of the site's own CA since.
	var settings corev1.Secret
	w.do(w.cl.Get(t.Context(), client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, &settings))
	settings.Data = map[string][]byte{KeyStoreCA: []byte("PEM")}
	w.do(w.cl.Update(t.Context(), &settings))
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{{time.Hour, "old"}, {5 * 24 * time.Hour, "https://"}} {
		d.Annotations = map[string]string{annotationSigned: time.Now().Add(-tc.age).UTC().Format(time.RFC3339)}
		d.Data[monitoring.KeyURL] = []byte("old")
		w.do(w.cl.Update(t.Context(), d))
		w.do(w.r.signAgain(t.Context(), w.get()))
		if d = w.download(); !strings.HasPrefix(string(d.Data[monitoring.KeyURL]), tc.want) {
			t.Errorf("after %s: %s", tc.age, d.Data[monitoring.KeyURL])
		}
	}
	if string(d.Data[monitoring.KeyCA]) != "PEM" {
		t.Errorf("the gateway does not know the store's CA: %q", d.Data[monitoring.KeyCA])
	}
}

// Every restore goes on above all revisions there were.
func TestRevisionAt(t *testing.T) {
	first := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if a, b := revisionAt(first), revisionAt(first.Add(10*time.Minute)); a < 1e15 || b-a < 1e8 || b > 1<<53 {
		t.Errorf("%d, then %d", a, b)
	}
}

func TestListedHasNoControlCharacters(t *testing.T) {
	if got := listed([]string{"a\x1b[2Jb\nc"}); got != "a?[2Jb?c" {
		t.Errorf("%q", got)
	}
}

// Whatever is wrong with the snapshot shows before the cluster is touched.
func TestRestoreCalledOff(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		break_     func(w *restoreWorld)
	}{
		{"cancelled by the owner", "it was cancelled", func(w *restoreWorld) {
			c := w.get()
			ann := c.GetAnnotations()
			delete(ann, AnnotationRestoreSnapshot)
			c.SetAnnotations(ann)
			w.do(w.cl.Update(w.t.Context(), c))
		}},
		{"the snapshot is gone", "has no snapshot", func(w *restoreWorld) { clear(w.store.objects) }},
		{"the key is lost", "key to this tenant's stored backups is missing", func(w *restoreWorld) {
			w.do(w.cl.Delete(w.t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: backupKeyPrefix + "t1"}}))
		}},
		{"no gateway", "the monitoring gateway", func(w *restoreWorld) {
			w.do(w.cl.Delete(w.t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: MonitoringNamespace, Name: GatewayEndpointConfigMap}}))
		}},
		{"the archive is damaged", "could not be prepared", func(w *restoreWorld) {
			for k, b := range w.store.objects {
				w.store.objects[k] = b[:len(b)-20]
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRestoreWorld(t)
			w.ask(w.snapshot)
			c := w.get()
			// Long enough ago that nothing is waited for or tried again.
			long := metav1.NewTime(time.Now().Add(-time.Hour))
			w.do(EtcdRestore{Snapshot: w.snapshot, Phase: RestorePreparing, Started: long, Since: long}.Write(c))
			w.do(w.cl.Update(t.Context(), c))
			tc.break_(w)
			w.until("")
			if c := w.condition(); c.Reason != ReasonNotRestored || !strings.Contains(c.Message, tc.want) || !strings.Contains(c.Message, "is as it was") {
				t.Errorf("condition %+v", c)
			}
			if n := len(w.controlPlane()); n != 3 || w.script() != noRestore || w.download() != nil || len(w.prepared()) > 0 {
				t.Errorf("%d machines, script %q, download %v", n, w.script(), w.download())
			}
			for _, m := range w.controlPlane() {
				if m.GetDeletionTimestamp() != nil {
					t.Errorf("machine %s is being deleted", m.GetName())
				}
			}
		})
	}
}

// Retention leaves the snapshot alone that is being restored, and the sweep
// what a restore still needs.
func TestRestoreKeepsItsSnapshot(t *testing.T) {
	w := newRestoreWorld(t)
	w.ask(w.snapshot)
	w.round()
	w.until(RestoreRemoving)
	c := w.get()
	ann := c.GetAnnotations()
	ann[AnnotationBackupKeep] = "1"
	c.SetAnnotations(ann)
	w.do(w.cl.Update(t.Context(), c))
	owner := etcdarchive.Owner{Installation: "x7k2p", Tenant: "team-a", TenantUID: "t1", Cluster: "web", ClusterUID: "web-uid"}
	younger := etcdarchive.Snapshot{Owner: owner, Time: time.Now().UTC(), Reason: etcdarchive.ReasonScheduled, KubernetesVersion: "v1.36.7", Class: "c"}
	w.store.objects[younger.Key()] = []byte("x")
	w.round()
	if !slices.Contains(w.names(), w.snapshot) {
		t.Errorf("the snapshot under restore is deleted; left %v", w.names())
	}

	w.store.objects["etcd-restore/x7k2p/gone-uid"] = []byte("x")
	old := downloadSecret(w.get())
	old.Name, old.Labels = "etcd-restore-gone-uid", map[string]string{monitoring.LabelDownload: valueTrue}
	w.do(w.cl.Create(t.Context(), old))
	w.do(sweepDownloads(t.Context(), w.cl, w.store, "x7k2p"))
	if got := w.prepared(); len(got) != 1 || got[0] != "etcd-restore/x7k2p/web-uid" || w.download() == nil {
		t.Errorf("after the sweep: %v, %v", got, w.download())
	}
	if err := w.cl.Get(t.Context(), client.ObjectKeyFromObject(old), old); !apierrors.IsNotFound(err) {
		t.Errorf("a download without a restore is left: %v", err)
	}
}

// runScript runs the script as a node would, with programs that stand for the
// gateway, kubeadm and containerd. It returns what is in etcd's directory.
func runScript(t *testing.T, script string, download []byte, kubeadm string) (db, log string) {
	t.Helper()
	for _, need := range []string{"bash", "openssl", "gunzip", "sha256sum"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skipf("%s is not here", need)
		}
	}
	root, bin := t.TempDir(), t.TempDir()
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), mode)); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "download"), string(download), 0o600)
	write(filepath.Join(root, "etc/kubeadm.sh"), "#!/bin/bash\nbash /etc/kurnik-etcd-restore.sh\nkubeadm "+kubeadm+" --config /etc/kubeadm.yml\n", 0o700)
	write(filepath.Join(root, "var/lib/etcd/lost+found"), "", 0o600)
	write(filepath.Join(root, "var/log/x"), "", 0o600)
	path := filepath.Join(root, "etc/kurnik-etcd-restore.sh")
	write(path, script, 0o700)
	// The first download fails.
	write(filepath.Join(bin, "curl"), `#!/bin/bash
[ -e "$KURNIK_ROOT/tried" ] || { touch "$KURNIK_ROOT/tried"; echo "curl: (22) 502" >&2; exit 22; }
while [ $# -gt 0 ]; do [ "$1" = --output ] && out=$2; [ "$1" = --cacert ] && grep -q CA "$2"; shift; done
grep -q 'Authorization: Bearer ' && cp "$KURNIK_ROOT/download" "$out"`, 0o700)
	write(filepath.Join(bin, "kubeadm"), "#!/bin/bash\necho registry/pause:1\necho registry/etcd:3", 0o700)
	write(filepath.Join(bin, "ip"), "#!/bin/bash\necho '192.0.2.1 via 192.0.2.254 dev eth0 src 192.0.2.20 uid 0'", 0o700)
	write(filepath.Join(bin, "ctr"), `#!/bin/bash
case "$*" in
*"images ls"*) echo registry/etcd:3;;
*"containers rm"*) exit 1;;
*" etcdutl snapshot status "*"/snapshot.db --write-out json") echo '{"hash":7,"revision":41,"totalKey":9,"totalSize":4096}';;
*" run "*"registry/etcd:3 "*"/snapshot.db --skip-hash-check "*"=https://192.0.2.20:2380 "*)
  [[ "$*" =~ --bump-revision\ ([0-9]+)\ --mark-compacted ]] && ((BASH_REMATCH[1] > 1000000000000000)) || exit 1
  while [ $# -gt 0 ]; do [ "$1" = restore ] && db=$2; [ "$1" = --data-dir ] && dir=$2; shift; done
  mkdir -p "$dir/member" && cp "$db" "$dir/member/db";;
*) echo "ctr $*" >&2; exit 1;;
esac`, 0o700)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", path)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "KURNIK_ROOT="+root, "KURNIK_WAIT=0")
	out, err := cmd.CombinedOutput()
	details, _ := os.ReadFile(filepath.Join(root, "var/log/kurnik-etcd-restore.log"))
	log = string(out) + string(details)
	if err != nil {
		t.Fatalf("the script: %v\n%s", err, log)
	}
	b, _ := os.ReadFile(filepath.Join(root, "var/lib/etcd/member/db"))
	if _, err := os.Stat(filepath.Join(root, "var/lib/kurnik-etcd-restore")); kubeadm == "init" && !os.IsNotExist(err) {
		t.Errorf("the plain snapshot stays on the node: %v", err)
	}
	return string(b), log
}

// The nodes that join run the script too.
func TestRestoreScriptOnJoiningNode(t *testing.T) {
	if got, log := runScript(t, restoreScript, nil, "join"); got != "" || log != "" {
		t.Errorf("a node that joins restores: %q\n%s", got, log)
	}
}
