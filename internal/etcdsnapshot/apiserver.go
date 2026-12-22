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
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"
)

// The API server belongs to the tenant, who can put any program in its place,
// and this process also serves the webhooks of all tenants. So client-go is
// not used here: its client and its port-forward follow redirects, which would
// let a tenant send requests from inside the management cluster, and keep
// whole answers of any size in memory.

const (
	etcdPort = "2379"
	// maxPodList bounds the list of etcd pods. One takes about 10 KiB.
	maxPodList = 512 << 10
	// maxMembers is how many etcd pods are asked at most. etcd advises
	// against more than seven members.
	maxMembers = 9
	// maxSaid is how much is kept of what the port-forward says went wrong.
	maxSaid = 200
)

// apiServer is the API server of a tenant's cluster.
type apiServer struct {
	url       *url.URL
	transport http.RoundTripper
}

func newAPIServer(config *rest.Config) (*apiServer, error) {
	u, err := url.Parse(config.Host)
	if err != nil {
		return nil, err
	}
	conf, err := rest.TLSConfigFor(config)
	if err != nil {
		return nil, err
	}
	// Used without an http.Client, a transport follows no redirect. With a
	// TLS configuration of its own it speaks HTTP/1.1, which upgrades need.
	transport, err := rest.HTTPWrappersForConfig(config, &http.Transport{TLSClientConfig: conf,
		DialContext: (&net.Dialer{Timeout: answerIn}).DialContext, TLSHandshakeTimeout: answerIn, ResponseHeaderTimeout: answerIn,
		MaxResponseHeaderBytes: maxHeaders, DisableCompression: true, DisableKeepAlives: true})
	return &apiServer{url: u, transport: transport}, err
}

// ask sends a request and wants the given status. What the server says besides
// is not repeated: it is shown to whoever may read the Cluster.
func (a *apiServer) ask(ctx context.Context, method string, query url.Values, want int, header http.Header, path ...string) (*http.Response, error) {
	u := a.url.JoinPath(path...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, err
	}
	for name, value := range header {
		req.Header.Set(name, value[0])
	}
	resp, err := a.transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != want {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("the API server answers with status %d", resp.StatusCode)
	}
	return resp, nil
}

// pod has what matters here of a Pod.
type pod struct {
	Metadata struct {
		Name              string  `json:"name"`
		DeletionTimestamp *string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct {
			Type   corev1.PodConditionType `json:"type"`
			Status corev1.ConditionStatus  `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// etcdPods returns the names of the etcd pods that are ready, in order.
func (a *apiServer) etcdPods(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.ask(ctx, http.MethodGet, url.Values{"labelSelector": {"component=etcd,tier=control-plane"}}, http.StatusOK,
		http.Header{"Accept": {"application/json"}}, "api/v1/namespaces/kube-system/pods")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxPodList+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxPodList {
		return nil, fmt.Errorf("the list is larger than %d KiB", maxPodList>>10)
	}
	var list struct {
		Items []pod `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, errors.New("the answer is not a list of pods")
	}
	return readyPods(list.Items), nil
}

func readyPods(pods []pod) []string {
	var names []string
	for _, p := range pods {
		ready := false
		for _, c := range p.Status.Conditions {
			ready = ready || (c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue)
		}
		// The name becomes part of a path.
		if ready && p.Metadata.DeletionTimestamp == nil && len(validation.IsDNS1123Subdomain(p.Metadata.Name)) == 0 {
			names = append(names, p.Metadata.Name)
		}
	}
	slices.Sort(names)
	return names[:min(len(names), maxMembers)]
}

// tunnel is a connection to etcd's port in a pod: one stream of a port-forward
// that has a connection to the API server of its own.
type tunnel struct {
	noAddress
	httpstream.Stream
	forward httpstream.Connection
	raw     io.Closer

	mu   sync.Mutex
	text []byte
}

// forward opens a port-forward to a pod's etcd. It ends with ctx.
func (a *apiServer) forward(ctx context.Context, pod string) (*tunnel, error) {
	resp, err := a.ask(ctx, http.MethodPost, nil, http.StatusSwitchingProtocols, http.Header{
		httpstream.HeaderConnection:      {httpstream.HeaderUpgrade},
		httpstream.HeaderUpgrade:         {spdy.HeaderSpdy31},
		httpstream.HeaderProtocolVersion: {"portforward.k8s.io"},
	}, "api/v1/namespaces/kube-system/pods", pod, "portforward")
	if err != nil {
		return nil, err
	}
	raw, ok := resp.Body.(io.ReadWriteCloser)
	if !ok || resp.Header.Get(httpstream.HeaderUpgrade) != spdy.HeaderSpdy31 {
		_ = resp.Body.Close()
		return nil, errors.New("the API server does not speak the port-forward protocol")
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	t := &tunnel{raw: closer(func() error { stop(); return raw.Close() })}
	if t.forward, err = spdy.NewClientConnectionWithPings(&framed{ReadWriteCloser: raw, r: bufio.NewReader(raw)}, 5*time.Second); err != nil {
		_ = t.raw.Close()
		return nil, err
	}
	// Opening a stream does not end with the connection, only after a while.
	opened := make(chan error, 1)
	go func() { opened <- t.open() }()
	select {
	case err = <-opened:
	case <-time.After(answerIn):
		err = errors.New("the API server does not answer a port-forward to etcd")
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

// open opens the two streams of a connection, as kubectl port-forward does.
func (t *tunnel) open() error {
	headers := http.Header{}
	headers.Set(corev1.StreamType, corev1.StreamTypeError)
	headers.Set(corev1.PortHeader, etcdPort)
	headers.Set(corev1.PortForwardRequestIDHeader, "0")
	problems, err := t.forward.CreateStream(headers)
	if err != nil {
		return err
	}
	_ = problems.Close() // nothing is written to it
	go func() {
		b, _ := io.ReadAll(io.LimitReader(problems, maxSaid))
		t.mu.Lock()
		t.text = b
		t.mu.Unlock()
		_, _ = io.Copy(io.Discard, problems)
	}()
	headers.Set(corev1.StreamType, corev1.StreamTypeData)
	t.Stream, err = t.forward.CreateStream(headers)
	return err
}

// said is what the port-forward says went wrong, or "".
func (t *tunnel) said() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) && r != unicode.ReplacementChar {
			return r
		}
		return -1
	}, string(t.text))
}

// Close closes the connection first, so that nothing waits for the other side.
func (t *tunnel) Close() error {
	err := t.raw.Close()
	_ = t.forward.Close()
	return err
}

type closer func() error

func (c closer) Close() error { return c() }

// noAddress has what a net.Conn needs and nothing here uses. Whoever waits
// for a tunnel ends with its context instead of a deadline.
type noAddress struct{}

func (noAddress) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (noAddress) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (noAddress) SetDeadline(time.Time) error      { return nil }
func (noAddress) SetReadDeadline(time.Time) error  { return nil }
func (noAddress) SetWriteDeadline(time.Time) error { return nil }

// framed lets through only the SPDY frames that a port-forward with one
// connection needs. The library queues up to 50 frames for each stream, each
// up to 16 MiB, and unpacks compressed headers.
type framed struct {
	noAddress
	io.ReadWriteCloser
	r io.Reader

	head    [8]byte
	pending []byte // the part of head not yet read
	left    int    // of the frame after its head
	replies int
}

const (
	// maxData bounds a data frame. The other side sends what it reads at
	// once, 32 KiB.
	maxData    = 128 << 10
	maxControl = 4 << 10

	// Types of SPDY control frames.
	synReply     = 2
	rstStream    = 3
	settings     = 4
	ping         = 6
	goAway       = 7
	windowUpdate = 9
)

func (f *framed) Read(p []byte) (int, error) {
	if len(f.pending) == 0 && f.left == 0 {
		if _, err := io.ReadFull(f.r, f.head[:]); err != nil {
			return 0, err
		}
		if err := f.check(); err != nil {
			_ = f.Close()
			return 0, err
		}
		f.pending = f.head[:]
	}
	if len(f.pending) > 0 {
		n := copy(p, f.pending)
		f.pending = f.pending[n:]
		return n, nil
	}
	n, err := f.r.Read(p[:min(len(p), f.left)])
	f.left -= n
	return n, err
}

// check reads the head of a frame.
func (f *framed) check() error {
	first, second := binary.BigEndian.Uint32(f.head[:4]), binary.BigEndian.Uint32(f.head[4:])
	f.left = int(second & 0xffffff)
	if first>>31 == 0 {
		// The streams opened here are the first and the third.
		if (first == 1 || first == 3) && f.left <= maxData {
			return nil
		}
	} else if f.left <= maxControl {
		switch first & 0xffff {
		case synReply:
			// One for each stream: its headers can be large when unpacked.
			if f.replies++; f.replies <= 2 {
				return nil
			}
		case rstStream, settings, ping, goAway, windowUpdate:
			return nil
		}
	}
	return errors.New("the API server sent something that does not belong to a port-forward")
}
