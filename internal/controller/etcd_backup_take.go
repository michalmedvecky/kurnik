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
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
)

const (
	// backupWorkers is how many tenants have a snapshot taken at once. The
	// spool volume in config/manager holds that many archives.
	backupWorkers = 2
	// maxSnapshot bounds the database and maxArchive what comes of it. etcd's
	// own default limit is 2 GiB, and it compresses well.
	maxSnapshot = 8 * gib
	maxArchive  = 2 * gib
	// snapshotTime bounds one snapshot with its upload.
	snapshotTime = 10 * time.Minute
	// quickTime is how long a cluster has to send its etcd before it is slow,
	// and slowPoll how often a slow one asks for the place there is for such.
	quickTime = 2 * time.Minute
	slowPoll  = 30 * time.Second
	// slowTurnKept is how long a tenant that does not ask again keeps its turn:
	// it may wait for a worker, or be busy with another of its clusters.
	slowTurnKept = 30 * time.Minute

	// backupKeyPrefix and the tenant's UID name the Secret, in the system
	// namespace, with the key that opens the tenant's snapshots.
	backupKeyPrefix = "etcd-backup-key-"
	keyIdentity     = "identity"
)

// snapshot takes one snapshot of a cluster and stores it. After errSlow the
// cluster is known as slow and its turn comes again.
func (r *EtcdBackupReconciler) snapshot(ctx context.Context, b *tenantBackups, c backedUpCluster, reason string) (etcdarchive.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, snapshotTime)
	defer cancel()
	begun := false
	defer func() {
		if !begun {
			r.passTurn(b.tenant.UID)
		}
	}()
	s := etcdarchive.Snapshot{Owner: b.owner, Time: r.now().UTC().Truncate(time.Second), Reason: reason,
		KubernetesVersion: c.running, Class: runningClass(c.Unstructured)}
	s.Cluster, s.ClusterUID = c.GetName(), string(c.GetUID())
	// The time is in the EtcdSnapshot's name, so no two may have the same.
	for slices.ContainsFunc(b.stored, func(o etcdarchive.Snapshot) bool { return o.Name() == s.Name() }) {
		s.Time = s.Time.Add(time.Second)
	}
	room := backupQuota(b.tenant) - b.used()
	if room <= 0 {
		return s, errQuota
	}
	config, err := r.workloadConfig(ctx, c.Unstructured)
	if err != nil {
		return s, err
	}
	pki, err := r.clusterPKI(ctx, c.Unstructured)
	if err != nil {
		return s, err
	}
	recipients, err := r.recipients(ctx, b)
	if err != nil {
		return s, err
	}
	f, err := os.CreateTemp(r.SpoolDir, "etcd-*")
	if err != nil {
		return s, err
	}
	defer func() { _ = f.Close() }()
	// Without a name the file is gone with this process, whatever happens.
	if err := os.Remove(f.Name()); err != nil {
		return s, err
	}
	out := &limitedWriter{w: f, left: room, full: errQuota}
	if room > maxArchive {
		out.left, out.full = maxArchive, fmt.Errorf("the snapshot takes more than %d GiB, the most kurnik can store", maxArchive/gib)
	}
	take := r.Take
	if take == nil {
		take = etcdsnapshot.Take
	}
	limit, done, err := r.beginTake(b.tenant.UID, c)
	if err != nil {
		return s, err
	}
	begun = true
	began := time.Now()
	taken := sync.OnceFunc(func() { done(time.Since(began) >= quickTime) })
	defer taken() // also after a panic
	// Without its upload, whose time is the store's and not the tenant's.
	taking, stop := context.WithTimeout(ctx, limit)
	defer stop()
	manifest := etcdarchive.Manifest{Created: s.Time, Installation: s.Installation, Tenant: s.Tenant, Cluster: s.Cluster,
		ClusterUID: s.ClusterUID, Class: s.Class, KubernetesVersion: s.KubernetesVersion}
	err = etcdarchive.Write(out, manifest, pki, recipients, func(w io.Writer, m *etcdarchive.Manifest) error {
		info, err := take(taking, config, etcdsnapshot.CA{Certificate: pki["etcd/ca.crt"], Key: pki["etcd/ca.key"]}, maxSnapshot, w)
		m.EtcdVersion, m.Revision = info.Version, info.Revision
		return err
	})
	taken()
	if err != nil && limit < snapshotTime && taking.Err() != nil && ctx.Err() == nil {
		return s, errSlow
	}
	if err != nil {
		return s, err
	}
	s.Size = out.n
	if err := b.store.Put(ctx, s.Key(), f, s.Size); err != nil {
		return s, fmt.Errorf("%w: %w", errStore, err)
	}
	logf.FromContext(ctx).Info("stored a snapshot of the cluster's etcd", "cluster", c.GetName(), "reason", reason, "bytes", s.Size)
	return s, nil
}

// limitedWriter counts what it passes on, and fails with full when it would
// be more than left.
type limitedWriter struct {
	w       io.Writer
	n, left int64
	full    error
}

func (l *limitedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > l.left {
		return 0, l.full
	}
	n, err := l.w.Write(b)
	l.n, l.left = l.n+int64(n), l.left-int64(n)
	return n, err
}

// runningClass is the class release the cluster's nodes are of.
func runningClass(c *unstructured.Unstructured) string {
	if m, err := ReadClassMove(c); err == nil && m != nil && len(m.From) > 0 {
		return m.From[len(m.From)-1]
	}
	class, _, _ := unstructured.NestedString(c.Object, "spec", "topology", "classRef", "name")
	return class
}

// workloadConfig is the operator's own access to a workload cluster. Only
// certificates are taken from the kubeconfig: a kubeconfig can also name
// files and programs of the host that reads it.
func (r *EtcdBackupReconciler) workloadConfig(ctx context.Context, c *unstructured.Unstructured) (*rest.Config, error) {
	return workloadConfig(ctx, r.Client, c)
}

func workloadConfig(ctx context.Context, r client.Reader, c *unstructured.Unstructured) (*rest.Config, error) {
	var s corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + "-kubeconfig"}, &s); err != nil {
		return nil, err
	}
	return configFrom(c, s.Data["value"])
}

// configFrom is the access that a kubeconfig of c gives.
func configFrom(c *unstructured.Unstructured, kubeconfig []byte) (*rest.Config, error) {
	host, _, _ := unstructured.NestedString(c.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(c.Object, "spec", "controlPlaneEndpoint", "port")
	kc, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("the cluster's kubeconfig: %w", err)
	}
	current := kc.Contexts[kc.CurrentContext]
	if host == "" || port == 0 || current == nil || kc.Clusters[current.Cluster] == nil || kc.AuthInfos[current.AuthInfo] == nil {
		return nil, errors.New("the cluster has no API address or its kubeconfig is not complete")
	}
	user := kc.AuthInfos[current.AuthInfo]
	return &rest.Config{Host: "https://" + net.JoinHostPort(host, strconv.FormatInt(port, 10)),
		TLSClientConfig: rest.TLSClientConfig{CAData: kc.Clusters[current.Cluster].CertificateAuthorityData,
			CertData: user.ClientCertificateData, KeyData: user.ClientKeyData}}, nil
}

// clusterPKI returns the cluster's CAs, as kubeadm names the files.
func (r *EtcdBackupReconciler) clusterPKI(ctx context.Context, c *unstructured.Unstructured) (map[string][]byte, error) {
	pki := map[string][]byte{}
	for _, f := range []struct{ secret, cert, key string }{
		{"-ca", KeyCA, "ca.key"},
		{"-etcd", "etcd/ca.crt", "etcd/ca.key"},
		{"-proxy", "front-proxy-ca.crt", "front-proxy-ca.key"},
		{"-sa", "sa.pub", "sa.key"},
	} {
		var s corev1.Secret
		if err := r.Get(ctx, client.ObjectKey{Namespace: c.GetNamespace(), Name: c.GetName() + f.secret}, &s); err != nil {
			return nil, fmt.Errorf("the cluster's CAs: %w", err)
		}
		pki[f.cert], pki[f.key] = s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey]
		if len(pki[f.cert]) == 0 || len(pki[f.key]) == 0 {
			return nil, fmt.Errorf("the cluster's CAs: Secret %s has no key", s.Name)
		}
	}
	return pki, nil
}

// recipients are those who can open the tenant's archives: the tenant's key,
// which only the operator has, and the administrator's offline keys.
func (r *EtcdBackupReconciler) recipients(ctx context.Context, b *tenantBackups) ([]age.Recipient, error) {
	id, err := r.tenantKey(ctx, b.tenant, len(b.stored) > 0)
	if err != nil {
		return nil, err
	}
	if len(b.settings.Data[KeyStoreRecipients]) == 0 {
		return []age.Recipient{id.Recipient()}, nil
	}
	admins, err := age.ParsePostQuantumRecipients(bytes.NewReader(b.settings.Data[KeyStoreRecipients]))
	if err != nil {
		return nil, fmt.Errorf("%w: %s in the Secret %s/%s: %w", errStore, KeyStoreRecipients, SystemNamespace, EtcdStoreSecret, err)
	}
	return append(admins, id.Recipient()), nil
}

// tenantKey returns the tenant's key and makes it the first time. It goes
// with the Tenant, and with it all that only this key opens. When there are
// snapshots already, their key is lost and a new one would hide that.
func (r *EtcdBackupReconciler) tenantKey(ctx context.Context, t *kurnikv1.Tenant, stored bool) (*age.HybridIdentity, error) {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: backupKeyPrefix + string(t.UID),
		Labels: map[string]string{LabelTenant: t.Name},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: kurnikv1.GroupVersion.String(), Kind: "Tenant",
			Name: t.Name, UID: t.UID}}}}
	err := r.Get(ctx, client.ObjectKeyFromObject(s), s)
	if apierrors.IsNotFound(err) {
		if stored {
			return nil, errKey
		}
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return nil, err
		}
		s.Data = map[string][]byte{keyIdentity: []byte(id.String())}
		// When the cache is behind, this fails and the next round reads the
		// key: a key is never written over.
		return id, r.Create(ctx, s)
	}
	if err != nil {
		return nil, err
	}
	id, err := age.ParseHybridIdentity(string(s.Data[keyIdentity]))
	if err != nil {
		return nil, fmt.Errorf("the backup key of tenant %s in the Secret %s/%s: %w", t.Name, SystemNamespace, s.Name, err)
	}
	return id, nil
}
