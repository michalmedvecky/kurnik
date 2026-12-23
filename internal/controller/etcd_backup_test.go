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
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/objectstore"
)

// memStore is an object store in memory.
type memStore struct {
	objects map[string][]byte
	refuse  error
	silent  error // of the list
}

func (m *memStore) Put(_ context.Context, key string, body io.ReaderAt, size int64) error {
	if m.refuse != nil {
		return m.refuse
	}
	b, err := io.ReadAll(io.NewSectionReader(body, 0, size))
	m.objects[key] = b
	return err
}

func (m *memStore) List(_ context.Context, prefix string, _ bool) ([]objectstore.Object, error) {
	if m.silent != nil {
		return nil, m.silent
	}
	var out []objectstore.Object
	for k, b := range m.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, objectstore.Object{Key: k, Size: int64(len(b))})
		}
	}
	return out, nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

func (m *memStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b, found := m.objects[key]
	if m.silent != nil || !found {
		return nil, errors.Join(m.silent, objectstore.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Presign(key string, _ time.Duration) (string, error) {
	return "https://store.example.com/" + key + "?signed", nil
}

type backupFixture struct {
	t     *testing.T
	cl    client.Client
	r     *EtcdBackupReconciler
	store *memStore
	now   time.Time
	// db is what a cluster's etcd holds; takeErr fails a snapshot.
	db      []byte
	takeErr error
	hosts   []string
}

var backupStart = time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)

const kubeconfigOfTest = `{"apiVersion":"v1","kind":"Config","current-context":"a","contexts":[{"name":"a","context":{"cluster":"c","user":"u"}}],
"clusters":[{"name":"c","cluster":{"server":"https://192.0.2.99:1","certificate-authority-data":"Q0E="}}],
"users":[{"name":"u","user":{"client-certificate-data":"Q1JU","client-key-data":"S0VZ","tokenFile":"/etc/passwd"}}]}`

func newBackupFixture(t *testing.T, clusters ...string) *backupFixture {
	t.Helper()
	f := &backupFixture{t: t, store: &memStore{objects: map[string][]byte{}}, now: backupStart, db: []byte("the database")}
	tenant := &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "t1"}}
	objs := make([]client.Object, 0, 3+7*len(clusters))
	objs = append(objs, tenant,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: InstallationConfigMap}, Data: map[string]string{"id": "x7k2p"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: EtcdStoreSecret}})
	for _, name := range clusters {
		c := usageCluster(name, map[string]string{AnnotationGranted: valueTrue})
		c.SetUID(types.UID(name + "-uid"))
		c.SetCreationTimestamp(metav1.NewTime(f.now.Add(-time.Hour)))
		c.Object["spec"] = map[string]any{
			"controlPlaneEndpoint": map[string]any{"host": "192.0.2.10", "port": int64(6443)},
			"controlPlaneRef":      map[string]any{"kind": kindKubeadmControlPlane},
			"topology":             map[string]any{"version": "v1.36.7", "classRef": map[string]any{"name": "standard-v0.5.0"}}}
		c.Object["status"] = map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}
		kcp := &unstructured.Unstructured{}
		kcp.SetGroupVersionKind(gvkControlPlane)
		kcp.SetNamespace(c.GetNamespace())
		kcp.SetName(name)
		kcp.SetLabels(map[string]string{LabelClusterName: name})
		kcp.Object["status"] = map[string]any{"version": "v1.36.7"}
		objs = append(objs, &c, kcp, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: name + "-kubeconfig"},
			Data: map[string][]byte{"value": []byte(kubeconfigOfTest)}})
		for _, s := range []string{"-ca", "-etcd", "-proxy", "-sa"} {
			objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: name + s},
				Data: map[string][]byte{corev1.TLSCertKey: []byte("crt" + s), corev1.TLSPrivateKeyKey: []byte("key" + s)}})
		}
	}
	anyCluster, anyPlane := &unstructured.Unstructured{}, &unstructured.Unstructured{}
	anyCluster.SetGroupVersionKind(gvkCluster)
	anyPlane.SetGroupVersionKind(gvkControlPlane)
	f.cl = fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).WithStatusSubresource(anyCluster, anyPlane).Build()
	f.r = &EtcdBackupReconciler{Client: f.cl, SpoolDir: t.TempDir(), Now: func() time.Time { return f.now },
		Store: func(*corev1.Secret) (BackupStore, error) { return f.store, nil },
		Take: func(_ context.Context, c *rest.Config, ca etcdsnapshot.CA, _ int64, w io.Writer) (etcdsnapshot.Info, error) {
			f.hosts = append(f.hosts, c.Host)
			if c.BearerTokenFile != "" || string(ca.Key) != "key-etcd" {
				t.Errorf("access %+v, CA %+v", c, ca)
			}
			if _, err := w.Write(f.db); err != nil {
				return etcdsnapshot.Info{}, err
			}
			return etcdsnapshot.Info{Version: "3.6.5", Revision: 42}, f.takeErr
		}}
	return f
}

func (f *backupFixture) round() ctrl.Result {
	f.t.Helper()
	res, err := f.r.Reconcile(f.t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}})
	if err != nil {
		f.t.Fatal(err)
	}
	if left, _ := os.ReadDir(f.r.SpoolDir); len(left) != 0 {
		f.t.Errorf("left in the spool: %v", left)
	}
	return res
}

// settle runs rounds until nothing is due, and returns how long that lasts.
func (f *backupFixture) settle() time.Duration {
	f.t.Helper()
	for range 20 {
		if res := f.round(); res.RequeueAfter > time.Second {
			return res.RequeueAfter
		}
	}
	f.t.Fatal("no end of snapshots")
	return 0
}

func (f *backupFixture) cluster(name string) *unstructured.Unstructured {
	f.t.Helper()
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := f.cl.Get(f.t.Context(), client.ObjectKey{Namespace: TenantNamespace("team-a"), Name: name}, c); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *backupFixture) change(name string, change func(*unstructured.Unstructured)) {
	f.t.Helper()
	c := f.cluster(name)
	change(c)
	if err := f.cl.Update(f.t.Context(), c); err != nil {
		f.t.Fatal(err)
	}
}

func (f *backupFixture) annotate(name, key, value string) {
	f.t.Helper()
	f.change(name, func(c *unstructured.Unstructured) {
		a := c.GetAnnotations()
		a[key] = value
		c.SetAnnotations(a)
	})
}

func (f *backupFixture) setQuota(gibs int32) {
	f.t.Helper()
	var t kurnikv1.Tenant
	if err := f.cl.Get(f.t.Context(), client.ObjectKey{Name: "team-a"}, &t); err != nil {
		f.t.Fatal(err)
	}
	t.Spec.Quota.EtcdBackups.StorageGiB = new(gibs)
	if err := f.cl.Update(f.t.Context(), &t); err != nil {
		f.t.Fatal(err)
	}
}

func (f *backupFixture) wantState(name, reason, part string) {
	f.t.Helper()
	cond := meta.FindStatusCondition(clusterConditions(f.cluster(name)), ConditionEtcdBackup)
	if cond == nil || cond.Reason != reason || !strings.Contains(cond.Message, part) ||
		(cond.Status == metav1.ConditionTrue) != (reason == ReasonBackupStored) {
		f.t.Errorf("cluster %s: condition %+v; want %s with %q", name, cond, reason, part)
	}
}

// snapshots lists the EtcdSnapshot objects, by name.
func (f *backupFixture) snapshots() []kurnikv1.EtcdSnapshot {
	f.t.Helper()
	var l kurnikv1.EtcdSnapshotList
	if err := f.cl.List(f.t.Context(), &l, client.InNamespace(TenantNamespace("team-a"))); err != nil {
		f.t.Fatal(err)
	}
	return l.Items
}

func TestBackupStored(t *testing.T) {
	f := newBackupFixture(t, "web")
	admin, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var s corev1.Secret
	key := client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}
	if err := f.cl.Get(t.Context(), key, &s); err != nil {
		t.Fatal(err)
	}
	s.Data = map[string][]byte{KeyStoreRecipients: []byte("# offline\n" + admin.Recipient().String() + "\n")}
	if err := f.cl.Update(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	if next := f.settle(); next != backupResync {
		t.Errorf("next round in %s", next)
	}
	const name = "etcd/x7k2p/team-a_t1/web_web-uid/20261221T180000Z_scheduled_v1.36.7_standard-v0.5.0.tar.gz.age"
	archive := f.store.objects[name]
	if len(f.store.objects) != 1 || archive == nil {
		t.Fatalf("stored %v", f.store.objects)
	}
	if !slices.Equal(f.hosts, []string{"https://192.0.2.10:6443"}) {
		t.Errorf("reached %v, not the cluster's own address", f.hosts)
	}
	// The tenant's key opens it, and so does the administrator's.
	if err := f.cl.Get(t.Context(), client.ObjectKey{Namespace: SystemNamespace, Name: "etcd-backup-key-t1"}, &s); err != nil {
		t.Fatal(err)
	}
	own, err := age.ParseHybridIdentity(string(s.Data[keyIdentity]))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.OwnerReferences) != 1 || s.OwnerReferences[0].UID != "t1" {
		t.Errorf("the key's owners %v", s.OwnerReferences)
	}
	for _, id := range []age.Identity{own, admin} {
		var db bytes.Buffer
		m, pki, err := etcdarchive.Read(bytes.NewReader(archive), &db, id)
		if err != nil || db.String() != "the database" {
			t.Fatalf("%q, %v", db.String(), err)
		}
		if m.ClusterUID != "web-uid" || m.EtcdVersion != "3.6.5" || m.Revision != 42 || string(pki["front-proxy-ca.key"]) != "key-proxy" {
			t.Errorf("manifest %+v, CAs %v", m, pki)
		}
	}
	got := f.snapshots()
	if len(got) != 1 || got[0].Name != "web-20261221-180000" || got[0].Spec.SizeBytes != int64(len(archive)) ||
		got[0].Spec.ClusterUID != "web-uid" || got[0].Spec.Reason != "scheduled" || got[0].Spec.Expires != nil {
		t.Errorf("snapshots %+v", got)
	}
	f.wantState("web", ReasonBackupStored, "2026-12-21 18:00 UTC. One is taken every 6 h and 28 are kept.")
}

func TestBackupScheduleAndRetention(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.annotate("web", AnnotationBackupHours, "2")
	f.annotate("web", AnnotationBackupKeep, "3")
	for range 5 {
		f.settle()
		f.now = f.now.Add(2 * time.Hour)
	}
	got := f.snapshots()
	if len(f.store.objects) != 3 || len(got) != 3 || !got[0].Spec.Time.Time.Equal(backupStart.Add(4*time.Hour)) {
		t.Errorf("%d stored, %+v", len(f.store.objects), got)
	}
	// Not before it is due.
	f.settle()
	f.now = f.now.Add(2*time.Hour - 10*time.Minute)
	if next := f.settle(); next != 10*time.Minute {
		t.Errorf("the next one in %s", next)
	}
	// Off takes nothing and deletes nothing.
	f.annotate("web", AnnotationBackupKeep, "0")
	f.now = f.now.Add(1000 * time.Hour)
	f.settle()
	if len(f.store.objects) != 3 {
		t.Errorf("%d stored after turning backups off", len(f.store.objects))
	}
	f.wantState("web", ReasonBackupTurnedOff, AnnotationBackupKeep)
	// What cannot be read counts as not set, and is said.
	f.annotate("web", AnnotationBackupKeep, "all")
	f.settle()
	f.wantState("web", ReasonBackupStored, `is "all"; it must be a whole number from 0 to 1000`)
}

func TestBackupBeforeChange(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.settle()
	f.now = f.now.Add(time.Hour)
	f.change("web", func(c *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(c.Object, "v1.37.0", "spec", "topology", "version")
	})
	f.settle()
	f.settle()
	got := f.snapshots()
	if len(got) != 2 || got[1].Spec.Reason != "before-v1.37.0" || got[1].Spec.KubernetesVersion != "v1.36.7" {
		t.Fatalf("before an upgrade: %+v", got)
	}
	// The upgrade is over, and a move begins; an old snapshot for the same
	// move, which was cancelled then, does not count.
	f.change("web", func(c *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(c.Object, "v1.36.7", "spec", "topology", "version")
	})
	for range 2 {
		f.now = f.now.Add(time.Hour)
		f.change("web", func(c *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(c.Object, "standard-v0.6.0", "spec", "topology", "classRef", "name")
			_ = ClassMove{From: []string{"standard-v0.5.0"}, To: "standard-v0.6.0", Phase: MovePreparing, Since: metav1.NewTime(f.now)}.Write(c)
		})
		f.settle()
	}
	got = f.snapshots()
	if len(got) != 4 || got[3].Spec.Reason != "before-standard-v0.6.0" || got[3].Spec.Class != "standard-v0.5.0" {
		t.Errorf("before a move: %+v", got)
	}
	// Only the last few of these are kept; the scheduled one stays.
	for i := range 6 {
		f.now = f.now.Add(time.Minute)
		f.change("web", func(c *unstructured.Unstructured) {
			_ = ClassMove{From: []string{"standard-v0.5.0"}, To: fmt.Sprintf("standard-v0.7.%d", i), Phase: MovePreparing, Since: metav1.NewTime(f.now)}.Write(c)
		})
		f.settle()
	}
	got = f.snapshots()
	if len(got) != 1+keepExtra || got[0].Spec.Reason != "scheduled" || got[keepExtra].Spec.Reason != "before-standard-v0.7.5" {
		t.Errorf("after many moves: %+v", got)
	}
}

func TestBackupQuota(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.settle()
	first := f.store.objects["etcd/x7k2p/team-a_t1/web_web-uid/20261221T180000Z_scheduled_v1.36.7_standard-v0.5.0.tar.gz.age"]
	// A limit within the archive, so that it is hit while it is written.
	out := &limitedWriter{w: io.Discard, left: int64(len(first)) - 1, full: errQuota}
	id, _ := age.GenerateHybridIdentity()
	err := etcdarchive.Write(out, etcdarchive.Manifest{}, nil, []age.Recipient{id.Recipient()}, func(w io.Writer, _ *etcdarchive.Manifest) error {
		_, err := w.Write(bytes.Repeat(first, 1000))
		return err
	})
	if !errors.Is(err, errQuota) {
		t.Errorf("an archive over the quota: %v", err)
	}

	f.setQuota(0)
	f.now = f.now.Add(6 * time.Hour)
	f.settle()
	f.wantState("web", ReasonBackupTurnedOff, "administrator")
	f.setQuota(1)
	// A store that already holds the quota's worth.
	f.r.Store = func(*corev1.Secret) (BackupStore, error) { return fullStore{f.store}, nil }
	if next := f.settle(); next > maxBackupRetry {
		t.Errorf("tried again only in %s", next)
	}
	if len(f.store.objects) != 1 {
		t.Errorf("%d stored", len(f.store.objects))
	}
	f.wantState("web", ReasonBackupQuota, "kurnik deletes none")
	f.setQuota(2)
	f.now = f.now.Add(maxBackupRetry)
	f.settle()
	f.wantState("web", ReasonBackupStored, "2026-12-22 00:30 UTC")
}

// fullStore says that everything in it takes 1 GiB.
type fullStore struct{ *memStore }

func (s fullStore) List(ctx context.Context, prefix string, oneLevel bool) ([]objectstore.Object, error) {
	out, err := s.memStore.List(ctx, prefix, oneLevel)
	for i := range out {
		out[i].Size = 1 << 30
	}
	return out, err
}

func TestBackupFails(t *testing.T) {
	f := newBackupFixture(t, "api", "web")
	f.takeErr = errors.New("no etcd pod of the cluster is ready")
	if next := f.settle(); next > backupRetry {
		t.Errorf("tried again only in %s", next)
	}
	if len(f.store.objects) != 0 {
		t.Errorf("a failed snapshot was stored: %v", f.store.objects)
	}
	f.wantState("web", ReasonBackupFailed, "no etcd pod of the cluster is ready. There is no snapshot")
	tries := len(f.hosts)
	f.settle()
	if len(f.hosts) != tries {
		t.Error("tried again at once")
	}
	f.now = f.now.Add(backupRetry)
	if next := f.settle(); next != 2*backupRetry {
		t.Errorf("the third try in %s", next)
	}
	// The tenant does not read what the store said.
	f.takeErr, f.store.refuse = nil, errors.New("403 for key AKIA at store.example.com")
	f.now = f.now.Add(2 * backupRetry)
	f.settle()
	f.wantState("web", ReasonBackupFailed, "administrator")
	if cond := meta.FindStatusCondition(clusterConditions(f.cluster("web")), ConditionEtcdBackup); strings.Contains(cond.Message, "store.example.com") {
		t.Errorf("the message shows the store: %s", cond.Message)
	}
	f.store.refuse = nil
	f.now = f.now.Add(maxBackupRetry)
	f.settle()
	f.wantState("web", ReasonBackupStored, "The last snapshot")
	f.wantState("api", ReasonBackupStored, "The last snapshot")
}

// A cluster that sends its etcd slowly holds a worker for a short time only,
// then shares one place with all other slow clusters.
func TestSlowBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newBackupFixture(t, "web")
		take := f.r.Take
		sends := time.Hour
		f.r.Take = func(ctx context.Context, c *rest.Config, ca etcdsnapshot.CA, size int64, w io.Writer) (etcdsnapshot.Info, error) {
			select {
			case <-ctx.Done():
				return etcdsnapshot.Info{}, ctx.Err()
			case <-time.After(sends):
				return take(ctx, c, ca, size, w)
			}
		}
		round := func(want time.Duration) time.Duration {
			t.Helper()
			began := time.Now()
			next := f.round().RequeueAfter
			if took := time.Since(began); took != want {
				t.Errorf("the round took %s, want %s", took, want)
			}
			return next
		}
		if next := round(quickTime); next != time.Second {
			t.Errorf("the slow cluster's turn is in %s", next)
		}
		f.wantState("web", ReasonBackupPending, "")

		// Another tenant has the place for slow clusters.
		other := backedUpCluster{Unstructured: &unstructured.Unstructured{}}
		other.SetUID("other-uid")
		_, done, err := f.r.beginTake("t2", other)
		if err != nil {
			t.Fatal(err)
		}
		done(true)
		limit, done, err := f.r.beginTake("t2", other)
		if err != nil || limit != snapshotTime {
			t.Fatalf("limit %s, %v", limit, err)
		}
		if next := round(0); next != slowPoll {
			t.Errorf("asks for the place again in %s", next)
		}
		// Two others ask after it, again and again. They do not get its turn.
		third := backedUpCluster{Unstructured: &unstructured.Unstructured{}}
		third.SetUID("third-uid")
		if _, done, err := f.r.beginTake("t3", third); err != nil {
			t.Fatal(err)
		} else {
			done(true)
		}
		ask := func() {
			t.Helper()
			for tenant, c := range map[types.UID]backedUpCluster{"t2": other, "t3": third} {
				if _, _, err := f.r.beginTake(tenant, c); !errors.Is(err, errSlow) {
					t.Errorf("%s got the place before the one that waits: %v", tenant, err)
				}
			}
		}
		ask()
		done(true)
		ask()
		sends = 5 * time.Minute
		round(sends)
		f.wantState("web", ReasonBackupStored, "The last snapshot")

		// It is still slow, until it is quick again.
		sends = time.Second
		f.now = f.now.Add(defaultBackupHours * time.Hour)
		round(sends)
		if f.r.slowBusy || len(f.r.slow) != 2 {
			t.Errorf("busy %v, slow %v; want only the other clusters", f.r.slowBusy, f.r.slow)
		}
		// One that sends nothing in all that time has failed.
		sends = time.Hour
		f.now = f.now.Add(defaultBackupHours * time.Hour)
		round(quickTime)
		round(snapshotTime)
		f.wantState("web", ReasonBackupFailed, "deadline")
	})
}

// The line for the place for slow clusters moves on, however rarely tenants
// ask and whatever they use their turn for.
func TestSlowLine(t *testing.T) {
	now := time.Unix(0, 0)
	r := &EtcdBackupReconciler{Now: func() time.Time { return now }}
	turn := func(tenant types.UID, want bool) {
		t.Helper()
		now = now.Add(slowTurnKept / 2)
		if got := r.askTurn(tenant); got != want {
			t.Errorf("turn of %s: %v, want %v; line %+v", tenant, got, want, r.slowLine)
		}
	}
	turn("a", true)
	turn("b", false)
	r.passTurn("b") // it is not its turn, so it stays in the line
	r.passTurn("a") // a snapshot that did not begin
	turn("a", false)
	turn("b", true)
	now = now.Add(2 * slowTurnKept)
	turn("b", true) // comes late, and is still before the others
	turn("a", false)
	r.leaveLine("b")
	turn("a", true)
	turn("b", false)
	now = now.Add(2 * slowTurnKept)
	turn("c", true) // the others are gone
}

func TestBackupNotForEveryCluster(t *testing.T) {
	f := newBackupFixture(t, "api", "hosted", "new", "web")
	f.change("hosted", func(c *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(c.Object, "KamajiControlPlane", "spec", "controlPlaneRef", "kind")
	})
	fresh := f.cluster("new")
	unstructured.RemoveNestedField(fresh.Object, "status", "initialization")
	if err := f.cl.Status().Update(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	f.change("api", func(c *unstructured.Unstructured) { c.SetAnnotations(nil) }) // not granted
	f.settle()
	if got := f.snapshots(); len(got) != 1 || got[0].Spec.ClusterName != "web" {
		t.Errorf("snapshots %+v", got)
	}
	f.wantState("hosted", ReasonBackupUnsupported, "hosted control plane")
	f.wantState("new", ReasonBackupPending, "first snapshot")

	if err := f.cl.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: EtcdStoreSecret}}); err != nil {
		t.Fatal(err)
	}
	f.round()
	f.wantState("web", ReasonBackupNoStore, "kurnik init")
}

// A deleted cluster's snapshots stay for a week from its deletion, also when a
// new cluster has its name. The store decides what is listed.
func TestBackupOfDeletedCluster(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.settle()
	// Its last snapshot is older than a week when it goes.
	f.annotate("web", AnnotationBackupKeep, "0")
	f.now = f.now.Add(10 * keepOrphans)
	f.change("web", func(c *unstructured.Unstructured) { c.SetAnnotations(nil) })
	if err := f.cl.Delete(t.Context(), f.cluster("web")); err != nil {
		t.Fatal(err)
	}
	if err := f.cl.Create(t.Context(), &kurnikv1.EtcdSnapshot{ObjectMeta: metav1.ObjectMeta{Namespace: TenantNamespace("team-a"), Name: "made-up"}}); err != nil {
		t.Fatal(err)
	}
	expires := f.now.Add(keepOrphans)
	for range 2 {
		f.settle()
		got := f.snapshots()
		if len(got) != 1 || got[0].Spec.Expires == nil || !got[0].Spec.Expires.Time.Equal(expires) {
			t.Errorf("snapshots %+v", got)
		}
		f.now = expires
	}
	f.now = f.now.Add(time.Second)
	f.settle()
	if len(f.snapshots()) != 0 || len(f.store.objects) != 0 {
		t.Errorf("still there: %v", f.store.objects)
	}
}

// A store that does not answer is told on the cluster and counts for the
// alert, also when there never was a snapshot.
func TestBackupStoreSilent(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.annotate("web", AnnotationBackupHours, "1")
	try := func() {
		t.Helper()
		f.store.silent = errors.New("dial tcp store.example.com: connection refused")
		if _, err := f.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "team-a"}}); err == nil {
			t.Error("no error, so nothing tries again")
		}
		f.wantState("web", ReasonBackupFailed, "store for backups does not answer")
		f.store.silent = nil
	}
	try()
	f.now = f.now.Add(2 * time.Hour)
	gauges, err := backupGauges(t.Context(), f.cl, &kurnikv1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}, f.now)
	if err != nil || gauges[len(gauges)-1].Name != "kurnik_cluster_etcd_backup_overdue" || gauges[len(gauges)-1].Value != 1 {
		t.Errorf("gauges %v, %v", gauges, err)
	}
	f.settle()
	f.wantState("web", ReasonBackupStored, "The last snapshot")
	try() // it does not go on saying that all is well
}

// A new key would hide that the stored snapshots can no longer be opened.
func TestBackupKeyMissing(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.settle()
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: "etcd-backup-key-t1"}}
	if err := f.cl.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(6 * time.Hour)
	f.settle()
	f.wantState("web", ReasonBackupFailed, "key to this tenant's stored backups is missing")
	if err := f.cl.Get(t.Context(), client.ObjectKeyFromObject(key), key); !apierrors.IsNotFound(err) || len(f.store.objects) != 1 {
		t.Errorf("a new key: %v; %d stored", err, len(f.store.objects))
	}
}

// A clock that was wrong once does not stop the backups.
func TestBackupFromTheFuture(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.now = f.now.Add(1000 * time.Hour)
	f.settle()
	f.now = backupStart
	if next := f.settle(); next != backupResync || len(f.store.objects) != 2 {
		t.Errorf("%d stored, the next in %s", len(f.store.objects), next)
	}
}

// The snapshot before a move does not wait for the retry of a scheduled one.
func TestFailureDoesNotDelayMove(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.takeErr = errors.New("no\n answer" + strings.Repeat("\xff long", 1000))
	for range 5 {
		f.now = f.now.Add(f.settle())
	}
	f.settle()
	cond := meta.FindStatusCondition(clusterConditions(f.cluster("web")), ConditionEtcdBackup)
	if len(cond.Message) > maxErrorText+200 || !strings.Contains(cond.Message, "no answer? long") {
		t.Errorf("message %q", cond.Message)
	}
	f.takeErr = nil
	f.change("web", func(c *unstructured.Unstructured) {
		_ = ClassMove{From: []string{"standard-v0.5.0"}, To: "standard-v0.6.0", Phase: MovePreparing, Since: metav1.NewTime(f.now)}.Write(c)
	})
	f.settle()
	if got := f.snapshots(); len(got) == 0 || got[0].Spec.Reason != "before-standard-v0.6.0" {
		t.Errorf("snapshots %+v", got)
	}
}

func TestBackupGauges(t *testing.T) {
	f := newBackupFixture(t, "api", "web")
	f.settle()
	f.annotate("api", AnnotationBackupKeep, "0")
	f.settle()
	gauges := func() map[string]float64 {
		t.Helper()
		var tenant kurnikv1.Tenant
		if err := f.cl.Get(t.Context(), client.ObjectKey{Name: "team-a"}, &tenant); err != nil {
			t.Fatal(err)
		}
		list, err := backupGauges(t.Context(), f.cl, &tenant, f.now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]float64{}
		for _, g := range list {
			out[g.Name+g.Labels[labelCluster]] = g.Value
		}
		return out
	}
	got := gauges()
	if got["kurnik_tenant_etcd_backup_bytes"] < 100 || got["kurnik_tenant_etcd_backup_quota_bytes"] != 10*float64(gib) ||
		got["kurnik_cluster_etcd_backup_overdueweb"] != 0 || len(got) != 3 {
		t.Errorf("gauges %v", got)
	}
	f.now = f.now.Add(12*time.Hour + time.Second)
	if got := gauges(); got["kurnik_cluster_etcd_backup_overdueweb"] != 1 {
		t.Errorf("after two intervals without one: %v", got)
	}
}

// A move waits for the snapshot before it, but not for ever.
func TestMoveWaitsForBackup(t *testing.T) {
	f := newBackupFixture(t, "web")
	f.settle()
	r := &ClusterReconciler{Client: f.cl}
	since := metav1.NewTime(time.Now().Truncate(time.Second))
	f.now = since.Time
	m := ClassMove{From: []string{"standard-v0.5.0"}, To: "standard-v0.6.0", Phase: MovePreparing, Since: since}
	f.change("web", func(c *unstructured.Unstructured) { _ = m.Write(c) })
	waits := func(m ClassMove) bool {
		t.Helper()
		waiting, err := r.backupBeforeMove(t.Context(), f.cluster("web"), &m)
		if err != nil {
			t.Fatal(err)
		}
		return waiting != ""
	}
	late := m
	late.Since = metav1.NewTime(since.Add(-moveBackupWait - time.Minute))
	if !waits(m) || waits(late) {
		t.Errorf("waits %v, and after a long time %v", waits(m), waits(late))
	}
	f.settle()
	if n := len(f.snapshots()); n != 3 { // the scheduled one was due as well
		t.Errorf("%d snapshots", n)
	}
	if waits(m) {
		t.Error("waits although the snapshot is there")
	}
	f.setQuota(0)
	m.To = "standard-v0.7.0"
	f.settle()
	if waits(m) {
		t.Error("waits for a cluster without backups")
	}
}

func TestBackupSweep(t *testing.T) {
	f := newBackupFixture(t)
	key := func(inst, tenantUID string, old time.Duration) string {
		return etcdarchive.Snapshot{Owner: etcdarchive.Owner{Installation: inst, Tenant: "team-a", TenantUID: tenantUID, Cluster: "web", ClusterUID: "c"},
			Time: f.now.Add(-old), Reason: "scheduled", KubernetesVersion: "v1.36.7", Class: "standard-v0.5.0"}.Key()
	}
	week := keepOrphans + time.Hour
	stay := []string{key("x7k2p", "t1", week), key("x7k2p", "gone", time.Hour), key("other", "gone", week), "etcd/x7k2p/notes.txt"}
	for _, k := range append(slices.Clone(stay), key("x7k2p", "gone", week)) {
		f.store.objects[k] = nil
	}
	if err := f.r.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, k := range stay {
		if _, found := f.store.objects[k]; !found {
			t.Errorf("%s was deleted", k)
		}
	}
	if len(f.store.objects) != len(stay) {
		t.Errorf("left %v", f.store.objects)
	}
}
