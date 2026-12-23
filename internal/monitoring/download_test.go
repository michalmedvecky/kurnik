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
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDownloads(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "":
			t.Error("the node's token reached the store")
		case r.URL.Path == "/moved":
			http.Redirect(w, r, "/snapshot?sig=1", http.StatusFound)
		case r.URL.Path == "/cut":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "half")
		case r.URL.String() == "/snapshot?sig=1":
			_, _ = io.WriteString(w, "encrypted")
		default:
			http.Error(w, "SecretKeyOfTheStore", http.StatusForbidden)
		}
	}))
	defer store.Close()
	secret := func(name, sum, address string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name},
			Data: map[string][]byte{KeySHA256: []byte(sum), KeyURL: []byte(address)}}
	}
	mimir := &upstream{}
	mimirSrv := httptest.NewServer(mimir)
	defer mimirSrv.Close()
	u, _ := url.Parse(mimirSrv.URL)
	creds := &Credentials{}
	creds.Set(map[string]Credential{Sum("writer-a"): {TenantID: idA, Role: RoleWrite}})
	g := New(u, creds)
	g.Downloads = NewDownloads()
	if skipped := g.Downloads.Set([]*corev1.Secret{
		secret("good", Sum("one"), store.URL+"/snapshot?sig=1"), secret("old", Sum("two"), store.URL+"/snapshot?sig=0"),
		secret("moved", Sum("three"), store.URL+"/moved"), secret("cut", Sum("four"), store.URL+"/cut"),
		secret("file", Sum("five"), "file:///etc/passwd"), secret("plain", "one", store.URL),
	}); strings.Join(skipped, " ") != "file plain" {
		t.Errorf("skipped %v", skipped)
	}
	srv := httptest.NewServer(g)
	defer srv.Close()
	for _, tc := range []struct {
		method, path, token string
		status              int
		body                string
	}{
		{http.MethodGet, DownloadPath, "one", http.StatusOK, "encrypted"},
		{http.MethodGet, DownloadPath, "two", http.StatusBadGateway, "the store does not give the snapshot"},
		{http.MethodGet, DownloadPath, "three", http.StatusBadGateway, "the store does not give the snapshot"},
		{http.MethodGet, DownloadPath, "five", http.StatusUnauthorized, ""},
		{http.MethodGet, DownloadPath, "", http.StatusUnauthorized, ""},
		// A token opens only what it is for.
		{http.MethodGet, DownloadPath, "writer-a", http.StatusUnauthorized, ""},
		{http.MethodPost, "/api/v1/push", "one", http.StatusUnauthorized, ""},
		{http.MethodPost, DownloadPath, "one", http.StatusMethodNotAllowed, ""},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status || !strings.Contains(string(b), tc.body) || strings.Contains(string(b), "SecretKey") {
			t.Errorf("%s %s with %q: %d %s", tc.method, tc.path, tc.token, resp.StatusCode, b)
		}
	}
	if mimir.got != nil {
		t.Errorf("Mimir was asked: %s", mimir.got.URL)
	}

	// What the store cuts short does not look whole.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+DownloadPath, nil)
	req.Header.Set("Authorization", "Bearer four")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		if b, err := io.ReadAll(resp.Body); err == nil {
			t.Errorf("half a snapshot looks whole: %q", b)
		}
		_ = resp.Body.Close()
	}

}

// A store with a certificate of its own CA: only the download that names the
// CA works.
func TestDownloadsFromStoreWithOwnCA(t *testing.T) {
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "encrypted")
	}))
	defer store.Close()
	store.Config.ErrorLog = log.New(io.Discard, "", 0)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw})
	secret := func(name string, ca []byte) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name},
			Data: map[string][]byte{KeySHA256: []byte(Sum(name)), KeyURL: []byte(store.URL + "/snapshot"), KeyCA: ca}}
	}
	d := NewDownloads()
	if skipped := d.Set([]*corev1.Secret{secret("ca", ca), secret("none", nil), secret("junk", []byte("junk"))}); len(skipped) != 1 || skipped[0] != "junk" {
		t.Errorf("skipped %v", skipped)
	}
	for name, status := range map[string]int{"ca": http.StatusOK, "none": http.StatusBadGateway, "junk": http.StatusUnauthorized} {
		r := httptest.NewRequest(http.MethodGet, DownloadPath, nil)
		r.Header.Set("Authorization", "Bearer "+name)
		w := httptest.NewRecorder()
		if d.ServeHTTP(w, r); w.Code != status {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, status)
		}
	}
}

// A node that reads nothing holds up neither itself nor other tenants.
func TestDownloadsThatStall(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/small" {
			_, _ = io.WriteString(w, "encrypted")
			return
		}
		for r.Context().Err() == nil {
			if _, err := w.Write(make([]byte, 1<<20)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(store.Close)
	var secrets []*corev1.Secret
	add := func(tenant, token, path string) {
		secrets = append(secrets, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: token, Labels: map[string]string{labelTenant: tenant}},
			Data: map[string][]byte{KeySHA256: []byte(Sum(token)), KeyURL: []byte(store.URL + path)}})
	}
	for _, token := range []string{"a1", "a2", "a3"} {
		add("a", token, "/endless")
	}
	add("b", "b1", "/small")
	d := NewDownloads()
	d.Set(secrets)
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close) // after the answers are closed, which come later
	get := func(token string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	running := func() int {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.running)
	}
	for _, step := range []struct {
		token  string
		status int
	}{
		{"a1", http.StatusOK}, {"a1", http.StatusOK}, {"a1", http.StatusOK}, {"a2", http.StatusOK},
		{"a3", http.StatusServiceUnavailable}, {"b1", http.StatusOK},
	} {
		if resp := get(step.token); resp.StatusCode != step.status {
			t.Errorf("%s: %d, want %d", step.token, resp.StatusCode, step.status)
		}
	}
	d.Set(secrets[2:])
	for start := time.Now(); running() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%d downloads go on without their token", running())
		}
	}
	if resp := get("a3"); resp.StatusCode != http.StatusOK {
		t.Errorf("a3 with room again: %d", resp.StatusCode)
	}
}
