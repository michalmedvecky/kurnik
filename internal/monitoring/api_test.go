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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// testCert makes a certificate signed by parent (self-signed when nil).
func testCert(t *testing.T, cn string, ca bool, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	if ca {
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
		tmpl.ExtKeyUsage = nil
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key
}

func TestReadAPI(t *testing.T) {
	ca, caKey := testCert(t, "front-proxy-ca", true, nil, nil)
	proxyCert, _ := testCert(t, "front-proxy-client", false, ca, caKey)
	otherCA, otherKey := testCert(t, "other-ca", true, nil, nil)
	foreign, _ := testCert(t, "front-proxy-client", false, otherCA, otherKey)
	wrongName, _ := testCert(t, "someone", false, ca, caKey)

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	front := &FrontProxy{}
	if err := front.Set(FrontProxySettings{CA: caPEM}); err == nil {
		t.Fatal("settings with no allowed names taken: any certificate of the CA would pass")
	}
	if err := front.Set(FrontProxySettings{CA: caPEM, AllowedNames: []string{"front-proxy-client"}}); err != nil {
		t.Fatal(err)
	}
	var seen *http.Request
	mimir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer mimir.Close()
	up, _ := url.Parse(mimir.URL)
	ids := func(_ context.Context, name string) (string, error) {
		if name == "team-a" {
			return "team-a_0f8fad5b-d9cb-469f-a165-70867728950e", nil
		}
		return "", nil
	}
	var asked Caller
	authz := func(_ context.Context, c Caller, tenant string) (bool, string, error) {
		asked = c
		if c.User == "broken" {
			return false, "", errors.New("API server down")
		}
		return c.User == "alice" && slices.Contains(c.Groups, "team-a-owners") && tenant != "team-c", "", nil
	}
	h := NewAPI(up, front, ids, authz)
	base := "https://api" + apiPrefix

	cases := []struct {
		name, method, path string
		cert               *x509.Certificate
		want               int
		mimirPath          string
	}{
		{"discovery", "GET", base, proxyCert, 200, ""},
		{"query", "GET", base + "/tenants/team-a/prometheus/api/v1/query?query=up", proxyCert, 200, "/prometheus/api/v1/query"},
		{"label values", "GET", base + "/tenants/team-a/prometheus/api/v1/label/job/values", proxyCert, 200,
			"/prometheus/api/v1/label/job/values"},
		{"no client certificate", "GET", base + "/tenants/team-a/prometheus/api/v1/query", nil, 401, ""},
		{"certificate of another CA", "GET", base + "/tenants/team-a/prometheus/api/v1/query", foreign, 401, ""},
		{"name not allowed", "GET", base + "/tenants/team-a/prometheus/api/v1/query", wrongName, 401, ""},
		{"write path", "GET", base + "/tenants/team-a/prometheus/api/v1/push", proxyCert, 404, ""},
		{"rules config", "GET", base + "/tenants/team-a/prometheus/config/v1/rules", proxyCert, 404, ""},
		{"admin path", "GET", base + "/tenants/team-a/prometheus/../../compactor/delete_tenant", proxyCert, 400, ""},
		{"encoded slash", "GET", base + "/tenants/team-a%2Fx/prometheus/api/v1/query", proxyCert, 400, ""},
		{"post", "POST", base + "/tenants/team-a/prometheus/api/v1/query", proxyCert, 405, ""},
		{"unknown tenant", "GET", base + "/tenants/team-b/prometheus/api/v1/query", proxyCert, 404, ""},
		{"bad tenant name", "GET", base + "/tenants/Team_A/prometheus/api/v1/query", proxyCert, 404, ""},
		{"not authorized", "GET", base + "/tenants/team-c/prometheus/api/v1/query", proxyCert, 403, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			seen = nil
			r := httptest.NewRequest(c.method, c.path, nil)
			r.Header.Set("X-Remote-User", "alice")
			r.Header.Add("X-Remote-Group", "team-a-owners")
			r.Header.Add("X-Remote-Group", "system:authenticated")
			r.Header.Set("X-Remote-Extra-Scopes%2Fx", "s1")
			r.Header.Set(HeaderTenant, "team-b_1f8fad5b-d9cb-469f-a165-70867728950e")
			r.Header.Set(headerProtection, PlatformRuleNamespace)
			r.TLS = &tls.ConnectionState{}
			if c.cert != nil {
				r.TLS.PeerCertificates = []*x509.Certificate{c.cert}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("code %d, want %d: %s", w.Code, c.want, w.Body.String())
			}
			if c.mimirPath == "" {
				if seen != nil && c.name != "discovery" {
					t.Errorf("reached Mimir at %s", seen.URL.Path)
				}
				return
			}
			if seen == nil || seen.URL.Path != c.mimirPath {
				t.Fatalf("Mimir saw %v, want %s", seen, c.mimirPath)
			}
			if got := seen.Header.Get(HeaderTenant); got != "team-a_0f8fad5b-d9cb-469f-a165-70867728950e" {
				t.Errorf("tenant header %q", got)
			}
			for _, h := range []string{headerProtection, "X-Remote-User"} {
				if seen.Header.Get(h) != "" {
					t.Errorf("header %s reached Mimir", h)
				}
			}
			if strings.Contains(c.path, "?") && seen.URL.RawQuery != "query=up" {
				t.Errorf("query %q", seen.URL.RawQuery)
			}
		})
	}
	if asked.Extra["scopes/x"][0] != "s1" || !slices.Contains(asked.Groups, "system:authenticated") {
		t.Errorf("caller read wrongly: %+v", asked)
	}

	// The caller as the API server names it decides, not the certificate.
	for user, want := range map[string]int{"": 401, "bob": 403, "broken": 503} {
		r := httptest.NewRequest("GET", base+"/tenants/team-a/prometheus/api/v1/query", nil)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{proxyCert}}
		if user != "" {
			r.Header.Set("X-Remote-User", user)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("user %q: code %d, want %d: %s", user, w.Code, want, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "API server down") {
			t.Errorf("internal error shown to the caller: %s", w.Body.String())
		}
	}
}
