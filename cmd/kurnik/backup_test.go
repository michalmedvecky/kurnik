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

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
)

// backupDir writes the members a backup has before it is packed.
func backupDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{memberSnapshot: "etcd-bytes", memberInventory: "[]"}
	for _, f := range pkiFiles {
		files[memberPKIDir+f] = "pem of " + f
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestArchiveRoundTrip(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	m := backupManifest{KurnikVersion: "v1", Created: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		InstallationID: "abcde", KindCluster: "kurnik", NodeImage: "kindest/node:v1"}
	var buf bytes.Buffer
	if err := writeArchive(&buf, backupDir(t), m, []age.Recipient{id.Recipient()}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("pem of ca.key")) {
		t.Fatal("the archive is not encrypted")
	}

	out := t.TempDir()
	got, err := readArchive(bytes.NewReader(buf.Bytes()), out, []age.Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if got.InstallationID != "abcde" || got.Format != backupFormat || len(got.SHA256) != len(pkiFiles)+2 {
		t.Fatalf("manifest: %+v", got)
	}
	b, err := os.ReadFile(filepath.Join(out, "pki", "etcd", "ca.key"))
	if err != nil || string(b) != "pem of etcd/ca.key" {
		t.Fatalf("etcd/ca.key: %q %v", b, err)
	}

	other, _ := age.GenerateHybridIdentity()
	if _, err := readArchive(bytes.NewReader(buf.Bytes()), t.TempDir(), []age.Identity{other}); err == nil ||
		!strings.Contains(err.Error(), "cannot decrypt") {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestArchiveNeedsRecipient(t *testing.T) {
	err := writeArchive(&bytes.Buffer{}, backupDir(t), backupManifest{}, nil)
	if err == nil || !strings.Contains(err.Error(), "always encrypted") {
		t.Fatalf("got %v", err)
	}
}

func TestArchiveRefusesIncomplete(t *testing.T) {
	id, _ := age.GenerateHybridIdentity()
	dir := backupDir(t)
	if err := os.Remove(filepath.Join(dir, "pki", "sa.key")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := writeArchive(&buf, dir, backupManifest{Created: time.Now()}, []age.Recipient{id.Recipient()}); err != nil {
		t.Fatal(err)
	}
	_, err := readArchive(bytes.NewReader(buf.Bytes()), t.TempDir(), []age.Identity{id})
	if err == nil || !strings.Contains(err.Error(), "sa.key") {
		t.Fatalf("got %v", err)
	}
}

func TestArchiveNamesAndRetention(t *testing.T) {
	m := backupManifest{InstallationID: "abcde", Created: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
	if n := archiveName(m); n != "kurnik-backup-abcde-20261221T100000Z.tar.gz.age" {
		t.Fatalf("name %q", n)
	}
	names := []string{
		"kurnik-backup-abcde-20261221T100000Z.tar.gz.age",
		"kurnik-backup-abcde-20261219T100000Z.tar.gz.age",
		"kurnik-backup-abcde-20261220T100000Z.tar.gz.age",
		"kurnik-backup-zzzzz-20261201T100000Z.tar.gz.age",
		"kurnik-backup-abcde-prod-20261101T100000Z.tar.gz.age",
		"kurnik-backup-abcde-notatime.tar.gz.age",
		"notes.txt",
	}
	old := expired(names, archivePrefix(m), 2)
	// Not the archive of installation "abcde-prod", whose name starts the same.
	if !slices.Equal(old, []string{"kurnik-backup-abcde-20261219T100000Z.tar.gz.age"}) {
		t.Fatalf("expired %v", old)
	}
	if expired(names, archivePrefix(m), 0) != nil {
		t.Fatal("keep 0 must keep all")
	}
	if _, err := newestArchive(names); err == nil || !strings.Contains(err.Error(), "more than one installation") {
		t.Fatalf("two installations: %v", err)
	}
	n, err := newestArchive(names[:3])
	if err != nil || n != "kurnik-backup-abcde-20261221T100000Z.tar.gz.age" {
		t.Fatalf("newest %q %v", n, err)
	}
	if _, err := newestArchive([]string{"x"}); err == nil {
		t.Fatal("no archive must fail")
	}
}

func TestAllowedMember(t *testing.T) {
	for _, ok := range []string{"manifest.json", "etcd/snapshot.db", "inventory.json", "pki/etcd/ca.key"} {
		if !allowedMember(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"..", ".", "../x", "/etc/passwd", "pki/../../x", "pki/apiserver.key", "pki/"} {
		if allowedMember(bad) {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestParseEtcdManifest(t *testing.T) {
	manifest := `apiVersion: v1
kind: Pod
metadata:
  name: etcd
spec:
  containers:
  - command:
    - etcd
    - --advertise-client-urls=https://172.18.0.2:2379
    - --initial-advertise-peer-urls=https://172.18.0.2:2380
    - --initial-cluster=kurnik-control-plane=https://172.18.0.2:2380
    - --name=kurnik-control-plane
    image: registry.k8s.io/etcd:3.6.4-0
`
	e, err := parseEtcdManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	want := etcdPod{image: "registry.k8s.io/etcd:3.6.4-0", name: "kurnik-control-plane",
		initialCluster: "kurnik-control-plane=https://172.18.0.2:2380", peerURL: "https://172.18.0.2:2380"}
	if e != want {
		t.Fatalf("got %+v", e)
	}
	if _, err := parseEtcdManifest([]byte("spec:\n  containers:\n  - image: x\n")); err == nil {
		t.Fatal("incomplete manifest must fail")
	}
}

func TestInventory(t *testing.T) {
	res := inventoryResources("pods\ntenants.kurnik.run\nclusters.cluster.x-k8s.io\n" +
		"proxmoxclusters.infrastructure.cluster.x-k8s.io\nfoo.example.com\netcdsnapshots.kurnik.run\n")
	if !slices.Equal(res, []string{"clusters.cluster.x-k8s.io", "proxmoxclusters.infrastructure.cluster.x-k8s.io",
		"tenants.kurnik.run"}) {
		t.Fatalf("resources %v", res)
	}
	items := parseInventory("Tenant\tkurnik.run/v1alpha1\t\tteam-a\tu1\n" +
		"Cluster\tcluster.x-k8s.io/v1beta2\tteam-a\tweb\tu2\n\n")
	if len(items) != 2 || items[0].String() != "Cluster.cluster.x-k8s.io team-a/web" ||
		items[1].String() != "Tenant.kurnik.run team-a" {
		t.Fatalf("items %v", items)
	}
	recreated := []inventoryItem{items[0], {Resource: items[1].Resource, Name: items[1].Name, UID: "new"}}
	missing := missingItems(items, recreated)
	if len(missing) != 1 || missing[0].UID != "u1" {
		t.Fatalf("missing %v", missing)
	}
}

func TestPodsNotBack(t *testing.T) {
	pods := "kube-system/etcd\tRunning\ttrue,\tcontainerd://aaa,\n" +
		"kube-system/old\tRunning\ttrue,\tcontainerd://gone,\n" +
		"app/unready\tRunning\tfalse,\tcontainerd://bbb,\n" +
		"app/job\tSucceeded\tfalse,\tcontainerd://gone2,\n" +
		"app/new\tPending\t\t\n"
	got := podsNotBack(pods, "aaa\nbbb\n")
	if !slices.Equal(got, []string{"kube-system/old", "app/unready", "app/new"}) {
		t.Fatalf("got %v", got)
	}
}

func TestLocalVolumeDirs(t *testing.T) {
	got := localVolumeDirs("/var/local-path-provisioner/pvc-1_kurnik-monitoring_mimir-data\n\n"+
		"/var/local-path-provisioner/../../etc\n/srv/other\n/var/local-path-provisioner\n"+
		"/var/local-path-provisioner/a'b\n"+
		"/var/local-path-provisioner/pvc-2_tenant-a_data-web-etcd-0\n",
		[]hostedDatastore{{Dir: "/var/local-path-provisioner/pvc-2_tenant-a_data-web-etcd-0"}})
	want := []string{"'/var/local-path-provisioner/pvc-1_kurnik-monitoring_mimir-data'",
		`'/var/local-path-provisioner/a'\''b'`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRestoreKindConfig(t *testing.T) {
	c := string(restoreKindConfig("/home/a/.kurnik/kurnik/pki", false))
	if !strings.HasPrefix(c, string(kindConfig(false))) ||
		!strings.HasSuffix(c, "  extraMounts:\n  - hostPath: \"/home/a/.kurnik/kurnik/pki\"\n"+
			"    containerPath: /etc/kubernetes/pki\n") {
		t.Fatalf("config:\n%s", c)
	}
}

func TestRestoreKindConfigHosted(t *testing.T) {
	if c := string(restoreKindConfig("/p", true)); !strings.HasPrefix(c, string(kindConfig(true))) {
		t.Fatalf("config:\n%s", c)
	}
}

func TestPlacePKIRefusesNonEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := placePKI(filepath.Join(backupDir(t), "pki"), dir); err == nil {
		t.Fatal("a non-empty CA directory must be refused")
	}
	dst := filepath.Join(t.TempDir(), "pki")
	if err := placePKI(filepath.Join(backupDir(t), "pki"), dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
}

func TestOpenStore(t *testing.T) {
	if _, err := openStore("s3://b/p", siteS3{}); err == nil {
		t.Fatal("s3 without endpoint must fail")
	}
	if _, err := openStore("https://x", siteS3{}); err == nil {
		t.Fatal("other schemes must fail")
	}
	d := filepath.Join(t.TempDir(), "backups")
	s, err := openStore(d, siteS3{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.put("a", []byte("1")); err != nil {
		t.Fatal(err)
	}
	names, err := s.list()
	if err != nil || !slices.Equal(names, []string{"a"}) {
		t.Fatalf("list %v %v", names, err)
	}
	if err := s.remove("a"); err != nil {
		t.Fatal(err)
	}
}

// fakeS3 is a bucket in memory that answers path-style S3 requests.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/bucket":
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) && !strings.Contains(strings.TrimPrefix(k, prefix), "/") {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var b strings.Builder
		b.WriteString("<ListBucketResult>")
		for _, k := range keys {
			b.WriteString("<Contents><Key>" + k + "</Key></Contents>")
		}
		b.WriteString("<IsTruncated>false</IsTruncated></ListBucketResult>")
		_, _ = w.Write([]byte(b.String()))
	case r.Method == http.MethodPut:
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		f.objects[key] = buf.Bytes()
	case r.Method == http.MethodGet:
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestS3Store(t *testing.T) {
	fake := &fakeS3{objects: map[string][]byte{"other/x": []byte("y")}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	creds := filepath.Join(t.TempDir(), "s3")
	if err := os.WriteFile(creds, []byte("ak:sk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	site := siteS3{endpoint: strings.TrimPrefix(srv.URL, "http://"), credentialsFile: creds, insecure: true}
	s, err := openStore("s3://bucket/kurnik", site)
	if err != nil {
		t.Fatal(err)
	}
	if s.String() != "s3://bucket/kurnik/" {
		t.Fatalf("store %s", s)
	}
	if err := s.put("kurnik-backup-abcde-1.tar.gz.age", []byte("data")); err != nil {
		t.Fatal(err)
	}
	names, err := s.list()
	if err != nil || !slices.Equal(names, []string{"kurnik-backup-abcde-1.tar.gz.age"}) {
		t.Fatalf("list %v %v", names, err)
	}
	b, err := s.get(names[0])
	if err != nil || string(b) != "data" {
		t.Fatalf("get %q %v", b, err)
	}
	if err := s.remove(names[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.objects["kurnik/kurnik-backup-abcde-1.tar.gz.age"]; ok {
		t.Fatal("not deleted")
	}
	if _, err := s.get("missing"); err == nil {
		t.Fatal("a missing object must fail")
	}
}

func TestRecipientsArePostQuantum(t *testing.T) {
	classic, err := age.GenerateX25519Identity() //nolint:staticcheck // the classic key that is refused
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readRecipients([]string{classic.Recipient().String()}, nil); err == nil ||
		!strings.Contains(err.Error(), "post-quantum") {
		t.Fatalf("a classic key must be refused: %v", err)
	}
	pq, _ := age.GenerateHybridIdentity()
	f := filepath.Join(t.TempDir(), "recipients")
	if err := os.WriteFile(f, []byte("# admin\n"+pq.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rs, err := readRecipients([]string{pq.Recipient().String()}, []string{f})
	if err != nil || len(rs) != 2 {
		t.Fatalf("got %d recipients, %v", len(rs), err)
	}
}

func TestEtcdRestoreScript(t *testing.T) {
	s := etcdRestoreScript(etcdPod{image: "registry.k8s.io/etcd:3.6.4-0", name: "kurnik-control-plane",
		initialCluster: "kurnik-control-plane=https://172.18.0.2:2380", peerURL: "https://172.18.0.2:2380"})
	for _, want := range []string{"--bump-revision 1000000000 --mark-compacted", "'registry.k8s.io/etcd:3.6.4-0'",
		"--data-dir /var/lib/kurnik-backup/etcd", `--snapshotter "${sn:-overlayfs}"`} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
}
