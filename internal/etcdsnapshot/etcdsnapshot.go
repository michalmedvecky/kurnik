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

// Package etcdsnapshot takes snapshots of a workload cluster's etcd from the
// management cluster, without an agent in the cluster (decision 0039): a
// port-forward through the cluster's API server and a client certificate
// signed by the etcd CA, which Cluster API keeps in the Secret <cluster>-etcd.
package etcdsnapshot

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const (
	etcdPort = 2379
	// certificateLife bounds how long the client certificate made for one
	// snapshot is good for.
	certificateLife = time.Hour
	// answerIn is how long etcd has for a question that is not the snapshot.
	answerIn = 15 * time.Second
	// pageSize is the least size of a page of etcd's database file, whose
	// length is a multiple of it.
	pageSize = 512
)

// Info describes a snapshot.
type Info struct {
	// Version is etcd's, for example 3.6.5.
	Version string
	// Revision is the store's revision just before the snapshot.
	Revision int64
	// Size of the database and its SHA-256, in hex.
	Size   int64
	SHA256 string
}

// CA is the certificate authority of a cluster's etcd, in PEM.
type CA struct{ Certificate, Key []byte }

// Take writes a snapshot of the cluster's etcd to w: the database alone, once
// its checksum fits. The cluster is reached with config. What w has received
// is worthless when Take returns an error.
func Take(ctx context.Context, config *rest.Config, ca CA, w io.Writer) (Info, error) {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return Info{}, err
	}
	pods, err := client.CoreV1().Pods(metav1.NamespaceSystem).List(ctx, metav1.ListOptions{LabelSelector: "component=etcd,tier=control-plane"})
	if err != nil {
		return Info{}, fmt.Errorf("listing the etcd pods: %w", err)
	}
	var failed []error
	for _, name := range readyPods(pods.Items) {
		written := &counter{w: w}
		info, err := takeFrom(ctx, client, config, name, ca, written)
		if err == nil {
			return info, nil
		}
		failed = append(failed, fmt.Errorf("%s: %w", name, err))
		// Another member can be asked only while w has received nothing.
		if written.n > 0 || ctx.Err() != nil {
			break
		}
	}
	if len(failed) == 0 {
		return Info{}, errors.New("no etcd pod of the cluster is ready")
	}
	return Info{}, fmt.Errorf("taking a snapshot of etcd: %w", errors.Join(failed...))
}

// readyPods returns the names of the etcd pods that are ready, in order.
func readyPods(pods []corev1.Pod) []string {
	var names []string
	for i := range pods {
		ready := slices.ContainsFunc(pods[i].Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		})
		if ready && pods[i].DeletionTimestamp == nil {
			names = append(names, pods[i].Name)
		}
	}
	slices.Sort(names)
	return names
}

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

// takeFrom takes the snapshot from one etcd pod, through a port of this
// process's own loopback address. Only etcd's TLS decides who may use it.
func takeFrom(ctx context.Context, client kubernetes.Interface, config *rest.Config, pod string, ca CA, w io.Writer) (Info, error) {
	transport, upgrader, err := spdy.RoundTripperFor(config)
	if err != nil {
		return Info{}, err
	}
	url := client.CoreV1().RESTClient().Post().Resource("pods").Namespace(metav1.NamespaceSystem).Name(pod).
		SubResource("portforward").URL()
	stop, ready := make(chan struct{}), make(chan struct{})
	var said bytes.Buffer
	forward, err := portforward.NewOnAddresses(spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url),
		[]string{"127.0.0.1"}, []string{fmt.Sprintf("0:%d", etcdPort)}, stop, ready, io.Discard, &said)
	if err != nil {
		return Info{}, err
	}
	done := make(chan error, 1)
	go func() { done <- forward.ForwardPorts() }()
	stopped := false
	finish := func() error {
		if !stopped {
			stopped = true
			close(stop)
			return <-done
		}
		return nil
	}
	defer func() { _ = finish() }()
	select {
	case <-ready:
	case err := <-done:
		stopped = true
		return Info{}, fmt.Errorf("reaching etcd through the API server: %w", err)
	case <-ctx.Done():
		return Info{}, ctx.Err()
	}
	ports, err := forward.GetPorts()
	if err != nil {
		return Info{}, err
	}
	conf, err := clientTLS(ca, time.Now())
	if err != nil {
		return Info{}, err
	}
	info, err := snapshot(ctx, fmt.Sprintf("127.0.0.1:%d", ports[0].Local), conf, w)
	if err != nil {
		// The forwarder's own words say more than the broken connection's.
		if ferr := finish(); ferr != nil || said.Len() > 0 {
			err = fmt.Errorf("%w (port-forward: %v %s)", err, ferr, strings.TrimSpace(said.String()))
		}
	}
	return info, err
}

// clientTLS makes a client certificate that lives for one snapshot. The name
// checked is one that kubeadm puts into every etcd member's certificate.
func clientTLS(ca CA, now time.Time) (*tls.Config, error) {
	pair, err := tls.X509KeyPair(ca.Certificate, ca.Key)
	if err != nil {
		return nil, fmt.Errorf("the CA of the cluster's etcd: %w", err)
	}
	issuer, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "kurnik-etcd-backup"},
		// The node's clock may be behind.
		NotBefore:   now.Add(-5 * time.Minute),
		NotAfter:    now.Add(certificateLife),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, issuer, key.Public(), pair.PrivateKey.(crypto.Signer))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(issuer)
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "localhost",
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, nil
}

// snapshot asks the etcd member at address for its database.
func snapshot(ctx context.Context, address string, conf *tls.Config, w io.Writer) (Info, error) {
	c, err := clientv3.New(clientv3.Config{Endpoints: []string{address}, TLS: conf, DialTimeout: answerIn,
		Context: ctx, Logger: zap.NewNop()})
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = c.Close() }()
	short, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	status, err := c.Status(short, address)
	if err != nil {
		return Info{}, fmt.Errorf("asking etcd for its state: %w", err)
	}
	if status.IsLearner || status.Leader == 0 {
		// Its data may be old.
		return Info{}, errors.New("this member of etcd is not in step with the others")
	}
	r, err := c.Snapshot(ctx)
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = r.Close() }()
	size, sum, err := copyChecked(w, r)
	if err != nil {
		return Info{}, err
	}
	return Info{Version: status.Version, Revision: status.Header.GetRevision(), Size: size, SHA256: fmt.Sprintf("%x", sum)}, nil
}

// copyChecked copies a snapshot without the checksum that etcd puts at its
// end, and checks the copy against it.
func copyChecked(w io.Writer, r io.Reader) (int64, []byte, error) {
	sum := sha256.New()
	out := io.MultiWriter(w, sum)
	var size int64
	// held keeps back the last bytes read, which may be the checksum.
	held := make([]byte, 0, sha256.Size+64<<10)
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		held = append(held, buf[:n]...)
		if over := len(held) - sha256.Size; over > 0 {
			if _, err := out.Write(held[:over]); err != nil {
				return 0, nil, err
			}
			size += int64(over)
			held = append(held[:0], held[over:]...)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, nil, fmt.Errorf("reading the snapshot: %w", err)
		}
	}
	got := sum.Sum(nil)
	if size == 0 || size%pageSize != 0 || !bytes.Equal(got, held) {
		return 0, nil, fmt.Errorf("the snapshot is not whole: %d bytes, and its checksum does not fit", size)
	}
	return size, got, nil
}
