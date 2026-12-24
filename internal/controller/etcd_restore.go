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
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	_ "embed" // the script
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// Restoring a cluster's etcd in place (decision 0039). The webhook admits a
// restore by writing its state into an annotation; the reconciler here does
// the rest, one phase after another.

const (
	// AnnotationRestoreSnapshot and AnnotationRestoreConfirm are on a Cluster,
	// for its owner: both the name of the EtcdSnapshot to go back to. The
	// restore starts when the first is set or changed. They may stay.
	AnnotationRestoreSnapshot = "kurnik.run/etcd-restore-snapshot"
	AnnotationRestoreConfirm  = "kurnik.run/etcd-restore-confirm"
	// AnnotationEtcdRestore holds the state of the restore under way. Only the
	// platform writes it.
	AnnotationEtcdRestore = "kurnik.run/etcd-restore-state"

	// ConditionEtcdRestore is on a Cluster from its first restore on: Unknown
	// with the phase as its reason while one is under way.
	ConditionEtcdRestore = "EtcdRestore"
	ReasonRestored       = "Restored"
	ReasonNotRestored    = "NotRestored"

	// RestoreSecretSuffix and the cluster's name name the Secret whose script
	// runs on a control-plane node before kubeadm (the patch etcd-restore of
	// the cluster classes). Only the operator writes it; tenants have no
	// access to Secrets.
	RestoreSecretSuffix = "-etcd-restore"
	// AnnotationClassRestores is on a ClusterClass that has the patch.
	AnnotationClassRestores = "kurnik.run/etcd-restore"
	keyRestoreScript        = "script"
	noRestore               = "#!/bin/bash\n# No restore of etcd is under way.\nexit 0\n"

	// restoreWorkers is how many clusters are restored at once. The spool
	// volume in config/manager holds that many of maxPrepared.
	restoreWorkers = 2
	restorePoll    = 5 * time.Second
	prepareRetry   = 30 * time.Second
	// prepareFor is how long errors are tried again while nothing has changed
	// in the cluster yet; then the restore is called off.
	prepareFor = 15 * time.Minute
	// saveFor bounds the wait for the snapshot of the present state: that of a
	// slow cluster is begun twice and may wait for two other slow ones.
	saveFor = quickTime + 3*snapshotTime + 2*time.Minute
	// askAfter is when a restore stops waiting for a cluster that is dead. It
	// asks for askFor only, not all the time until saveFor: that would be many
	// more chances to take a short silence for death.
	askAfter = snapshotTime + time.Minute
	askFor   = time.Minute
	// downloadFor is the longest S3 allows. The object is deleted long before.
	downloadFor = 7 * 24 * time.Hour

	// maxPrepared bounds what waits in the spool volume for a new node.
	maxPrepared = maxArchive + maxArchive/4

	csiDriver = "csi.proxmox.sinextra.dev"
	// maxListed is how many volumes a message names.
	maxListed = 10

	// cleanFor and maxCleaned bound a round's deletion of nodes in a cluster
	// that may answer as slowly as it likes: other restores wait for it.
	cleanFor   = 10 * time.Second
	maxCleaned = 50
	// stuckFor is how long a step may take before the message says what to
	// do about it.
	stuckFor = 20 * time.Minute

	// annotationSigned is when the gateway's address of the snapshot was
	// signed.
	annotationSigned = "kurnik.run/signed"
)

// EtcdRestorePhase is a step of a restore.
type EtcdRestorePhase string

const (
	// RestoreSaving takes a snapshot of the present state, if etcd answers.
	// Nothing has changed yet and the restore can be called off.
	RestoreSaving EtcdRestorePhase = "SavingPresentState"
	// RestorePreparing opens the snapshot and lays it out for the new node.
	// The restore can still be called off.
	RestorePreparing EtcdRestorePhase = "PreparingSnapshot"
	// RestoreRemoving deletes the old control plane.
	RestoreRemoving EtcdRestorePhase = "RemovingControlPlane"
	// RestoreStarting waits for the new control plane's first node.
	RestoreStarting EtcdRestorePhase = "StartingControlPlane"
	// RestoreCompleting waits for its other nodes.
	RestoreCompleting EtcdRestorePhase = "CompletingControlPlane"
)

// EtcdRestore is the state of a restore.
type EtcdRestore struct {
	// Snapshot is the name of the EtcdSnapshot, and Time when it was taken.
	Snapshot string           `json:"snapshot"`
	Time     metav1.Time      `json:"time"`
	Phase    EtcdRestorePhase `json:"phase"`
	// Started is when the restore began, Since when the phase did.
	Started metav1.Time `json:"started"`
	Since   metav1.Time `json:"since"`
	// WithoutCopy says that there will be no snapshot of the present state,
	// which its owner has confirmed.
	WithoutCopy bool `json:"withoutCopy,omitempty"`
	// Again says that this restore took the place of one that had removed
	// the control plane already: there is no way back from it.
	Again bool `json:"again,omitempty"`
	// Replaced is the restore whose place this one took, if that had brought
	// the cluster's API back: it goes on when this one cannot be prepared.
	Replaced *EtcdRestore `json:"replaced,omitempty"`
}

// Cancellable tells whether the restore has not changed the cluster yet.
func (m EtcdRestore) Cancellable() bool {
	return !m.Again && (m.Phase == RestoreSaving || m.Phase == RestorePreparing)
}

// Write puts the restore into the cluster's annotation.
func (m EtcdRestore) Write(c *unstructured.Unstructured) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ann := c.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[AnnotationEtcdRestore] = string(b)
	c.SetAnnotations(ann)
	return nil
}

// ReadEtcdRestore returns the cluster's restore, or nil when there is none.
func ReadEtcdRestore(c *unstructured.Unstructured) (*EtcdRestore, error) {
	s, found := c.GetAnnotations()[AnnotationEtcdRestore]
	if !found {
		return nil, nil
	}
	m := &EtcdRestore{}
	if err := json.Unmarshal([]byte(s), m); err != nil {
		return nil, fmt.Errorf("annotation %s of cluster %s: %w", AnnotationEtcdRestore, c.GetName(), err)
	}
	return m, nil
}

// calledOff ends a restore before anything has changed. Its text is for the
// cluster's owner.
type calledOff string

func (e calledOff) Error() string { return string(e) }

// EtcdRestoreReconciler carries out the restores of clusters.
type EtcdRestoreReconciler struct {
	client.Client
	// Live reads past the cache: the new control plane must not start before
	// the old one is really gone.
	Live     client.Reader
	Recorder record.EventRecorder
	// Backups has the store, the tenants' keys and the access to clusters.
	Backups *EtcdBackupReconciler

	// The tests replace these.
	Answers    func(context.Context, *rest.Config) error
	Nodes      func(context.Context, *rest.Config) ([]etcdsnapshot.Node, error)
	DeleteNode func(context.Context, *rest.Config, etcdsnapshot.Node) error
	Volumes    func(ctx context.Context, config *rest.Config, driver string) ([]string, error)
	// Disks lists the cluster's volumes on Proxmox.
	Disks func(ctx context.Context, c *unstructured.Unstructured) ([]string, error)
}

// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kubeadmcontrolplanes/status,verbs=patch
// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=clusterresourcesetbindings,verbs=delete

// Reconcile does the next step of a restore. Every round does all of the
// phase's work again, which changes nothing where it is done already.
func (r *EtcdRestoreReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &unstructured.Unstructured{}
	c.SetGroupVersionKind(gvkCluster)
	if err := r.Get(ctx, req.NamespacedName, c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	m, err := ReadEtcdRestore(c)
	if err != nil || m == nil || !c.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, err // a cluster being deleted is released by the ClusterReconciler
	}
	if m.Cancellable() && c.GetAnnotations()[AnnotationRestoreSnapshot] != m.Snapshot {
		return ctrl.Result{}, r.callOff(ctx, c, m, "it was cancelled")
	}
	if clusterPaused(c) {
		return ctrl.Result{RequeueAfter: restorePoll}, r.show(ctx, c, m, "the cluster is paused; the restore goes on when spec.paused is removed")
	}
	var waiting string
	switch m.Phase {
	case RestoreSaving:
		waiting, err = r.save(ctx, c, m)
	case RestorePreparing:
		return r.prepare(ctx, c, m)
	case RestoreRemoving:
		waiting, err = r.remove(ctx, c, m)
	case RestoreStarting:
		waiting, err = r.start(ctx, c, m)
	case RestoreCompleting:
		waiting, err = r.complete(ctx, c, m)
	default:
		err = fmt.Errorf("unknown phase %q", m.Phase)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("restoring cluster %s: %w", c.GetName(), err)
	}
	if waiting == "" {
		return ctrl.Result{}, nil // the update that ended the phase starts the next one
	}
	return ctrl.Result{RequeueAfter: restorePoll}, r.show(ctx, c, m, waiting)
}

// WithoutCopy says why a restore of the cluster would begin without a snapshot
// of its present state, or "". The webhook puts it before the owner.
func WithoutCopy(c *unstructured.Unstructured) string {
	cond := meta.FindStatusCondition(clusterConditions(c), ConditionEtcdBackup)
	switch {
	case cond == nil || !initialised(c):
		return "backups of this cluster have not begun"
	case cond.Reason == ReasonBackupQuota:
		return "the tenant's quota for backups is used up"
	case slices.Contains(backupsOff, cond.Reason):
		return "this cluster has no backups now (its condition " + ConditionEtcdBackup + " says why)"
	}
	return ""
}

// save waits for the snapshot of the present state, which the
// EtcdBackupReconciler takes. A cluster whose etcd does not answer is restored
// without it, and so is one whose owner knows that there will be none. In
// all other cases the restore is called off.
func (r *EtcdRestoreReconciler) save(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (string, error) {
	saved, err := r.saved(ctx, c, m)
	if err != nil {
		return "", err
	}
	if saved == "" && !m.WithoutCopy {
		failed := r.Backups.failedSince(c, etcdarchive.ReasonRestore, m.Started.Time)
		waited := time.Since(m.Since.Time)
		const waits = "a snapshot of the present state is taken first, if etcd still answers"
		if !failed && (waited < askAfter || waited >= askAfter+askFor && waited < saveFor) {
			return waits, nil
		}
		dead, err := r.dead(ctx, c)
		if err != nil {
			return "", err
		}
		if !dead && !failed && waited < saveFor {
			return waits, nil
		}
		if !dead {
			return "", r.callOff(ctx, c, m, "etcd answers, but no snapshot of its present state could be stored; the condition "+
				ConditionEtcdBackup+" says why. To restore without one, turn backups off first with annotation "+AnnotationBackupKeep+
				`: "0"`)
		}
	}
	return "", r.enter(ctx, c, m, RestorePreparing)
}

// deadAfter is how many times in a row an API server has to be silent to be
// taken for dead, with probePause in between.
const deadAfter = 4

var probePause = 5 * time.Second

// dead tells whether the cluster's API server, and so perhaps its etcd, is
// silent for longer than a short disturbance.
func (r *EtcdRestoreReconciler) dead(ctx context.Context, c *unstructured.Unstructured) (bool, error) {
	if _, err := r.Backups.workloadConfig(ctx, c); err != nil {
		return false, err // that says nothing about the cluster
	}
	for i := range deadAfter {
		if i > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(probePause):
			}
		}
		if r.answers(ctx, c) == nil {
			return false, nil
		}
	}
	return true, nil
}

// answers asks the cluster's API server whether it is ready, for which etcd
// must be.
func (r *EtcdRestoreReconciler) answers(ctx context.Context, c *unstructured.Unstructured) error {
	config, err := r.Backups.workloadConfig(ctx, c)
	if err != nil {
		return err
	}
	ask := r.Answers
	if ask == nil {
		ask = etcdsnapshot.Ready
	}
	return ask(ctx, config)
}

// saved is the name of the snapshot taken before this restore, or "".
func (r *EtcdRestoreReconciler) saved(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (string, error) {
	var l kurnikv1.EtcdSnapshotList
	if err := r.List(ctx, &l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return "", err
	}
	for _, s := range l.Items {
		if s.Spec.ClusterUID == string(c.GetUID()) && s.Spec.Reason == etcdarchive.ReasonRestore && !s.Spec.Time.Before(&m.Started) {
			return s.Name, nil
		}
	}
	return "", nil
}

// prepare lays the snapshot out for the new node and ends the phase. What
// fails is tried again for a while, and then the restore is called off: the
// cluster is as it was.
func (r *EtcdRestoreReconciler) prepare(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (ctrl.Result, error) {
	if err := r.show(ctx, c, m, "the snapshot is checked and prepared for the new node"); err != nil {
		return ctrl.Result{}, err
	}
	err := r.layOut(ctx, c, m)
	if err == nil {
		return ctrl.Result{}, r.prepared(ctx, c, m)
	}
	off, final := errors.AsType[calledOff](err)
	if final && !m.Again {
		return ctrl.Result{}, r.callOff(ctx, c, m, string(off))
	}
	logf.FromContext(ctx).Error(errors.New(brief(err)), "the snapshot is not ready for its restore", "cluster", c.GetName())
	if m.Again {
		why := "the operator's log tells the platform's administrator why"
		if final {
			why = string(off)
		}
		if m.Replaced != nil && (final || time.Since(m.Since.Time) > prepareFor) {
			r.Recorder.Eventf(c, corev1.EventTypeWarning, "EtcdNotRestored",
				"The snapshot %s could not be prepared: %s. The restore from %s goes on.", m.Snapshot, why, m.Replaced.Snapshot)
			if err := m.Replaced.Write(c); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.Update(ctx, c)
		}
		return ctrl.Result{RequeueAfter: prepareRetry}, r.show(ctx, c, m, "the snapshot could not be prepared yet: "+why+
			". It is tried again; you can also start the restore of another snapshot")
	}
	if time.Since(m.Since.Time) > prepareFor {
		return ctrl.Result{}, r.callOff(ctx, c, m, "the snapshot could not be prepared; the operator's log tells the platform's administrator why")
	}
	return ctrl.Result{RequeueAfter: prepareRetry}, nil
}

// prepared ends the phase. Laying out a large snapshot takes minutes, in which
// the cluster has changed or the restore was cancelled, so it is read again.
func (r *EtcdRestoreReconciler) prepared(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := r.Live.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
			return client.IgnoreNotFound(err)
		}
		now, err := ReadEtcdRestore(c)
		if err != nil {
			return err
		}
		if now == nil || now.Phase != m.Phase || now.Snapshot != m.Snapshot || !now.Since.Equal(&m.Since) || !c.GetDeletionTimestamp().IsZero() ||
			(m.Cancellable() && c.GetAnnotations()[AnnotationRestoreSnapshot] != m.Snapshot) {
			return nil // that change has its own round
		}
		return r.enter(ctx, c, m, RestoreRemoving)
	})
}

// layOut checks the archive, stores the snapshot encrypted for the new node
// alone, opens the gateway's download and writes the script. A second time it
// does all of it anew.
func (r *EtcdRestoreReconciler) layOut(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) error {
	ctx, cancel := context.WithTimeout(ctx, snapshotTime)
	defer cancel()
	gateway, ca, why, err := gatewayEndpoint(ctx, r.Client)
	if err != nil {
		return err
	}
	if why != "" {
		return calledOff("a new node fetches the snapshot through the monitoring gateway, and this installation has none that is ready (" +
			why + "); the platform's administrator installs it with kurnik monitoring")
	}
	from, err := r.find(ctx, c, m)
	if err != nil {
		return err
	}
	script, err := r.encrypt(ctx, c, from)
	if err != nil {
		return err
	}
	address, err := from.store.Presign(objectOf(from.installation, c), downloadFor)
	if err != nil {
		return err
	}
	token, sum, err := monitoring.NewToken()
	if err != nil {
		return err
	}
	download := downloadSecret(c)
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, download, func() error {
		download.Labels = map[string]string{monitoring.LabelDownload: valueTrue, LabelTenant: c.GetLabels()[LabelTenant],
			LabelClusterNamespace: c.GetNamespace(), LabelClusterName: c.GetName()}
		download.Annotations = map[string]string{annotationSigned: time.Now().UTC().Format(time.RFC3339)}
		download.Data = map[string][]byte{monitoring.KeySHA256: []byte(sum), monitoring.KeyURL: []byte(address),
			monitoring.KeyCA: from.ca}
		return nil
	}); err != nil {
		return err
	}
	return r.writeScript(ctx, c, strings.NewReplacer(append(script, "@SNAPSHOT@", m.Snapshot, "@CA@", strings.TrimSpace(ca),
		"@URL@", gateway+monitoring.DownloadPath, "@TOKEN@", token)...).Replace(restoreScript))
}

// signAgain gives the gateway a new address before the old one expires, for
// a node that waits for days, for example for room on Proxmox.
func (r *EtcdRestoreReconciler) signAgain(ctx context.Context, c *unstructured.Unstructured) error {
	download := downloadSecret(c)
	if err := r.Get(ctx, client.ObjectKeyFromObject(download), download); err != nil {
		return client.IgnoreNotFound(err)
	}
	if at, err := time.Parse(time.RFC3339, download.Annotations[annotationSigned]); err == nil && time.Since(at) < downloadFor/2 {
		return nil
	}
	var settings corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, &settings); err != nil {
		return err
	}
	store, err := r.Backups.openStore(&settings)
	if err != nil {
		return err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return err
	}
	address, err := store.Presign(objectOf(inst.ID, c), downloadFor)
	if err != nil {
		return err
	}
	base := client.MergeFrom(download.DeepCopy())
	metav1.SetMetaDataAnnotation(&download.ObjectMeta, annotationSigned, time.Now().UTC().Format(time.RFC3339))
	download.Data[monitoring.KeyURL] = []byte(address)
	download.Data[monitoring.KeyCA] = settings.Data[KeyStoreCA]
	return r.Patch(ctx, download, base)
}

// archive is a snapshot in the store.
type archive struct {
	installation string
	tenant       *kurnikv1.Tenant
	store        BackupStore
	ca           []byte // of the store's certificate
	snapshot     etcdarchive.Snapshot
}

// find finds the restore's snapshot in the store.
func (r *EtcdRestoreReconciler) find(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (*archive, error) {
	var settings corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, &settings)
	if apierrors.IsNotFound(err) {
		return nil, calledOff("this installation has no store for backups any more")
	}
	if err != nil {
		return nil, err
	}
	a := &archive{ca: settings.Data[KeyStoreCA]}
	if a.store, err = r.Backups.openStore(&settings); err != nil {
		return nil, err
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	a.installation = inst.ID
	if a.tenant, _, err = tenantOfNamespace(ctx, r.Client, c.GetNamespace()); err != nil {
		return nil, err
	}
	owner := etcdarchive.Owner{Installation: inst.ID, Tenant: a.tenant.Name, TenantUID: string(a.tenant.UID)}
	stored, err := listSnapshots(ctx, a.store, owner.TenantPrefix())
	if err != nil {
		return nil, err
	}
	for _, s := range stored {
		if s.Name() == m.Snapshot && s.ClusterUID == string(c.GetUID()) {
			a.snapshot = s
			return a, nil
		}
	}
	return nil, calledOff("the store has no snapshot " + m.Snapshot + " of this cluster any more")
}

// encrypt stores the snapshot for the new node, under a key that only the
// script has. It returns what of the script depends on it.
func (r *EtcdRestoreReconciler) encrypt(ctx context.Context, c *unstructured.Unstructured, from *archive) ([]string, error) {
	id, err := r.Backups.tenantKey(ctx, from.tenant, true)
	if errors.Is(err, errKey) {
		return nil, calledOff(errKey.Error())
	}
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(r.Backups.SpoolDir, "restore-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if err := os.Remove(f.Name()); err != nil {
		return nil, err
	}
	secret := make([]byte, 32+aes.BlockSize)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(secret[:32])
	if err != nil {
		return nil, err
	}
	// Compressed again, it is about as large as the archive.
	out := &limitedWriter{w: f, left: maxPrepared, full: errors.New("the snapshot takes too much room")}
	zw := gzip.NewWriter(cipher.StreamWriter{S: cipher.NewCTR(block, secret[32:]), W: out})
	body, err := from.store.Get(ctx, from.snapshot.Key())
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	manifest, _, err := etcdarchive.Read(body, &limitedWriter{w: zw, left: maxSnapshot, full: errors.New("the snapshot is too large")}, id)
	if err != nil {
		return nil, err
	}
	if manifest.ClusterUID != string(c.GetUID()) {
		return nil, calledOff("the archive " + from.snapshot.Name() + " holds the data of another cluster")
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := from.store.Put(ctx, objectOf(from.installation, c), f, out.n); err != nil {
		return nil, err
	}
	return []string{"@KEY@", hex.EncodeToString(secret[:32]), "@IV@", hex.EncodeToString(secret[32:]),
		"@SHA256@", manifest.SnapshotSHA256, "@REVISION@", strconv.FormatInt(revisionAt(time.Now()), 10)}, nil
}

// revisionAt is the revision of etcd from which a cluster restored now goes
// on. It must be higher than any the cluster has had, or those who watch it
// would miss changes. A number that comes from the time is also higher than
// that of an earlier restore, whichever snapshot either began from: etcd never
// makes a million changes a second.
func revisionAt(now time.Time) int64 { return now.Unix() * 1_000_000 }

//go:embed etcd_restore.sh
var restoreScript string

// objectOf is where a cluster's snapshot waits for its new node.
func objectOf(installation string, c *unstructured.Unstructured) string {
	return downloadsOf(installation) + string(c.GetUID())
}

func downloadsOf(installation string) string { return "etcd-restore/" + installation + "/" }

// downloadSecret is the gateway's side of a cluster's download.
func downloadSecret(c *unstructured.Unstructured) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: CredentialsNamespace, Name: "etcd-restore-" + string(c.GetUID())}}
}

// closeDownload ends the download and makes the script do nothing again. Where
// that is done already it does nothing.
func (r *EtcdRestoreReconciler) closeDownload(ctx context.Context, c *unstructured.Unstructured) error {
	if err := r.Delete(ctx, downloadSecret(c)); apierrors.IsNotFound(err) {
		script := restoreSecret(c, "")
		if err := r.Get(ctx, client.ObjectKeyFromObject(script), script); err == nil && string(script.Data[keyRestoreScript]) == noRestore {
			return nil // what may be left in the store is the sweep's
		}
	} else if err != nil {
		return err
	}
	if err := r.writeScript(ctx, c, noRestore); err != nil {
		return err
	}
	var settings corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: EtcdStoreSecret}, &settings); err != nil {
		return client.IgnoreNotFound(err)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return err
	}
	store, err := r.Backups.openStore(&settings)
	if err == nil {
		err = store.Delete(ctx, objectOf(inst.ID, c))
	}
	if err != nil {
		// Nobody can open it any more, and the sweep deletes it later.
		logf.FromContext(ctx).Error(err, "deleting a snapshot prepared for a restore", "cluster", c.GetName())
	}
	return nil
}

// sweepDownloads deletes what restores have left behind, for example of a
// cluster deleted in the middle of one.
func sweepDownloads(ctx context.Context, cl client.Client, store BackupStore, installation string) error {
	// What is there first: a restore begun after that has nothing in it.
	objects, err := store.List(ctx, downloadsOf(installation), false)
	if err != nil {
		return err
	}
	var secrets corev1.SecretList
	if err := cl.List(ctx, &secrets, client.InNamespace(CredentialsNamespace), client.MatchingLabels{monitoring.LabelDownload: valueTrue}); err != nil {
		return err
	}
	clusters := &unstructured.UnstructuredList{}
	clusters.SetGroupVersionKind(gvkCluster)
	if err := cl.List(ctx, clusters); err != nil {
		return err
	}
	wanted := map[string]bool{}
	for i := range clusters.Items {
		if _, restoring := clusters.Items[i].GetAnnotations()[AnnotationEtcdRestore]; restoring {
			wanted[objectOf(installation, &clusters.Items[i])] = true
			wanted[downloadSecret(&clusters.Items[i]).Name] = true
		}
	}
	for _, o := range objects {
		if !wanted[o.Key] {
			if err := store.Delete(ctx, o.Key); err != nil {
				return err
			}
		}
	}
	for i := range secrets.Items {
		if !wanted[secrets.Items[i].Name] {
			if err := client.IgnoreNotFound(cl.Delete(ctx, &secrets.Items[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	annotationNoDrain     = "machine.cluster.x-k8s.io/exclude-node-draining"
	annotationNoDetach    = "machine.cluster.x-k8s.io/exclude-wait-for-node-volume-detach"
	annotationAllowDelete = "kurnik.run/allow-part-delete"
	// annotationEtcdHook makes Cluster API wait until the KubeadmControlPlane
	// has taken the machine out of etcd, which here will never be.
	annotationEtcdHook = "pre-terminate.delete.hook.machine.cluster.x-k8s.io/kcp-cleanup"
)

// remove deletes the control plane's machines. The next phase begins only
// when all are gone: two control planes with the same address and names must
// never run.
func (r *EtcdRestoreReconciler) remove(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (string, error) {
	planes, err := r.parts().partsOf(ctx, c, gvkControlPlane)
	if err != nil {
		return "", err
	}
	// Held, it makes no machine in place of those that go.
	if err := r.parts().hold(ctx, planes); err != nil {
		return "", err
	}
	machines, err := r.controlPlaneMachines(ctx, c)
	if err != nil {
		return "", err
	}
	if len(machines) == 0 {
		return "", r.enter(ctx, c, m, RestoreStarting)
	}
	names := make([]string, 0, len(machines))
	for _, o := range machines {
		names = append(names, o.GetName())
		base := client.MergeFrom(o.DeepCopy())
		ann := o.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		_, hook := ann[annotationEtcdHook]
		if hook || ann[annotationAllowDelete] != valueTrue {
			delete(ann, annotationEtcdHook)
			ann[annotationNoDrain], ann[annotationNoDetach], ann[annotationAllowDelete] = valueTrue, valueTrue, valueTrue
			o.SetAnnotations(ann)
			if err := client.IgnoreNotFound(r.Patch(ctx, o, base)); err != nil {
				return "", err
			}
		}
		if o.GetDeletionTimestamp().IsZero() {
			uid := o.GetUID()
			if err := client.IgnoreNotFound(r.Delete(ctx, o, client.Preconditions{UID: &uid})); err != nil {
				return "", err
			}
		}
	}
	slices.Sort(names)
	msg := "the old control plane is being removed; waiting for " + strings.Join(names, ", ")
	if time.Since(m.Since.Time) > stuckFor {
		msg += ". Proxmox has not deleted their VMs yet. If their host is down, the platform's administrator brings it back, " +
			"or makes sure that it stays off and deletes the VMs"
	}
	return msg, nil
}

func (r *EtcdRestoreReconciler) parts() *ClusterReconciler {
	return &ClusterReconciler{Client: r.Client, Recorder: r.Recorder}
}

// machines lists the cluster's machines as they are now.
func (r *EtcdRestoreReconciler) machines(ctx context.Context, c *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(gvkMachine)
	if err := r.Live.List(ctx, l, client.InNamespace(c.GetNamespace()), client.MatchingLabels{LabelClusterName: c.GetName()}); err != nil {
		return nil, err
	}
	out := make([]*unstructured.Unstructured, 0, len(l.Items))
	for i := range l.Items {
		out = append(out, &l.Items[i])
	}
	return out, nil
}

func (r *EtcdRestoreReconciler) controlPlaneMachines(ctx context.Context, c *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	all, err := r.machines(ctx, c)
	return slices.DeleteFunc(all, func(m *unstructured.Unstructured) bool {
		_, controlPlane := m.GetLabels()[labelCAPIControlPlane]
		return !controlPlane
	}), err
}

// start has Cluster API begin the control plane anew and waits until the
// restored API answers. Then it deletes the Nodes that came back without
// their machines, so that their pods move at once.
func (r *EtcdRestoreReconciler) start(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (string, error) {
	machines, err := r.controlPlaneMachines(ctx, c)
	if err != nil {
		return "", err
	}
	begun := slices.ContainsFunc(machines, func(o *unstructured.Unstructured) bool {
		name, _, _ := unstructured.NestedString(o.Object, "spec", "bootstrap", "dataSecretName")
		return name != ""
	})
	planes, err := r.parts().partsOf(ctx, c, gvkControlPlane)
	if err != nil {
		return "", err
	}
	if !begun {
		// "Initialised" again and again until the node's kubeadm is known to
		// be init: a controller may still write back what it had read before.
		if err := r.uninitialise(ctx, c, planes); err != nil {
			return "", err
		}
	}
	for _, p := range planes {
		if err := r.parts().letGo(ctx, p); err != nil {
			return "", err
		}
	}
	if !begun {
		return "the new control plane's first node is being made", nil
	}
	if err := r.answers(ctx, c); err != nil {
		logf.FromContext(ctx).V(1).Info("the restored cluster does not answer yet", "cluster", c.GetName(), "error", brief(err))
		msg := "the new control plane's first node restores etcd; waiting for the cluster's API"
		if time.Since(m.Since.Time) > stuckFor {
			msg += ". " + restoreAgain
		}
		return msg, r.signAgain(ctx, c)
	}
	r.cleanNodes(ctx, c)
	if err := r.applyAgain(ctx, c); err != nil {
		return "", err
	}
	// The script and the download stay until the next phase is written: until
	// then a lost node makes the control plane begin anew, and without them it
	// would begin empty.
	return "", r.enter(ctx, c, m, RestoreCompleting)
}

// restoreAgain is the way on when a new control plane does not come up.
const restoreAgain = "If its node was lost or cannot start, restore the snapshot again: remove annotation " +
	AnnotationRestoreSnapshot + ", then start the restore as before"

// uninitialise takes back that the control plane was initialised. Only then
// does Cluster API run kubeadm init again.
func (r *EtcdRestoreReconciler) uninitialise(ctx context.Context, c *unstructured.Unstructured, planes []*unstructured.Unstructured) error {
	for _, p := range planes {
		if !initialised(p) {
			continue
		}
		base := client.MergeFrom(p.DeepCopy())
		_ = unstructured.SetNestedField(p.Object, false, "status", "initialization", "controlPlaneInitialized")
		if err := r.Status().Patch(ctx, p, base); err != nil {
			return err
		}
	}
	conds := clusterConditions(c)
	const condition = "ControlPlaneInitialized"
	if !initialised(c) && !meta.IsStatusConditionTrue(conds, condition) {
		return nil
	}
	_ = unstructured.SetNestedField(c.Object, false, "status", "initialization", "controlPlaneInitialized")
	meta.SetStatusCondition(&conds, metav1.Condition{Type: condition, Status: metav1.ConditionFalse, Reason: "NotInitialized",
		Message: "The control plane starts anew from a snapshot of etcd", ObservedGeneration: c.GetGeneration()})
	if err := setClusterConditions(c, conds); err != nil {
		return err
	}
	return r.Status().Update(ctx, c)
}

// applyAgain has Cluster API apply what kurnik gives every cluster once more:
// the owners' and the autoscaler's rights and the credential for metrics have
// gone back in time with the rest. Cluster API makes the record of what it has
// applied anew.
func (r *EtcdRestoreReconciler) applyAgain(ctx context.Context, c *unstructured.Unstructured) error {
	return client.IgnoreNotFound(r.Delete(ctx, appliedRecord(c)))
}

// appliedRecord is Cluster API's record of the manifests applied in a cluster.
func appliedRecord(c *unstructured.Unstructured) *unstructured.Unstructured {
	applied := &unstructured.Unstructured{}
	applied.SetGroupVersionKind(schema.GroupVersionKind{Group: gvkClusterResourceSet.Group, Version: gvkClusterResourceSet.Version,
		Kind: "ClusterResourceSetBinding"})
	applied.SetNamespace(c.GetNamespace())
	applied.SetName(c.GetName())
	return applied
}

// cleanNodes deletes lost nodes and tells whether all are gone. The restore
// does not depend on it: the cluster may refuse it, for example by a policy.
func (r *EtcdRestoreReconciler) cleanNodes(ctx context.Context, c *unstructured.Unstructured) bool {
	ctx, cancel := context.WithTimeout(ctx, cleanFor)
	defer cancel()
	left, err := r.deleteLostNodes(ctx, c)
	if err != nil {
		logf.FromContext(ctx).Info("nodes that came back with the snapshot are not all deleted", "cluster", c.GetName(), "error", brief(err))
	}
	return err == nil && !left
}

// deleteLostNodes deletes the cluster's Nodes whose machines are gone, and
// tells whether some are left for the next round.
func (r *EtcdRestoreReconciler) deleteLostNodes(ctx context.Context, c *unstructured.Unstructured) (left bool, err error) {
	config, err := r.Backups.workloadConfig(ctx, c)
	if err != nil {
		return false, err
	}
	list, del := r.Nodes, r.DeleteNode
	if list == nil {
		list, del = etcdsnapshot.Nodes, etcdsnapshot.DeleteNode
	}
	nodes, err := list(ctx, config)
	if err != nil {
		return false, err
	}
	// The machines after the nodes, so that no node's machine is missed.
	machines, err := r.machines(ctx, c)
	if err != nil {
		return false, err
	}
	deleted := 0
	alive := map[string]bool{}
	for _, m := range machines {
		alive[m.GetName()] = true
	}
	for _, n := range nodes {
		if a := n.Annotations; a.Cluster != c.GetName() || a.Namespace != c.GetNamespace() || a.Machine == "" || alive[a.Machine] {
			continue
		}
		if deleted == maxCleaned {
			return true, nil
		}
		if derr := del(ctx, config, n); derr != nil {
			err = derr // the others may still go
			if ctx.Err() != nil {
				return true, err
			}
			continue
		}
		deleted++
		logf.FromContext(ctx).Info("deleted a node that came back with the snapshot", "cluster", c.GetName(), "node", n.Name)
	}
	return false, err
}

// complete waits for the rest of the control plane and ends the restore.
func (r *EtcdRestoreReconciler) complete(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore) (string, error) {
	if err := r.closeDownload(ctx, c); err != nil {
		return "", err
	}
	planes, err := r.parts().partsOf(ctx, c, gvkControlPlane)
	if err != nil {
		return "", err
	}
	clean := r.cleanNodes(ctx, c)
	for _, p := range planes {
		if !initialised(p) || !replaced(p) {
			msg := fmt.Sprintf("etcd is restored; %d of %d control-plane nodes are ready",
				min(statusCount(p, "availableReplicas"), specReplicas(p)), specReplicas(p))
			if time.Since(m.Since.Time) > stuckFor {
				msg += ". " + restoreAgain
			}
			return msg, nil
		}
	}
	msg := fmt.Sprintf("The cluster went back to its state of %s (snapshot %s). Workers made since then are being replaced.", clock(m.Time), m.Snapshot)
	saved, err := r.saved(ctx, c, m)
	if err != nil {
		return "", err
	}
	if saved != "" {
		msg += " Its state before the restore is in the snapshot " + saved + "."
	} else {
		msg += " There is no snapshot of its state before the restore."
	}
	if !clean {
		msg += " Some nodes whose machines are gone could not be deleted; kubectl get nodes shows them as NotReady."
	}
	volumes, err := r.compareVolumes(ctx, c)
	if err != nil {
		logf.FromContext(ctx).Error(errors.New(brief(err)), "comparing a restored cluster's volumes", "cluster", c.GetName())
		volumes = " Its volumes could not be compared with the disks on Proxmox; the operator's log tells the administrator why."
	}
	if err := r.end(ctx, c, metav1.ConditionTrue, ReasonRestored, msg+volumes); err != nil {
		return "", err
	}
	r.Recorder.Event(c, corev1.EventTypeNormal, "EtcdRestored", msg+volumes)
	return "", nil
}

func clock(t metav1.Time) string { return t.UTC().Format("2006-01-02 15:04 MST") }

// compareVolumes says which disks have no PersistentVolume since the cluster
// went back in time, and which PersistentVolumes have no disk.
func (r *EtcdRestoreReconciler) compareVolumes(ctx context.Context, c *unstructured.Unstructured) (string, error) {
	disks, volumes := r.Disks, r.Volumes
	if disks == nil {
		disks, volumes = r.disks, etcdsnapshot.Volumes
	}
	config, err := r.Backups.workloadConfig(ctx, c)
	if err != nil {
		return "", err
	}
	// The cluster runs and may make or delete volumes meanwhile: a disk made
	// after the first list is not taken for forgotten, one made before the
	// second not for lost.
	before, err := disks(ctx, c)
	if err != nil {
		return "", err
	}
	known, err := volumes(ctx, config, csiDriver)
	if err != nil {
		return "", err
	}
	after, err := disks(ctx, c)
	if err != nil {
		return "", err
	}
	for i, v := range known {
		_, known[i], _ = strings.Cut(v, "/") // without the region
	}
	var msg string
	if left := without(before, known); len(left) > 0 {
		msg += " Disks made since the snapshot, which the cluster no longer knows and kurnik deletes only with the cluster: " + listed(left) + "."
	}
	if lost := without(known, after); len(lost) > 0 {
		msg += " Volumes whose disks were deleted since the snapshot, so pods that use them do not start: " + listed(lost) + "."
	}
	return msg, nil
}

func without(all, known []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(v string) bool { return slices.Contains(known, v) })
}

// listed names some volumes. What a tenant's PersistentVolume says is cut
// short.
func listed(volumes []string) string {
	slices.Sort(volumes)
	more := ""
	if n := len(volumes) - maxListed; n > 0 {
		volumes, more = volumes[:maxListed], " and "+strconv.Itoa(n)+" more"
	}
	names := make([]string, 0, len(volumes))
	for _, v := range volumes {
		if len(v) > 150 {
			v = strings.ToValidUTF8(v[:150], "") + "..."
		}
		names = append(names, printable(v))
	}
	return strings.Join(names, ", ") + more
}

// printable is for text that ends in a terminal: no control characters.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

// disks lists the cluster's volumes on Proxmox. As when a cluster is deleted,
// only the Tenant and the ProxmoxEnvironment say where to look.
func (r *EtcdRestoreReconciler) disks(ctx context.Context, c *unstructured.Unstructured) ([]string, error) {
	t, env, err := tenantOfNamespace(ctx, r.Client, c.GetNamespace())
	if err != nil {
		return nil, err
	}
	vmid, _ := strconv.Atoi(c.GetAnnotations()[AnnotationControllerVMID])
	if cr := t.Status.Proxmox.ControllerVMIDs; cr == nil || vmid < cr.Start || vmid > cr.End {
		return nil, fmt.Errorf("controller VMID %d is not one of tenant %s's", vmid, t.Name)
	}
	inst, err := readInstallation(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	px, err := platformClient(ctx, r.Client, inst, env, nil)
	if err != nil {
		return nil, err
	}
	disks, err := px.OwnedVolumes(ctx, searchedNodes(t, env), searchedStorages(t, env), vmid)
	if err != nil {
		return nil, err
	}
	taken, err := volumesIn(ctx, r.Client, c)
	for i := range taken {
		disks = append(disks, handleOf("", &taken[i])[1:])
	}
	return disks, err
}

// enter writes the next phase.
func (r *EtcdRestoreReconciler) enter(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore, next EtcdRestorePhase) error {
	n := *m
	n.Phase, n.Since = next, metav1.Now()
	if err := n.Write(c); err != nil {
		return err
	}
	if err := r.Update(ctx, c); err != nil {
		return err
	}
	r.Recorder.Eventf(c, corev1.EventTypeNormal, string(next), "Restoring etcd from the snapshot %s", m.Snapshot)
	return nil
}

// callOff ends a restore that has not changed the cluster.
func (r *EtcdRestoreReconciler) callOff(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore, why string) error {
	if err := r.closeDownload(ctx, c); err != nil {
		return err
	}
	msg := fmt.Sprintf("The cluster was not restored from the snapshot %s and is as it was: %s.", m.Snapshot, strings.TrimSuffix(why, "."))
	if err := r.end(ctx, c, metav1.ConditionFalse, ReasonNotRestored, msg); err != nil {
		return err
	}
	r.Recorder.Event(c, corev1.EventTypeWarning, "EtcdNotRestored", msg)
	return nil
}

// end writes the restore's result, then removes its state, so that a restart
// in between only repeats it.
func (r *EtcdRestoreReconciler) end(ctx context.Context, c *unstructured.Unstructured, status metav1.ConditionStatus, reason, msg string) error {
	if err := r.condition(ctx, c, status, reason, msg); err != nil {
		return err
	}
	ann := c.GetAnnotations()
	delete(ann, AnnotationEtcdRestore)
	c.SetAnnotations(ann)
	return r.Update(ctx, c)
}

// show writes what the restore is doing into its condition. Cluster API
// writes this status too; after a conflict the next round tries again.
func (r *EtcdRestoreReconciler) show(ctx context.Context, c *unstructured.Unstructured, m *EtcdRestore, msg string) error {
	return ignoreConflict(r.condition(ctx, c, metav1.ConditionUnknown, string(m.Phase),
		fmt.Sprintf("Restoring etcd from the snapshot %s: %s", m.Snapshot, msg)))
}

func (r *EtcdRestoreReconciler) condition(ctx context.Context, c *unstructured.Unstructured, status metav1.ConditionStatus, reason, msg string) error {
	conds := clusterConditions(c)
	if !meta.SetStatusCondition(&conds, metav1.Condition{Type: ConditionEtcdRestore, Status: status, Reason: reason, Message: msg,
		ObservedGeneration: c.GetGeneration()}) {
		return nil
	}
	s := c.DeepCopy()
	if err := setClusterConditions(s, conds); err != nil {
		return err
	}
	if err := r.Status().Update(ctx, s); err != nil {
		return err
	}
	c.SetResourceVersion(s.GetResourceVersion())
	c.Object["status"] = s.Object["status"]
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *EtcdRestoreReconciler) SetupWithManager(mgr ctrl.Manager) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvkCluster)
	restoring := predicate.NewPredicateFuncs(func(o client.Object) bool {
		_, found := o.GetAnnotations()[AnnotationEtcdRestore]
		return found
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(u, builder.WithPredicates(restoring, predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		WithOptions(controller.Options{MaxConcurrentReconciles: restoreWorkers}).
		Named("etcd-restore").
		Complete(r)
}

// releaseRestoring lets a cluster be deleted in the middle of a restore:
// Cluster API deletes nothing that is paused.
func (r *ClusterReconciler) releaseRestoring(ctx context.Context, c *unstructured.Unstructured) error {
	if _, restoring := c.GetAnnotations()[AnnotationEtcdRestore]; !restoring {
		return nil
	}
	planes, err := r.partsOf(ctx, c, gvkControlPlane)
	if err != nil {
		return err
	}
	for _, p := range planes {
		if err := r.letGo(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// failedSince tells whether a snapshot of the cluster that was to be taken
// for this reason has failed since then.
func (r *EtcdBackupReconciler) failedSince(c *unstructured.Unstructured, before string, since time.Time) bool {
	f, failed := r.failure(backedUpCluster{Unstructured: c})
	return failed && f.before == before && !f.retry.Add(-f.wait).Before(since)
}

func restoreSecret(c *unstructured.Unstructured, script string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: c.GetNamespace(), Name: c.GetName() + RestoreSecretSuffix,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: gvkCluster.GroupVersion().String(), Kind: kindCluster,
			Name: c.GetName(), UID: c.GetUID()}}}, Data: map[string][]byte{keyRestoreScript: []byte(script)}}
}

// ensureRestoreScript makes the Secret with a script that does nothing. A
// node of a class with the patch gets no bootstrap data without the Secret,
// so it has to be there before the cluster's first node.
func (r *ClusterReconciler) ensureRestoreScript(ctx context.Context, c *unstructured.Unstructured) error {
	return client.IgnoreAlreadyExists(r.Create(ctx, restoreSecret(c, noRestore)))
}

func (r *EtcdRestoreReconciler) writeScript(ctx context.Context, c *unstructured.Unstructured, script string) error {
	s := restoreSecret(c, script)
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		s.Data = map[string][]byte{keyRestoreScript: []byte(script)}
		return nil
	})
	return err
}
