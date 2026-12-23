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

package monitoring

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/michalmedvecky/kurnik/internal/objectstore"
)

// A new control-plane node fetches the snapshot of etcd it restores here
// (decision 0039): its network reaches nothing else of the management
// cluster. The gateway knows only the token's hash and an address in the
// store that is good for this one object, which is encrypted for that node.

const (
	// LabelDownload marks a Secret, beside those of the credentials, that
	// holds one download: the token's hash and the object's address.
	LabelDownload = "kurnik.run/etcd-restore-download"
	KeyURL        = "url"
	// KeyCA is the CA of the store's certificate, when it has one of its own.
	KeyCA = "ca.crt"
	// labelTenant is the operator's label, which names the tenant.
	labelTenant = "kurnik.run/tenant"

	// DownloadPath is the same for every download; the token tells them apart.
	DownloadPath = "/etcd-restore/v1/snapshot"

	// maxDownloads is how many run at a time, and maxTenantDownloads how many
	// of them for one tenant, whose node may read as slowly as it likes. A
	// token has one: a new one ends the one before.
	maxDownloads       = 32
	maxTenantDownloads = 2
	// downloadTime is how long one may take. A node that takes longer to
	// start is replaced anyway (the class's health check).
	downloadTime = 15 * time.Minute
	// storeAnswers is how long the store has to begin its answer.
	storeAnswers = 30 * time.Second
)

var downloadURL = regexp.MustCompile(`^https?://`)

// Downloads serves the snapshots of the restores under way.
type Downloads struct {
	mu      sync.Mutex
	clients map[string]*http.Client // by the store's CA
	bySum   map[string]download
	running map[string]*transfer // by the token's hash
}

// download is what one token opens.
type download struct {
	address, tenant string
	client          *http.Client
}

// transfer is a download under way.
type transfer struct {
	tenant string
	stop   context.CancelFunc
}

// NewDownloads returns a Downloads with nothing in it.
func NewDownloads() *Downloads {
	return &Downloads{running: map[string]*transfer{}, clients: map[string]*http.Client{}}
}

// clientFor returns the client for a store with this CA, or nil when the CA
// is none.
func (d *Downloads) clientFor(ca []byte) *http.Client {
	if c := d.clients[string(ca)]; c != nil {
		return c
	}
	roots, err := objectstore.Roots(ca)
	if err != nil {
		return nil
	}
	c := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: storeAnswers, DisableCompression: true,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		// The address is good only where it was signed for.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	d.clients[string(ca)] = c
	return c
}

// Set replaces every download with those of the Secrets, and returns the
// names of the Secrets that hold none. It ends those under way whose token is
// gone.
func (d *Downloads) Set(secrets []*corev1.Secret) (skipped []string) {
	m := map[string]download{}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range secrets {
		sum, address := string(s.Data[KeySHA256]), string(s.Data[KeyURL])
		if _, err := url.Parse(address); err != nil || !downloadURL.MatchString(address) || !hexSum.MatchString(sum) {
			skipped = append(skipped, s.Name)
			continue
		}
		client := d.clientFor(s.Data[KeyCA])
		if client == nil {
			skipped = append(skipped, s.Name)
			continue
		}
		m[sum] = download{address, s.Labels[labelTenant], client}
	}
	d.bySum = m
	for sum, t := range d.running {
		if _, wanted := m[sum]; !wanted {
			t.stop()
		}
	}
	return skipped
}

// begin takes a place for the token's download. It returns the download, a
// context that ends when the download has to, and what gives the place back;
// or the status to refuse it with.
func (d *Downloads) begin(ctx context.Context, token string) (download, context.Context, func(), int) {
	sum := Sum(token)
	d.mu.Lock()
	defer d.mu.Unlock()
	w, found := d.bySum[sum]
	if !found {
		return download{}, nil, nil, http.StatusUnauthorized
	}
	if before := d.running[sum]; before != nil {
		before.stop()
		delete(d.running, sum)
	}
	same := 0
	for _, t := range d.running {
		if t.tenant == w.tenant {
			same++
		}
	}
	if same >= maxTenantDownloads || len(d.running) >= maxDownloads {
		return download{}, nil, nil, http.StatusServiceUnavailable
	}
	ctx, stop := context.WithTimeout(ctx, downloadTime)
	t := &transfer{w.tenant, stop}
	d.running[sum] = t
	return w, ctx, func() {
		stop()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.running[sum] == t {
			delete(d.running, sum)
		}
	}, 0
}

func (d *Downloads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if r.Method != http.MethodGet {
		http.Error(w, "only GET", http.StatusMethodNotAllowed)
		return
	}
	if !strings.EqualFold(scheme, "Bearer") {
		token = ""
	}
	from, ctx, end, refused := d.begin(r.Context(), strings.TrimSpace(token))
	switch refused {
	case 0:
		defer end()
	case http.StatusUnauthorized:
		http.Error(w, "no restore is under way with this token", http.StatusUnauthorized)
		return
	default:
		w.Header().Set("Retry-After", "15")
		http.Error(w, "too many downloads at a time", http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from.address, nil)
	if err != nil {
		http.Error(w, "the snapshot has no address", http.StatusBadGateway)
		return
	}
	resp, err := from.client.Do(req)
	if err != nil {
		// The error has the signed address in it.
		slog.Error("the store does not answer for a restore", "store", req.URL.Host, "error", errors.Unwrap(err))
		http.Error(w, "the store does not answer", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		slog.Error("the store refuses the snapshot of a restore", "store", req.URL.Host, "status", resp.StatusCode)
		http.Error(w, "the store does not give the snapshot", http.StatusBadGateway)
		return
	}
	// A large snapshot takes longer than what the gateway else allows.
	answer := http.NewResponseController(w)
	if err := answer.SetWriteDeadline(time.Now().Add(downloadTime)); err != nil {
		slog.Warn("a download keeps the usual time limit", "error", err)
	}
	// One that has to end does so also while the node reads nothing.
	defer context.AfterFunc(ctx, func() { _ = answer.SetWriteDeadline(time.Now()) })()
	if l := resp.Header.Get("Content-Length"); l != "" {
		w.Header().Set("Content-Length", l)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.Copy(w, resp.Body); err != nil {
		// Cut the connection, so that the node does not take a part for the whole.
		panic(http.ErrAbortHandler)
	}
}
