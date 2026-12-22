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
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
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

	// DownloadPath is the same for every download; the token tells them apart.
	DownloadPath = "/etcd-restore/v1/snapshot"

	// maxDownloads is how many run at a time, and downloadTime how long one
	// may take.
	maxDownloads = 4
	downloadTime = time.Hour
	// storeAnswers is how long the store has to begin its answer.
	storeAnswers = 30 * time.Second
)

var downloadURL = regexp.MustCompile(`^https?://`)

// Downloads serves the snapshots of the restores under way.
type Downloads struct {
	mu     sync.RWMutex
	bySum  map[string]string
	slots  chan struct{}
	client *http.Client
}

// NewDownloads returns a Downloads with nothing in it.
func NewDownloads() *Downloads {
	return &Downloads{slots: make(chan struct{}, maxDownloads), client: &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: storeAnswers, DisableCompression: true},
		// The address is good only where it was signed for.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Set replaces every download with those of the Secrets, and returns the
// names of the Secrets that hold none.
func (d *Downloads) Set(secrets []*corev1.Secret) (skipped []string) {
	m := map[string]string{}
	for _, s := range secrets {
		sum, address := string(s.Data[KeySHA256]), string(s.Data[KeyURL])
		if _, err := url.Parse(address); err != nil || !downloadURL.MatchString(address) || !hexSum.MatchString(sum) {
			skipped = append(skipped, s.Name)
			continue
		}
		m[sum] = address
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bySum = m
	return skipped
}

func (d *Downloads) lookup(token string) (string, bool) {
	sum := Sum(token)
	d.mu.RLock()
	defer d.mu.RUnlock()
	address, ok := d.bySum[sum]
	return address, ok
}

func (d *Downloads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	address, found := d.lookup(strings.TrimSpace(token))
	switch {
	case r.Method != http.MethodGet:
		http.Error(w, "only GET", http.StatusMethodNotAllowed)
		return
	case !found || !strings.EqualFold(scheme, "Bearer"):
		http.Error(w, "no restore is under way with this token", http.StatusUnauthorized)
		return
	}
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	default:
		w.Header().Set("Retry-After", "15")
		http.Error(w, "too many downloads at a time", http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, address, nil)
	if err != nil {
		http.Error(w, "the snapshot has no address", http.StatusBadGateway)
		return
	}
	resp, err := d.client.Do(req)
	if err != nil {
		// The error has the signed address in it.
		slog.Error("the store does not answer for a restore", "store", req.URL.Host)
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
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTime)); err != nil {
		slog.Warn("a download keeps the usual time limit", "error", err)
	}
	if l := resp.Header.Get("Content-Length"); l != "" {
		w.Header().Set("Content-Length", l)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.Copy(w, resp.Body); err != nil {
		// Cut the connection, so that the node does not take a part for the whole.
		panic(http.ErrAbortHandler)
	}
}
