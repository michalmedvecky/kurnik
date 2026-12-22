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

package etcdsnapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	corev1 "k8s.io/api/core/v1"

	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"
)

func TestCopyChecked(t *testing.T) {
	db := bytes.Repeat([]byte("page"), 64<<10) // 256 KiB, more than one read
	sum := sha256.Sum256(db)
	whole := append(slices.Clone(db), sum[:]...)
	var out bytes.Buffer
	for name, r := range map[string]io.Reader{"at once": bytes.NewReader(whole),
		"in small pieces": iotest.HalfReader(bytes.NewReader(whole)), "data with the end": iotest.DataErrReader(bytes.NewReader(whole))} {
		out.Reset()
		size, got, err := copyChecked(&out, r)
		if err != nil || size != int64(len(db)) || !bytes.Equal(got, sum[:]) || !bytes.Equal(out.Bytes(), db) {
			t.Errorf("%s: %d bytes, %v", name, size, err)
		}
	}
	damaged := slices.Clone(whole)
	damaged[1000]++
	for name, b := range map[string][]byte{"cut short": whole[:len(whole)-512], "damaged": damaged, "empty": nil,
		"without its checksum": db} {
		if _, _, err := copyChecked(io.Discard, bytes.NewReader(b)); err == nil {
			t.Errorf("a snapshot that is %s was accepted", name)
		}
	}
	if _, _, err := copyChecked(io.Discard, io.MultiReader(bytes.NewReader(whole), iotest.ErrReader(io.ErrUnexpectedEOF))); err == nil {
		t.Error("a broken connection was not reported")
	}
}

func TestReadyPods(t *testing.T) {
	const list = `[{"metadata":{"name":"etcd-d"},"status":{"conditions":[{"type":"Initialized","status":"False"},{"type":"Ready","status":"True"}]}},
		{"metadata":{"name":"etcd-b"},"status":{"conditions":[{"type":"Ready","status":"False"}]}},
		{"metadata":{"name":"etcd-c","deletionTimestamp":"2026-12-22T10:00:00Z"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
		{"metadata":{"name":"../../x"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
		{"metadata":{"name":"etcd-a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]`
	var pods []pod
	if err := json.Unmarshal([]byte(list), &pods); err != nil {
		t.Fatal(err)
	}
	if got := readyPods(pods); !slices.Equal(got, []string{"etcd-a", "etcd-d"}) {
		t.Errorf("ready pods %v", got)
	}
}

// etcdBinary is the etcd that envtest brings; `make test` sets its path.
func etcdBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(os.Getenv("KUBEBUILDER_ASSETS"), "etcd")
	if _, err := os.Stat(path); os.Getenv("KUBEBUILDER_ASSETS") == "" || err != nil {
		t.Skip("KUBEBUILDER_ASSETS has no etcd; run make test")
	}
	return path
}

// newCA makes a CA, and a certificate for etcd as kubeadm does.
func newCA(t *testing.T, dir string) (CA, string, string) {
	t.Helper()
	fail := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	encode := func(kind string, b []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}) }
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	fail(err)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "etcd-ca"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, caKey.Public(), caKey)
	fail(err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	fail(err)
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	fail(err)
	serverDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2),
		Subject: pkix.Name{CommonName: "node"}, DNSNames: []string{"node", "localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}, root, serverKey.Public(), caKey)
	fail(err)
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	fail(err)
	ca := CA{Certificate: encode("CERTIFICATE", rootDER), Key: encode("PRIVATE KEY", keyDER)}
	cert, key := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	fail(os.WriteFile(cert, encode("CERTIFICATE", serverDER), 0o600))
	fail(os.WriteFile(key, encode("PRIVATE KEY", serverKeyDER), 0o600))
	fail(os.WriteFile(filepath.Join(dir, "ca.crt"), ca.Certificate, 0o600))
	return ca, cert, key
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// startEtcd runs an etcd that wants client certificates of its CA, as in a
// workload cluster, and writes one key to it.
func startEtcd(ctx context.Context, t *testing.T) (string, CA, *clientv3.Client) {
	t.Helper()
	bin, dir := etcdBinary(t), t.TempDir()
	ca, cert, key := newCA(t, dir)
	ctx, cancel := context.WithCancel(ctx)
	address, peer := freeAddress(t), "http://"+freeAddress(t)
	cmd := exec.CommandContext(ctx, bin, "--name=m", "--data-dir="+filepath.Join(dir, "data"),
		"--listen-client-urls=https://"+address, "--advertise-client-urls=https://"+address,
		"--listen-peer-urls="+peer, "--initial-advertise-peer-urls="+peer, "--initial-cluster=m="+peer,
		"--cert-file="+cert, "--key-file="+key, "--client-cert-auth", "--trusted-ca-file="+filepath.Join(dir, "ca.crt"))
	var output bytes.Buffer
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { cancel(); _ = cmd.Wait() })
	t.Cleanup(stop)

	conf, err := clientTLS(ca, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, err := clientv3.New(clientv3.Config{Endpoints: []string{address}, TLS: conf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Put(ctx, "/registry/x", "marker-of-the-test"); err != nil {
		stop()
		t.Fatalf("%v\n%s", err, output.String())
	}
	return address, ca, c
}

// workloadCluster is an API server with one etcd pod, whose port-forward goes
// to address. serve, when set, answers a request instead and returns true.
func workloadCluster(t *testing.T, address string, serve func(http.ResponseWriter, *http.Request) bool) *rest.Config {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case serve != nil && serve(w, r):
		case !strings.HasSuffix(r.URL.Path, "/portforward"):
			if r.URL.Path != "/api/v1/namespaces/kube-system/pods" || r.URL.Query().Get("labelSelector") == "" {
				t.Errorf("asked for %s", r.URL)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, onePod)
		default:
			forwardPort(w, r, address)
		}
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{
		CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})}}
}

const onePod = `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"etcd-a"},` +
	`"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`

// upgrade speaks a kubelet's side of a port-forward: handle gets each stream.
func upgrade(w http.ResponseWriter, r *http.Request, handle func(kind string, s httpstream.Stream)) {
	if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
		return
	}
	c := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, replied <-chan struct{}) error {
		go func() {
			<-replied
			handle(s.Headers().Get(corev1.StreamType), s)
		}()
		return nil
	})
	if c != nil {
		<-c.CloseChan()
	}
}

func forwardPort(w http.ResponseWriter, r *http.Request, address string) {
	problem := make(chan string, 1)
	upgrade(w, r, func(kind string, s httpstream.Stream) {
		defer func() { _ = s.Close() }()
		if kind == corev1.StreamTypeError {
			_, _ = io.WriteString(s, <-problem)
			return
		}
		conn, err := net.Dial("tcp", address)
		if err != nil || s.Headers().Get(corev1.PortHeader) != "2379" {
			problem <- "cannot reach etcd: " + strings.Repeat("x", 10000)
			time.Sleep(100 * time.Millisecond)
			return
		}
		go func() { _, _ = io.Copy(conn, s); _ = conn.Close() }()
		_, _ = io.Copy(s, conn)
		problem <- ""
	})
}

// A real etcd gives a snapshot with what was written to it, through an API
// server's port-forward.
func TestSnapshotOfRealEtcd(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	address, ca, c := startEtcd(ctx, t)
	// More than the windows and queues on the way hold.
	random := make([]byte, 1<<20)
	for i := range 12 {
		_, _ = rand.Read(random)
		if _, err := c.Put(ctx, fmt.Sprintf("/registry/large/%d", i), string(random)); err != nil {
			t.Fatal(err)
		}
	}
	cluster := workloadCluster(t, address, nil)
	var out bytes.Buffer
	info, err := Take(ctx, cluster, ca, 1<<30, &out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(out.Len()) || info.Size < 12<<20 || info.Revision < 2 || !strings.HasPrefix(info.Version, "3.") || len(info.SHA256) != 64 {
		t.Errorf("info %+v of %d bytes", info, out.Len())
	}
	if !bytes.Contains(out.Bytes(), []byte("marker-of-the-test")) {
		t.Error("the snapshot lacks what was written")
	}
	if _, err := Take(ctx, cluster, ca, 1000, io.Discard); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a snapshot over the limit: %v", err)
	}
	// A certificate of another CA opens nothing, and is refused at once.
	other, _, _ := newCA(t, t.TempDir())
	foreign, err := clientTLS(other, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	conf, err := clientTLS(ca, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	foreign.RootCAs = conf.RootCAs
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := snapshot(ctx, conn, foreign, io.Discard); err == nil || time.Since(start) > answerIn/2 {
		t.Errorf("with a certificate of another CA: %v after %s", err, time.Since(start))
	}
}

// Damaged data is not kept as a backup. A full database is.
func TestSnapshotWithAlarms(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	address, ca, c := startEtcd(ctx, t)
	cluster := workloadCluster(t, address, nil)
	status, err := c.Status(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	raise := func(alarm etcdserverpb.AlarmType) {
		t.Helper()
		if _, err := etcdserverpb.NewMaintenanceClient(c.ActiveConnection()).Alarm(ctx, &etcdserverpb.AlarmRequest{
			Action: etcdserverpb.AlarmRequest_ACTIVATE, MemberID: status.Header.GetMemberId(), Alarm: alarm}); err != nil {
			t.Fatal(err)
		}
	}
	raise(etcdserverpb.AlarmType_NOSPACE)
	if _, err := Take(ctx, cluster, ca, 1<<30, io.Discard); err != nil {
		t.Errorf("a full database gave no snapshot: %v", err)
	}
	raise(etcdserverpb.AlarmType_CORRUPT)
	if _, err := Take(ctx, cluster, ca, 1<<30, io.Discard); err == nil || !strings.Contains(err.Error(), "CORRUPT") {
		t.Errorf("a member with damaged data: %v", err)
	}
}
