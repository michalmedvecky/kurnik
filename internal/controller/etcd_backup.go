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
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
	"github.com/michalmedvecky/kurnik/internal/objectstore"
)

// Backups of workload clusters' etcd (decision 0039). What is stored is the
// truth: each round lists the store, takes what is due, deletes what is too
// many and makes the EtcdSnapshot objects match the list.

const (
	// AnnotationBackupHours and AnnotationBackupKeep are on a Cluster, for its
	// owner: how often a snapshot is taken and how many of these are kept.
	// Keeping 0 turns the backup off and leaves what is stored alone.
	AnnotationBackupHours = "kurnik.run/etcd-backup-every-hours"
	AnnotationBackupKeep  = "kurnik.run/etcd-backup-keep"

	defaultBackupHours = 6
	defaultBackupKeep  = 28
	maxBackupHours     = 168
	maxBackupKeep      = 1000
	// DefaultBackupGiB is what a tenant's backups may take without a quota of
	// its own.
	DefaultBackupGiB = 10

	// EtcdStoreSecret, in the system namespace, names the object store of the
	// backups. kurnik init writes it.
	EtcdStoreSecret    = "kurnik-etcd-store"
	KeyStoreEndpoint   = "endpoint"
	KeyStoreBucket     = "bucket"
	KeyStoreRegion     = "region"
	KeyStoreAccessKey  = "accessKeyID"
	KeyStoreSecretKey  = "secretAccessKey"
	KeyStoreInsecure   = "insecure"
	KeyStoreRecipients = "recipients"
	// KeyStoreCA is the CA of the store's certificate, if it has one of its own.
	KeyStoreCA = "ca.crt"

	// ConditionEtcdBackup is on every granted Cluster; its reasons follow.
	ConditionEtcdBackup     = "EtcdBackup"
	ReasonBackupStored      = "Stored"
	ReasonBackupPending     = "Pending"
	ReasonBackupTurnedOff   = "TurnedOff"
	ReasonBackupNoStore     = "NoStore"
	ReasonBackupUnsupported = "Unsupported"
	ReasonBackupQuota       = "QuotaUsedUp"
	ReasonBackupFailed      = "Failed"

	// keepExtra is how many of the snapshots before upgrades, moves and
	// restores are kept, besides the scheduled ones.
	keepExtra = 4
	// keepOrphans is how long the snapshots of a deleted cluster stay after
	// the deletion was noticed, and those of a deleted tenant after they were
	// taken.
	keepOrphans = 7 * 24 * time.Hour

	// backupResync is how often the store is listed when nothing is due.
	backupResync   = time.Hour
	backupRetry    = time.Minute
	maxBackupRetry = 30 * time.Minute
	sweepEvery     = 6 * time.Hour
	// clockSkew is how far ahead a snapshot's time may be. One further ahead
	// is of a clock that was wrong, and does not put off the next.
	clockSkew = 5 * time.Minute
	// maxErrorText bounds an error's text in a condition, an event and the
	// log. A tenant's cluster can have a part in it.
	maxErrorText = 500

	kindKubeadmControlPlane = "KubeadmControlPlane"
)

var (
	// errStore marks an error of the store, whose address and answers are the
	// platform's business and not the tenant's.
	errStore = errors.New("the platform's store for backups does not take the snapshot")
	// errSlow ends a snapshot that has to be taken in the place for slow ones.
	errSlow  = errors.New("the cluster sends its etcd slowly")
	errQuota = errors.New("the tenant's quota for backups is used up")
	errKey   = errors.New("the key to this tenant's stored backups is missing; the platform's administrator has to bring it back " +
		"(docs/cluster-backup.md, \"When the key is missing\")")
)

// BackupStore is what the backups need from an object store.
type BackupStore interface {
	Put(ctx context.Context, key string, body io.ReaderAt, size int64) error
	List(ctx context.Context, prefix string, oneLevel bool) ([]objectstore.Object, error)
	Delete(ctx context.Context, key string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Presign(key string, ttl time.Duration) (string, error)
}

// EtcdBackupReconciler takes and deletes the snapshots of one tenant's
// clusters. It works by tenant, since the quota is the tenant's. A cluster
// answers as slowly as its tenant likes, so one that takes longer than
// quickTime is slow: of those, one at a time is served, whoever's it is, and
// the other workers stay with the rest.
type EtcdBackupReconciler struct {
	client.Client
	Recorder record.EventRecorder
	// SpoolDir is where an archive, already encrypted, waits for its upload.
	SpoolDir string

	// The tests replace these.
	Store func(*corev1.Secret) (BackupStore, error)
	Take  func(ctx context.Context, config *rest.Config, ca etcdsnapshot.CA, maxSize int64, w io.Writer) (etcdsnapshot.Info, error)
	Now   func() time.Time

	mu       sync.Mutex
	failures map[types.UID]backupFailure
	// slow are the clusters whose last snapshot took longer than quickTime.
	slow map[types.UID]bool
	// slowBusy is true while a snapshot of one is taken, and slowLine are the
	// tenants that wait for this place, the first one first.
	slowBusy bool
	slowLine []slowWaiter
}

type slowWaiter struct {
	tenant types.UID
	asked  time.Time
}

// backupFailure is a cluster's failed snapshot and when it is tried again.
type backupFailure struct {
	retry           time.Time
	wait            time.Duration
	reason, message string
	// before is what the snapshot was for, as in etcdarchive.Snapshot.Reason.
	before string
}

// +kubebuilder:rbac:groups=kurnik.run,resources=etcdsnapshots,verbs=get;list;watch;create;update;patch;delete

// backedUpCluster is a granted cluster with the Kubernetes version that its
// control plane runs, which is behind the Cluster's own during an upgrade.
type backedUpCluster struct {
	*unstructured.Unstructured
	running string
}

// tenantBackups is one round's view of a tenant.
type tenantBackups struct {
	tenant   *kurnikv1.Tenant
	owner    etcdarchive.Owner // without the cluster
	clusters []backedUpCluster
	// stored are the tenant's snapshots, the oldest first.
	stored []etcdarchive.Snapshot
	// expires is when the snapshots of deleted clusters go, by their name. An
	// EtcdSnapshot keeps it from round to round.
	expires  map[string]time.Time
	settings *corev1.Secret
	store    BackupStore
}

func (b *tenantBackups) used() (n int64) {
	for _, s := range b.stored {
		n += s.Size
	}
	return n
}

// backupQuota is what a tenant's snapshots may take together, in bytes.
func backupQuota(t *kurnikv1.Tenant) int64 {
	if q := t.Spec.Quota.EtcdBackups.StorageGiB; q != nil {
		return int64(*q) * gib
	}
	return DefaultBackupGiB * gib
}

// of lists a cluster's snapshots, the oldest first.
func (b *tenantBackups) of(c backedUpCluster) (scheduled, extra []etcdarchive.Snapshot) {
	for _, s := range b.stored {
		switch {
		case s.ClusterUID != string(c.GetUID()):
		case s.Scheduled():
			scheduled = append(scheduled, s)
		default:
			extra = append(extra, s)
		}
	}
	return scheduled, extra
}

// Reconcile does one round for a tenant. It takes at most one snapshot and
// comes back for the next.
func (r *EtcdBackupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	b := &tenantBackups{tenant: &kurnikv1.Tenant{}, settings: &corev1.Secret{}}
	if err := r.Get(ctx, req.NamespacedName, b.tenant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !b.tenant.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil // the sweep deletes its snapshots
	}
	if err := r.readClusters(ctx, b); err != nil {
		return ctrl.Result{}, err
	}
	err := r.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, b.settings)
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, r.showBackups(ctx, b, func(backedUpCluster) (string, string) {
			return ReasonBackupNoStore, "This installation has no store for backups, so nothing of this cluster is backed up. " +
				"The platform's administrator adds one with kurnik init."
		})
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	unreachable := func(err error) error {
		return errors.Join(err, r.showBackups(ctx, b, func(c backedUpCluster) (string, string) {
			if reason, message := notBackedUp(b.tenant, c.Unstructured); reason != "" {
				return reason, message
			}
			return ReasonBackupFailed, "The platform's store for backups does not answer, so there are no new snapshots and it is not " +
				"known which are stored. The operator's log tells the platform's administrator why."
		}))
	}
	b.owner = etcdarchive.Owner{Installation: inst.ID, Tenant: b.tenant.Name, TenantUID: string(b.tenant.UID)}
	if b.store, err = r.openStore(b.settings); err != nil {
		return ctrl.Result{}, unreachable(err)
	}
	if b.stored, err = listSnapshots(ctx, b.store, b.owner.TenantPrefix()); err != nil {
		return ctrl.Result{}, unreachable(fmt.Errorf("listing the backups of tenant %s: %w", b.tenant.Name, err))
	}
	c, reason, next := r.nextDue(b)
	if c != nil {
		s, err := r.snapshot(ctx, b, *c, reason)
		// One that proved slow has not failed: its turn comes with more time.
		if !errors.Is(err, errSlow) {
			r.remember(ctx, *c, reason, err)
		}
		if err == nil {
			b.stored = append(b.stored, s)
		}
		next = time.Second // for the other clusters
	}
	if err := r.readExpiry(ctx, b); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.deleteExpired(ctx, b); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.showSnapshots(ctx, b); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: next}, r.showBackups(ctx, b, func(c backedUpCluster) (string, string) { return r.state(b, c) })
}

func (r *EtcdBackupReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *EtcdBackupReconciler) openStore(s *corev1.Secret) (BackupStore, error) {
	if r.Store != nil {
		return r.Store(s)
	}
	b := &objectstore.Bucket{Endpoint: string(s.Data[KeyStoreEndpoint]), Name: string(s.Data[KeyStoreBucket]),
		Region: string(s.Data[KeyStoreRegion]), AccessKey: string(s.Data[KeyStoreAccessKey]),
		Secret: string(s.Data[KeyStoreSecretKey]), Insecure: string(s.Data[KeyStoreInsecure]) == valueTrue,
		CA: s.Data[KeyStoreCA], Timeout: snapshotTime}
	if b.Endpoint == "" || b.Name == "" {
		return nil, fmt.Errorf("the Secret %s/%s needs %s and %s", SystemNamespace, EtcdStoreSecret, KeyStoreEndpoint, KeyStoreBucket)
	}
	return b, nil
}

// readClusters finds the tenant's granted clusters.
func (r *EtcdBackupReconciler) readClusters(ctx context.Context, b *tenantBackups) error {
	list := func(gvk schema.GroupVersionKind) ([]unstructured.Unstructured, error) {
		l := &unstructured.UnstructuredList{}
		l.SetGroupVersionKind(gvk)
		err := r.List(ctx, l, client.InNamespace(TenantNamespace(b.tenant.Name)))
		return l.Items, err
	}
	planes, err := list(gvkControlPlane)
	if err != nil {
		return err
	}
	running := map[string]string{}
	for i := range planes {
		running[planes[i].GetLabels()[LabelClusterName]], _, _ = unstructured.NestedString(planes[i].Object, "status", "version")
	}
	clusters, err := list(gvkCluster)
	if err != nil {
		return err
	}
	for i := range clusters {
		c := backedUpCluster{Unstructured: &clusters[i], running: running[clusters[i].GetName()]}
		if c.GetAnnotations()[AnnotationGranted] != valueTrue {
			continue
		}
		if c.running == "" {
			c.running = wantedVersion(c.Unstructured)
		}
		b.clusters = append(b.clusters, c)
	}
	return nil
}

func wantedVersion(c *unstructured.Unstructured) string {
	v, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "version")
	return v
}

// listSnapshots reads the store's list, the oldest first. Anything there that
// is not a snapshot of kurnik's is left alone.
func listSnapshots(ctx context.Context, store BackupStore, prefix string) ([]etcdarchive.Snapshot, error) {
	objects, err := store.List(ctx, prefix, false)
	if err != nil {
		return nil, err
	}
	var out []etcdarchive.Snapshot
	for _, o := range objects {
		if s, ok := etcdarchive.ParseKey(o.Key, o.Size); ok {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b etcdarchive.Snapshot) int { return a.Time.Compare(b.Time) })
	return out, nil
}

// BackupSchedule reads what the cluster's owner set. What cannot be read is
// an error and counts as not set.
func BackupSchedule(c *unstructured.Unstructured) (every time.Duration, keep int, err error) {
	read := func(name string, unset, least, most int) (int, error) {
		v, found := c.GetAnnotations()[name]
		if !found {
			return unset, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < least || n > most {
			return unset, fmt.Errorf("annotation %s is %q; it must be a whole number from %d to %d", name, v, least, most)
		}
		return n, nil
	}
	hours, err1 := read(AnnotationBackupHours, defaultBackupHours, 1, maxBackupHours)
	keep, err2 := read(AnnotationBackupKeep, defaultBackupKeep, 0, maxBackupKeep)
	return time.Duration(hours) * time.Hour, keep, errors.Join(err1, err2)
}

// backupsOff are the reasons of ConditionEtcdBackup for a cluster that gets no
// snapshots at all.
var backupsOff = []string{ReasonBackupNoStore, ReasonBackupTurnedOff, ReasonBackupUnsupported}

// backupGauges report how much of its quota for backups a tenant uses, and for
// each cluster that should have backups whether the last scheduled one is
// older than twice the interval.
func backupGauges(ctx context.Context, cl client.Client, t *kurnikv1.Tenant, now time.Time) ([]monitoring.Gauge, error) {
	ns := client.InNamespace(TenantNamespace(t.Name))
	var snapshots kurnikv1.EtcdSnapshotList
	if err := cl.List(ctx, &snapshots, ns); err != nil {
		return nil, err
	}
	var used int64
	last := map[string]time.Time{}
	for _, s := range snapshots.Items {
		used += s.Spec.SizeBytes
		if s.Spec.Reason == etcdarchive.ReasonScheduled && s.Spec.Time.After(last[s.Spec.ClusterUID]) {
			last[s.Spec.ClusterUID] = s.Spec.Time.Time
		}
	}
	out := []monitoring.Gauge{{Name: "kurnik_tenant_etcd_backup_bytes", Value: float64(used)},
		{Name: "kurnik_tenant_etcd_backup_quota_bytes", Value: float64(backupQuota(t))}}
	clusters := &unstructured.UnstructuredList{}
	clusters.SetGroupVersionKind(gvkCluster)
	if err := cl.List(ctx, clusters, ns); err != nil {
		return out, err
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		cond := meta.FindStatusCondition(clusterConditions(c), ConditionEtcdBackup)
		if cond == nil || slices.Contains(backupsOff, cond.Reason) || !initialised(c) || !c.GetDeletionTimestamp().IsZero() {
			continue
		}
		since, found := last[string(c.GetUID())]
		if !found {
			since = c.GetCreationTimestamp().Time
		}
		overdue := 0.0
		if every, _, _ := BackupSchedule(c); now.Sub(since) > 2*every {
			overdue = 1
		}
		out = append(out, monitoring.Gauge{Name: "kurnik_cluster_etcd_backup_overdue",
			Labels: map[string]string{labelCluster: c.GetName()}, Value: overdue})
	}
	return out, nil
}

// notBackedUp says why a cluster gets no snapshots at all, or "".
func notBackedUp(t *kurnikv1.Tenant, c *unstructured.Unstructured) (reason, message string) {
	kind, _, _ := unstructured.NestedString(c.Object, "spec", "controlPlaneRef", "kind")
	_, keep, _ := BackupSchedule(c)
	switch {
	case kind != "" && kind != kindKubeadmControlPlane:
		return ReasonBackupUnsupported, "A cluster with a hosted control plane has no backup of its own yet. Its data is in " +
			"the management cluster and in that cluster's backup."
	case backupQuota(t) == 0:
		return ReasonBackupTurnedOff, "The platform's administrator has turned backups off for this tenant " +
			"(spec.quota.etcdBackups.storageGiB is 0)."
	case keep == 0:
		return ReasonBackupTurnedOff, "Backups are turned off with the annotation " + AnnotationBackupKeep +
			". Remove it to turn them on. Snapshots stored before stay."
	}
	return "", ""
}

// nextDue returns the cluster whose turn it is and why, or how long until
// one is due.
func (r *EtcdBackupReconciler) nextDue(b *tenantBackups) (*backedUpCluster, string, time.Duration) {
	now, wait := r.now(), backupResync
	var first *backedUpCluster
	var firstReason string
	var since time.Time
	slowDue := false
	for i := range b.clusters {
		c := &b.clusters[i]
		if reason, _ := notBackedUp(b.tenant, c.Unstructured); reason != "" || !c.GetDeletionTimestamp().IsZero() || !initialised(c.Unstructured) {
			continue
		}
		// From here on the old state goes, and a snapshot could be of either.
		if m, err := ReadEtcdRestore(c.Unstructured); err != nil || (m != nil && m.Phase != RestoreSaving) {
			continue
		}
		at, reason := b.dueAt(*c, now)
		// A move waits only a few minutes for its snapshot, so the failure of
		// another one does not put it off.
		// Nor does a failure from before the change that is ahead now.
		_, from := changeAhead(*c)
		if f, failed := r.failure(*c); failed && f.before == reason && f.retry.After(at) && !f.retry.Add(-f.wait).Before(from) {
			at = f.retry
		}
		if at.After(now) {
			wait = min(wait, at.Sub(now))
			continue
		}
		if r.isSlow(*c) {
			slowDue = true
			if !r.askTurn(b.tenant.UID) {
				wait = min(wait, slowPoll)
				continue
			}
		}
		if first == nil || at.Before(since) {
			first, firstReason, since = c, reason, at
		}
	}
	if !slowDue {
		r.leaveLine(b.tenant.UID)
	}
	return first, firstReason, wait
}

// dueAt is when the cluster's next snapshot is due and why.
func (b *tenantBackups) dueAt(c backedUpCluster, now time.Time) (time.Time, string) {
	scheduled, extra := b.of(c)
	if reason, from := changeAhead(c); reason != "" && !slices.ContainsFunc(extra, func(s etcdarchive.Snapshot) bool {
		return s.Reason == reason && !s.Time.Before(from)
	}) {
		return time.Time{}, reason
	}
	for len(scheduled) > 0 && scheduled[len(scheduled)-1].Time.After(now.Add(clockSkew)) {
		scheduled = scheduled[:len(scheduled)-1]
	}
	if len(scheduled) == 0 {
		return c.GetCreationTimestamp().Time, etcdarchive.ReasonScheduled
	}
	every, _, _ := BackupSchedule(c.Unstructured)
	return scheduled[len(scheduled)-1].Time.Add(every), etcdarchive.ReasonScheduled
}

// changeAhead tells whether the cluster is changing its class release or
// Kubernetes version, or goes back to a snapshot. It returns the reason of the snapshot to take before
// that, and the time from which a snapshot counts as taken before it.
func changeAhead(c backedUpCluster) (string, time.Time) {
	if m, err := ReadClassMove(c.Unstructured); err == nil && m != nil && m.Phase == MovePreparing {
		return etcdarchive.ReasonBefore + m.To, m.Since.Time
	}
	if m, err := ReadEtcdRestore(c.Unstructured); err == nil && m != nil {
		return etcdarchive.ReasonRestore, m.Started.Time
	}
	if want := wantedVersion(c.Unstructured); want != c.running {
		return etcdarchive.ReasonBefore + want, time.Time{}
	}
	return "", time.Time{}
}

func initialised(c *unstructured.Unstructured) bool {
	done, _, _ := unstructured.NestedBool(c.Object, "status", "initialization", "controlPlaneInitialized")
	return done
}

// slowTurn puts the tenant in the line for the place for slow clusters, unless
// it is there, and tells whether the place is free and the tenant the first.
// The caller holds r.mu, as for useTurn.
func (r *EtcdBackupReconciler) slowTurn(tenant types.UID) bool {
	now := r.now()
	r.slowLine = slices.DeleteFunc(r.slowLine, func(w slowWaiter) bool {
		return w.tenant != tenant && now.Sub(w.asked) > slowTurnKept
	})
	i := slices.IndexFunc(r.slowLine, func(w slowWaiter) bool { return w.tenant == tenant })
	if i < 0 {
		i = len(r.slowLine)
		r.slowLine = append(r.slowLine, slowWaiter{tenant: tenant})
	}
	r.slowLine[i].asked = now
	return i == 0 && !r.slowBusy
}

func (r *EtcdBackupReconciler) askTurn(tenant types.UID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.slowTurn(tenant)
}

// useTurn ends the tenant's turn, if it has it now. One used for a quick
// cluster, or for a snapshot that did not begin, is used too: otherwise the
// line would stand.
func (r *EtcdBackupReconciler) useTurn(tenant types.UID) {
	if !r.slowBusy && len(r.slowLine) > 0 && r.slowLine[0].tenant == tenant {
		r.slowLine = r.slowLine[1:]
	}
}

func (r *EtcdBackupReconciler) passTurn(tenant types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.useTurn(tenant)
}

// leaveLine is for a tenant none of whose slow clusters is due.
func (r *EtcdBackupReconciler) leaveLine(tenant types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slowLine = slices.DeleteFunc(r.slowLine, func(w slowWaiter) bool { return w.tenant == tenant })
}

func (r *EtcdBackupReconciler) isSlow(c backedUpCluster) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.slow[c.GetUID()]
}

// beginTake says how long the cluster has to send its etcd, or errSlow when it
// is slow and it is not the tenant's turn. done has to be told whether the
// cluster was slow this time.
func (r *EtcdBackupReconciler) beginTake(tenant types.UID, c backedUpCluster) (limit time.Duration, done func(slow bool), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := c.GetUID()
	limit, had := quickTime, r.slow[id]
	if had && !r.slowTurn(tenant) {
		return 0, nil, errSlow
	}
	r.useTurn(tenant)
	if had {
		limit, r.slowBusy = snapshotTime, true
	}
	return limit, func(slow bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if had {
			r.slowBusy = false
		}
		if !slow {
			delete(r.slow, id)
			return
		}
		if r.slow == nil {
			r.slow = map[types.UID]bool{}
		}
		r.slow[id] = true
	}, nil
}

func (r *EtcdBackupReconciler) failure(c backedUpCluster) (backupFailure, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, found := r.failures[c.GetUID()]
	return f, found
}

// remember notes how a snapshot ended. After a failure the next try waits
// longer each time.
func (r *EtcdBackupReconciler) remember(ctx context.Context, c backedUpCluster, before string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		delete(r.failures, c.GetUID())
		return
	}
	logf.FromContext(ctx).Error(errors.New(brief(err)), "no snapshot of the cluster's etcd", "cluster", c.GetName())
	f := backupFailure{wait: backupRetry, reason: ReasonBackupFailed, before: before}
	if last, found := r.failures[c.GetUID()]; found && last.before == before {
		f.wait = min(2*last.wait, maxBackupRetry)
	}
	switch {
	case errors.Is(err, errQuota):
		f.reason, f.wait = ReasonBackupQuota, maxBackupRetry
		f.message = "The new snapshot does not fit in the tenant's quota for backups, and kurnik deletes none to make room. " +
			"Lower the annotation " + AnnotationBackupKeep + ", or ask the platform's administrator for a larger " +
			"spec.quota.etcdBackups.storageGiB."
	case errors.Is(err, errStore):
		f.message = "No new snapshot: " + errStore.Error() + ". The operator's log tells the platform's administrator why."
	default:
		f.message = "No new snapshot: " + brief(err)
	}
	f.retry = r.now().Add(f.wait)
	if r.failures == nil {
		r.failures = map[types.UID]backupFailure{}
	}
	r.failures[c.GetUID()] = f
	if r.Recorder != nil {
		r.Recorder.Event(c.Unstructured, corev1.EventTypeWarning, ConditionEtcdBackup+f.reason, f.message)
	}
}

// brief is an error's text in one line and of a bounded length.
func brief(err error) string {
	s := strings.Join(strings.Fields(strings.ToValidUTF8(err.Error(), "?")), " ")
	if len(s) > maxErrorText {
		s = strings.ToValidUTF8(s[:maxErrorText], "") + " ..."
	}
	return s
}

// readExpiry finds when the snapshots of deleted clusters go: a week after
// the first round that finds the cluster gone. Counted from the snapshot, the
// last one of a cluster whose backups had stopped would go at once.
func (r *EtcdBackupReconciler) readExpiry(ctx context.Context, b *tenantBackups) error {
	var have kurnikv1.EtcdSnapshotList
	if err := r.List(ctx, &have, client.InNamespace(TenantNamespace(b.tenant.Name))); err != nil {
		return err
	}
	known := map[string]time.Time{}
	for _, o := range have.Items {
		if o.Spec.Expires != nil {
			known[o.Name] = o.Spec.Expires.Time
		}
	}
	alive := map[string]bool{}
	for _, c := range b.clusters {
		alive[string(c.GetUID())] = true
	}
	b.expires = map[string]time.Time{}
	for _, s := range b.stored {
		if alive[s.ClusterUID] {
			continue
		}
		at, found := known[s.Name()]
		if !found {
			at = r.now().Add(keepOrphans).Truncate(time.Second)
		}
		b.expires[s.Name()] = at
	}
	return nil
}

// deleteExpired deletes the snapshots beyond those a cluster keeps, and
// after a while those of clusters that are gone.
func (r *EtcdBackupReconciler) deleteExpired(ctx context.Context, b *tenantBackups) error {
	drop := map[string]bool{}
	restoring := map[string]bool{}
	for _, c := range b.clusters {
		if m, err := ReadEtcdRestore(c.Unstructured); err == nil && m != nil {
			restoring[m.Snapshot] = true
		}
		scheduled, extra := b.of(c)
		// 0 is "off", which deletes nothing.
		if _, keep, _ := BackupSchedule(c.Unstructured); keep > 0 && len(scheduled) > keep {
			markAll(drop, scheduled[:len(scheduled)-keep])
		}
		if len(extra) > keepExtra {
			markAll(drop, extra[:len(extra)-keepExtra])
		}
	}
	for _, s := range b.stored {
		if at, orphan := b.expires[s.Name()]; orphan && r.now().After(at) {
			drop[s.Key()] = true
		}
	}
	left := make([]etcdarchive.Snapshot, 0, len(b.stored))
	for _, s := range b.stored {
		if !drop[s.Key()] || restoring[s.Name()] {
			left = append(left, s)
			continue
		}
		if err := b.store.Delete(ctx, s.Key()); err != nil {
			return fmt.Errorf("deleting an old backup of cluster %s: %w", s.Cluster, err)
		}
	}
	b.stored = left
	return nil
}

func markAll(set map[string]bool, snapshots []etcdarchive.Snapshot) {
	for _, s := range snapshots {
		set[s.Key()] = true
	}
}

// showSnapshots makes the tenant's EtcdSnapshot objects match the store.
func (r *EtcdBackupReconciler) showSnapshots(ctx context.Context, b *tenantBackups) error {
	ns := TenantNamespace(b.tenant.Name)
	var have kurnikv1.EtcdSnapshotList
	if err := r.List(ctx, &have, client.InNamespace(ns)); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, s := range b.stored {
		want[s.Name()] = true
		o := &kurnikv1.EtcdSnapshot{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: s.Name()}}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, o, func() error {
			o.Labels = map[string]string{LabelTenant: b.tenant.Name, LabelClusterName: s.Cluster}
			o.Spec = kurnikv1.EtcdSnapshotSpec{ClusterName: s.Cluster, ClusterUID: s.ClusterUID, Time: metav1.NewTime(s.Time),
				Reason: s.Reason, KubernetesVersion: s.KubernetesVersion, Class: s.Class, SizeBytes: s.Size}
			if at, orphan := b.expires[s.Name()]; orphan {
				o.Spec.Expires = new(metav1.NewTime(at))
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for i := range have.Items {
		if !want[have.Items[i].Name] {
			if err := r.Delete(ctx, &have.Items[i]); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}
	return nil
}

// state is the reason and message of a cluster's condition.
func (r *EtcdBackupReconciler) state(b *tenantBackups, c backedUpCluster) (reason, message string) {
	if reason, message := notBackedUp(b.tenant, c.Unstructured); reason != "" {
		return reason, message
	}
	scheduled, extra := b.of(c)
	var last string
	if n := len(scheduled) + len(extra); n > 0 {
		last = "The last snapshot is of " + lastOf(scheduled, extra).UTC().Format("2006-01-02 15:04 MST") + "."
	}
	if f, failed := r.failure(c); failed {
		if last == "" {
			last = "There is no snapshot of this cluster."
		}
		return f.reason, strings.TrimSuffix(f.message, ".") + ". " + last
	}
	if last == "" {
		return ReasonBackupPending, "The first snapshot is taken soon after the control plane runs."
	}
	every, keep, err := BackupSchedule(c.Unstructured)
	message = fmt.Sprintf("%s One is taken every %d h and %d are kept.", last, int(every.Hours()), keep)
	if err != nil {
		message += " Not used: " + err.Error() + "."
	}
	return ReasonBackupStored, message
}

func lastOf(lists ...[]etcdarchive.Snapshot) (t time.Time) {
	for _, l := range lists {
		if len(l) > 0 && l[len(l)-1].Time.After(t) {
			t = l[len(l)-1].Time
		}
	}
	return t
}

// showBackups writes the condition of every cluster of the tenant.
func (r *EtcdBackupReconciler) showBackups(ctx context.Context, b *tenantBackups, state func(backedUpCluster) (string, string)) error {
	for _, c := range b.clusters {
		if !c.GetDeletionTimestamp().IsZero() {
			continue
		}
		reason, message := state(c)
		cond := metav1.Condition{Type: ConditionEtcdBackup, Status: metav1.ConditionFalse, Reason: reason, Message: message,
			ObservedGeneration: c.GetGeneration()}
		if reason == ReasonBackupStored {
			cond.Status = metav1.ConditionTrue
		}
		conds := clusterConditions(c.Unstructured)
		if old := meta.FindStatusCondition(conds, ConditionEtcdBackup); old != nil && old.Reason == reason && old.Message == message {
			continue
		}
		meta.SetStatusCondition(&conds, cond)
		if err := setClusterConditions(c.Unstructured, conds); err != nil {
			return err
		}
		if err := r.Status().Update(ctx, c.Unstructured); client.IgnoreNotFound(err) != nil {
			return err // a conflict too: the round is cheap to repeat
		}
	}
	return nil
}

// NeedLeaderElection: only the elected operator deletes.
func (r *EtcdBackupReconciler) NeedLeaderElection() bool { return true }

// Start deletes, now and then, the snapshots of tenants that are gone. No
// Reconcile comes for those.
func (r *EtcdBackupReconciler) Start(ctx context.Context) error {
	t := time.NewTicker(sweepEvery)
	defer t.Stop()
	for {
		if err := r.sweep(ctx); err != nil {
			logf.FromContext(ctx).Error(err, "deleting the backups of removed tenants")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *EtcdBackupReconciler) sweep(ctx context.Context) error {
	var settings corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, &settings); err != nil {
		return client.IgnoreNotFound(err)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return err
	}
	store, err := r.openStore(&settings)
	if err != nil {
		return err
	}
	// The list of the store first: a tenant made after it has nothing there.
	stored, err := listSnapshots(ctx, store, etcdarchive.InstallationPrefix(inst.ID))
	if err != nil {
		return err
	}
	var tenants kurnikv1.TenantList
	if err := r.List(ctx, &tenants); err != nil {
		return err
	}
	alive := map[string]bool{}
	for i := range tenants.Items {
		alive[string(tenants.Items[i].UID)] = true
	}
	for _, s := range stored {
		if alive[s.TenantUID] || r.now().Sub(s.Time) <= keepOrphans {
			continue
		}
		if err := store.Delete(ctx, s.Key()); err != nil {
			return err
		}
	}
	return sweepDownloads(ctx, r.Client, store, inst.ID)
}

// SetupWithManager sets up the controller with the Manager.
func (r *EtcdBackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.Add(r); err != nil {
		return err
	}
	cluster := &unstructured.Unstructured{}
	cluster.SetGroupVersionKind(gvkCluster)
	toTenant := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		if t := o.GetLabels()[LabelTenant]; t != "" {
			return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: t}}}
		}
		return nil
	})
	all := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []ctrl.Request {
		var tenants kurnikv1.TenantList
		if err := r.List(ctx, &tenants); err != nil {
			return nil
		}
		reqs := make([]ctrl.Request, 0, len(tenants.Items))
		for i := range tenants.Items {
			reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&tenants.Items[i])})
		}
		return reqs
	})
	// A Cluster's status changes all the time, and each round asks the store.
	started := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		was, ok1 := e.ObjectOld.(*unstructured.Unstructured)
		is, ok2 := e.ObjectNew.(*unstructured.Unstructured)
		return ok1 && ok2 && initialised(was) != initialised(is)
	}}
	settings := predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetNamespace() == SystemNamespace && o.GetName() == EtcdStoreSecret
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&kurnikv1.Tenant{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(cluster, toTenant, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}, started))).
		Watches(&kurnikv1.EtcdSnapshot{}, toTenant, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, all, builder.WithPredicates(settings)).
		// Tenants take turns in a plain queue. One with priorities serves those
		// whose objects change before those that wait since the start.
		WithOptions(controller.Options{MaxConcurrentReconciles: backupWorkers, UsePriorityQueue: new(false)}).
		Named("etcd-backup").
		Complete(r)
}
