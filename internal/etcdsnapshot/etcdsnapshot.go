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
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"regexp"
	"sync/atomic"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"k8s.io/client-go/rest"
)

const (
	// certificateLife bounds how long the client certificate made for one
	// snapshot is good for.
	certificateLife = 15 * time.Minute
	// answerIn is how long etcd has for a question that is not the snapshot.
	answerIn = 15 * time.Second
	// stalledAfter is how long the snapshot may bring nothing new.
	stalledAfter = 30 * time.Second
	// maxMessage bounds one message of etcd, which sends a snapshot in pieces
	// of 32 KiB. What answers may be a tenant's own program, and a message can
	// take many times its size once it is decoded.
	maxMessage = 256 << 10
	// window is how much etcd may send ahead of what has been read.
	window = 1 << 20
	// maxHeaders bounds the headers of an answer.
	maxHeaders = 64 << 10
	// pageSize is the least size of a page of etcd's database file, whose
	// length is a multiple of it.
	pageSize = 512
)

// ErrTooLarge is the error for a snapshot larger than the caller allows.
var ErrTooLarge = errors.New("the snapshot is larger than allowed")

var versionRE = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}(-[0-9A-Za-z.-]{1,32})?$`)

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

// Take writes a snapshot of the cluster's etcd to w: the database alone, of at
// most maxSize bytes. The cluster is reached with config. What w has received
// is worthless when Take returns an error. The cluster is its tenant's and may
// answer slowly, wrongly, without end or never: Take ends when nothing new
// comes for a while, and at the latest when ctx does, and keeps no more than a
// few MiB of any answer in memory.
func Take(ctx context.Context, config *rest.Config, ca CA, maxSize int64, w io.Writer) (Info, error) {
	conf, err := clientTLS(ca, time.Now())
	if err != nil {
		return Info{}, err
	}
	api, err := newAPIServer(config)
	if err != nil {
		return Info{}, err
	}
	names, err := api.etcdPods(ctx)
	if err != nil {
		return Info{}, fmt.Errorf("listing the etcd pods: %w", err)
	}
	if len(names) == 0 {
		return Info{}, errors.New("no etcd pod of the cluster is ready")
	}
	var failed []error
	for _, name := range names {
		written := &counter{w: w, max: maxSize}
		info, err := api.takeFrom(ctx, name, conf, written)
		if err == nil {
			return info, nil
		}
		failed = append(failed, fmt.Errorf("%s: %w", name, err))
		// Another member can be asked only while w has received nothing.
		if written.n > 0 || ctx.Err() != nil {
			break
		}
	}
	return Info{}, fmt.Errorf("taking a snapshot of etcd: %w", errors.Join(failed...))
}

// takeFrom takes the snapshot from one etcd pod.
func (a *apiServer) takeFrom(ctx context.Context, pod string, conf *tls.Config, w io.Writer) (Info, error) {
	t, err := a.forward(ctx, pod)
	if err != nil {
		return Info{}, fmt.Errorf("reaching etcd through the API server: %w", err)
	}
	defer func() { _ = t.Close() }()
	info, err := snapshot(ctx, t, conf, w)
	if said := t.said(); err != nil && said != "" {
		err = fmt.Errorf("%w (the port-forward says %q)", err, said)
	}
	return info, err
}

// counter counts what it passes on, and stops at max.
type counter struct {
	w      io.Writer
	n, max int64
}

func (c *counter) Write(b []byte) (int, error) {
	if int64(len(b)) > c.max-c.n {
		return 0, fmt.Errorf("%w (%d bytes)", ErrTooLarge, c.max)
	}
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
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

// snapshot asks the etcd member at the other end of conn for its database.
func snapshot(ctx context.Context, conn net.Conn, conf *tls.Config, w io.Writer) (Info, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	var used atomic.Bool
	c, err := grpc.NewClient("passthrough:///etcd", grpc.WithTransportCredentials(credentials.NewTLS(conf)),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			if used.Swap(true) {
				err := errors.New("the connection to etcd ended")
				cancel(err)
				return nil, err
			}
			return conn, nil
		}),
		grpc.WithStaticStreamWindowSize(window), grpc.WithStaticConnWindowSize(window), grpc.WithMaxHeaderListSize(maxHeaders),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage)))
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = c.Close() }()
	etcd := etcdserverpb.NewMaintenanceClient(c)
	short, cancelShort := context.WithTimeout(ctx, answerIn)
	defer cancelShort()
	// A read that the majority confirms: this member has all that is written.
	if _, err := etcdserverpb.NewKVClient(c).Range(short, &etcdserverpb.RangeRequest{Key: []byte("kurnik"), CountOnly: true}); err != nil {
		return Info{}, fmt.Errorf("asking etcd whether it is up to date: %w", err)
	}
	status, err := etcd.Status(short, &etcdserverpb.StatusRequest{})
	if err != nil {
		return Info{}, fmt.Errorf("asking etcd for its state: %w", err)
	}
	if !versionRE.MatchString(status.Version) {
		return Info{}, errors.New("etcd gives no version that can be read")
	}
	alarms, err := etcd.Alarm(short, &etcdserverpb.AlarmRequest{Action: etcdserverpb.AlarmRequest_GET})
	if err != nil {
		return Info{}, fmt.Errorf("asking etcd for its alarms: %w", err)
	}
	for _, a := range alarms.Alarms {
		// The other alarm, no space, is when a snapshot is wanted most.
		if a.Alarm == etcdserverpb.AlarmType_CORRUPT {
			return Info{}, errors.New("etcd reports that its data is damaged (alarm CORRUPT)")
		}
	}
	pieces, err := etcd.Snapshot(ctx, &etcdserverpb.SnapshotRequest{})
	if err != nil {
		return Info{}, err
	}
	watch := time.AfterFunc(stalledAfter, func() {
		cancel(fmt.Errorf("etcd sent nothing more of the snapshot for %s", stalledAfter))
	})
	defer watch.Stop()
	size, sum, err := copyChecked(w, &progress{r: &blobs{from: pieces}, watch: watch})
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return Info{}, err
	}
	return Info{Version: status.Version, Revision: status.Header.GetRevision(), Size: size, SHA256: hex.EncodeToString(sum)}, nil
}

// blobs reads the pieces in which etcd sends a snapshot.
type blobs struct {
	from grpc.ServerStreamingClient[etcdserverpb.SnapshotResponse]
	left []byte
}

func (b *blobs) Read(p []byte) (int, error) {
	if len(b.left) == 0 {
		m, err := b.from.Recv()
		if err != nil {
			return 0, err // io.EOF at the end
		}
		b.left = m.Blob
	}
	n := copy(p, b.left)
	b.left = b.left[n:]
	return n, nil
}

// progress puts the watch off whenever something comes.
type progress struct {
	r     io.Reader
	watch *time.Timer
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.watch.Reset(stalledAfter)
	}
	return n, err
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
