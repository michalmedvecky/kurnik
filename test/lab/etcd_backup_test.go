//go:build lab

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

package lab

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"filippo.io/age"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/etcdarchive"
	"github.com/michalmedvecky/kurnik/internal/objectstore"
)

// backupCheck checks that the cluster's etcd is backed up without anyone
// asking for it, and that what is in the store is this cluster's data and
// opens with the tenant's key (decision 0039).
func (l *lab) backupCheck(cluster string) {
	t := l.t
	t.Helper()
	if l.jsonpath("-n", "kurnik-system", "get", "secret", "kurnik-etcd-store", "--ignore-not-found", "-o", "name") == "" {
		t.Log("the installation has no store for backups; the check is skipped")
		return
	}
	condition := func() string {
		return l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o",
			`jsonpath={range .status.conditions[?(@.type=="EtcdBackup")]}{.status} {.reason}: {.message}{end}`)
	}
	var list kurnikv1.EtcdSnapshotList
	l.eventually("a backup of the cluster's etcd", 5*time.Minute, func() string {
		if err := json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "etcdsnapshots", "-o", "json")), &list); err != nil {
			return err.Error()
		}
		if len(list.Items) == 0 || !strings.HasPrefix(condition(), "True Stored") {
			return fmt.Sprintf("%d snapshots, condition %q", len(list.Items), condition())
		}
		return ""
	})
	first := list.Items[0].Spec
	t.Logf("snapshot %s: %d bytes; %s", list.Items[0].Name, first.SizeBytes, condition())
	uid := l.jsonpath("-n", l.ns, "get", "cluster", cluster, "-o", "jsonpath={.metadata.uid}")
	if first.ClusterName != cluster || first.ClusterUID != uid || first.Reason != etcdarchive.ReasonScheduled {
		t.Errorf("snapshot %+v is not a scheduled one of cluster %s (%s)", first, cluster, uid)
	}

	// The owner sees the snapshots and changes none.
	for verb, want := range map[string]string{"list": "yes", "create": "no", "delete": "no", "patch": "no"} {
		out := l.jsonpath("auth", "can-i", verb, "etcdsnapshots", "-n", l.ns, "--as", "e2e-owner", "--as-group", l.owners)
		if got := out[strings.LastIndex(out, "\n")+1:]; got != want {
			t.Errorf("owner can-i %s etcdsnapshots: %s, want %s", verb, got, want)
		}
	}
	// A schedule that cannot be read is refused, and off is off.
	annotate := func(v string) (string, error) {
		return l.kubectl("", "-n", l.ns, "annotate", "cluster", cluster, "--overwrite", "kurnik.run/etcd-backup-keep="+v,
			"--as", "e2e-owner", "--as-group", l.owners)
	}
	if out, err := annotate("weekly"); err == nil || !strings.Contains(out, "[EtcdBackup]") {
		t.Errorf("a wrong schedule: %v\n%s", err, out)
	}
	if out, err := annotate("0"); err != nil {
		t.Errorf("the owner cannot turn backups off: %v\n%s", err, out)
	}
	l.eventually("backups turned off", 2*time.Minute, func() string {
		if c := condition(); !strings.HasPrefix(c, "False TurnedOff") {
			return c
		}
		return ""
	})
	l.must("", "-n", l.ns, "annotate", "cluster", cluster, "kurnik.run/etcd-backup-keep-")

	// The archive in the store, opened with the tenant's key.
	bucket, bundled, stop := l.etcdStore()
	defer stop()
	inst := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation", "-o", "jsonpath={.data.id}")
	tenantUID := l.jsonpath("get", "tenant", l.tenant, "-o", "jsonpath={.metadata.uid}")
	key := etcdarchive.Snapshot{Owner: etcdarchive.Owner{Installation: inst, Tenant: l.tenant, TenantUID: tenantUID,
		Cluster: cluster, ClusterUID: uid}, Time: first.Time.Time, Reason: first.Reason,
		KubernetesVersion: first.KubernetesVersion, Class: first.Class}.Key()
	body, err := bucket.Get(t.Context(), key)
	if err != nil {
		t.Errorf("reading the archive: %v", err)
		return
	}
	defer func() { _ = body.Close() }()
	id, err := age.ParseHybridIdentity(l.secret("kurnik-system", "etcd-backup-key-"+tenantUID)["identity"])
	if err != nil {
		t.Errorf("the tenant's key: %v", err)
		return
	}
	var db bytes.Buffer
	m, pki, err := etcdarchive.Read(body, &db, id)
	if err != nil {
		t.Errorf("opening the archive: %v", err)
		return
	}
	ca, _ := base64.StdEncoding.DecodeString(l.jsonpath("-n", l.ns, "get", "secret", cluster+"-etcd", "-o", `jsonpath={.data.tls\.crt}`))
	if m.ClusterUID != uid || !bytes.Equal(pki["etcd/ca.crt"], ca) || !bytes.Contains(db.Bytes(), []byte("/registry/namespaces/kube-system")) {
		t.Errorf("the archive is not of this cluster: %+v, %d bytes", m, db.Len())
	}
	t.Logf("the archive opens: etcd %s, revision %d, database of %d bytes", m.EtcdVersion, m.Revision, m.SnapshotSize)

	// Another key of the same store opens nothing of the backups.
	if bundled {
		s := l.secret("kurnik-monitoring", "mimir-s3")
		mimir := *bucket
		mimir.AccessKey, mimir.Secret = s["MIMIR_S3_ACCESS_KEY_ID"], s["MIMIR_S3_SECRET_ACCESS_KEY"]
		if b, err := mimir.Get(t.Context(), key); err == nil {
			_ = b.Close()
			t.Error("Mimir's key reads the backups")
		}
	}
}

// secret returns the data of a Secret.
func (l *lab) secret(ns, name string) map[string]string {
	l.t.Helper()
	var s struct{ Data map[string][]byte }
	if err := json.Unmarshal([]byte(l.must("", "-n", ns, "get", "secret", name, "-o", "json")), &s); err != nil {
		l.t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out
}

// etcdStore opens the store of the backups, and tells whether it is the
// bundled one.
func (l *lab) etcdStore() (b *objectstore.Bucket, bundled bool, stop func()) {
	l.t.Helper()
	s := l.secret("kurnik-system", "kurnik-etcd-store")
	b = &objectstore.Bucket{Endpoint: s["endpoint"], Name: s["bucket"], Region: s["region"],
		AccessKey: s["accessKeyID"], Secret: s["secretAccessKey"], Insecure: s["insecure"] == "true",
		CA: []byte(s["ca.crt"]), Timeout: time.Minute}
	if b.Endpoint != "seaweedfs.kurnik-monitoring.svc:8333" {
		return b, false, func() {}
	}
	b.Endpoint, stop = l.forward("kurnik-monitoring", "deploy/seaweedfs", 8333)
	return b, true, stop
}

// forward opens a port of the management cluster on this host.
func (l *lab) forward(ns, target string, port int) (address string, stop func()) {
	l.t.Helper()
	cmd := exec.CommandContext(l.t.Context(), "kubectl", "--context", l.context, "-n", ns, "port-forward", target, fmt.Sprintf(":%d", port))
	out, err := cmd.StdoutPipe()
	if err != nil {
		l.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		l.t.Fatal(err)
	}
	stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	// "Forwarding from 127.0.0.1:40123 -> 8333"
	line, err := bufio.NewReader(out).ReadString('\n')
	f := strings.Fields(line)
	if err != nil || len(f) < 3 {
		stop()
		l.t.Fatalf("port-forward to %s: %q, %v", target, line, err)
	}
	return f[2], stop
}
