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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	idA = "team-a_0f8fad5b-d9cb-469f-a165-70867728950e"
	idB = "team-b_7c9e6679-7425-40de-944b-e07fc1f90ae7"
)

// upstream records what reaches Mimir.
type upstream struct {
	got *http.Request
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.got = r
	_, _ = io.WriteString(w, "mimir")
}

func gateway(t *testing.T) (*Gateway, *upstream) {
	t.Helper()
	up := &upstream{}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	creds := &Credentials{}
	creds.Set(map[string]Credential{
		Sum("writer-a"): {TenantID: idA, Role: RoleWrite},
		Sum("reader-a"): {TenantID: idA, Role: RoleRead},
		Sum("writer-b"): {TenantID: idB, Role: RoleWrite},
	})
	return New(u, creds), up
}

func TestGateway(t *testing.T) {
	cases := []struct {
		name, method, target, token string
		header                      map[string]string
		want                        int
		tenant                      string
	}{
		{"no token", "POST", "/api/v1/push", "", nil, 401, ""},
		{"unknown token", "POST", "/api/v1/push", "nobody", nil, 401, ""},
		{"basic auth is not a token", "POST", "/api/v1/push", "", map[string]string{"Authorization": "Basic d3JpdGVyLWE6"}, 401, ""},
		{"writer pushes", "POST", "/api/v1/push", "writer-a", nil, 200, idA},
		{"writer pushes OTLP", "POST", "/otlp/v1/metrics", "writer-b", nil, 200, idB},
		{"tenant header of the caller is replaced", "POST", "/api/v1/push", "writer-a",
			map[string]string{HeaderTenant: idB}, 200, idA},
		{"federation is not passed", "POST", "/api/v1/push", "writer-a",
			map[string]string{HeaderTenant: idA + "|" + idB}, 200, idA},
		{"the tenant header cannot be made hop-by-hop", "POST", "/api/v1/push", "writer-a",
			map[string]string{"Connection": "X-Scope-OrgID, close"}, 200, idA},
		{"nor in lower case", "POST", "/api/v1/push", "writer-a",
			map[string]string{"Connection": "x-scope-orgid"}, 200, idA},
		{"bearer is case-insensitive", "POST", "/api/v1/push", "",
			map[string]string{"Authorization": "bearer writer-a"}, 200, idA},
		{"writer may not query", "GET", "/prometheus/api/v1/query?query=up", "writer-a", nil, 403, ""},
		{"writer may not read rules", "GET", "/prometheus/config/v1/rules", "writer-a", nil, 403, ""},
		{"push needs POST", "GET", "/api/v1/push", "writer-a", nil, 403, ""},
		{"reader queries", "GET", "/prometheus/api/v1/query?query=sum(up)%2F2", "reader-a", nil, 200, idA},
		{"reader reads its rules", "GET", "/prometheus/config/v1/rules/kurnik-platform", "reader-a", nil, 200, idA},
		{"reader may not write the Alertmanager configuration", "POST", "/api/v1/alerts", "reader-a", nil, 403, ""},
		{"reader may not read the Alertmanager configuration", "GET", "/api/v1/alerts", "reader-a", nil, 403, ""},
		{"admin: shutdown", "POST", "/ingester/shutdown", "reader-a", nil, 403, ""},
		{"admin: flush", "POST", "/ingester/flush", "reader-a", nil, 403, ""},
		{"status: config", "GET", "/config", "reader-a", nil, 403, ""},
		{"status: runtime config", "GET", "/runtime_config", "reader-a", nil, 403, ""},
		{"cross-tenant: all user stats", "GET", "/distributor/all_user_stats", "reader-a", nil, 403, ""},
		{"cross-tenant: alertmanager configs", "GET", "/multitenant_alertmanager/configs", "reader-a", nil, 403, ""},
		{"tenant deletion", "POST", "/compactor/delete_tenant", "reader-a", nil, 403, ""},
		{"encoded slash", "GET", "/prometheus/api/v1/label/a%2F..%2F..%2Fconfig/values", "reader-a", nil, 400, ""},
		{"encoded dot", "GET", "/prometheus/api/v1/%2e%2e/%2e%2e/config", "reader-a", nil, 400, ""},
		{"dot segment", "GET", "/prometheus/api/v1/../../config", "reader-a", nil, 400, ""},
		{"double slash", "POST", "//api/v1/push", "writer-a", nil, 400, ""},
		{"backslash", "GET", "/prometheus/api/v1/query%5C", "reader-a", nil, 400, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, up := gateway(t)
			r := httptest.NewRequest(c.method, "http://gateway"+c.target, strings.NewReader("body"))
			// httptest parses the target as a server would, raw path included.
			if c.token != "" {
				r.Header.Set("Authorization", "Bearer "+c.token)
			}
			r.Header.Set(headerProtection, "kurnik-platform")
			for k, v := range c.header {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status %d (%s), want %d", w.Code, strings.TrimSpace(w.Body.String()), c.want)
			}
			if c.want != 200 {
				if up.got != nil {
					t.Fatal("a refused request reached Mimir")
				}
				return
			}
			if got := up.got.Header.Values(HeaderTenant); len(got) != 1 || got[0] != c.tenant {
				t.Errorf("tenant header %v, want [%s]", got, c.tenant)
			}
			if up.got.Header.Get("Authorization") != "" || up.got.Header.Get(headerProtection) != "" {
				t.Errorf("Mimir got the caller's credential or the protection override: %v", up.got.Header)
			}
		})
	}
}

func secret(name, sum, id, role string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name},
		Data: map[string][]byte{KeySHA256: []byte(sum), KeyTenantID: []byte(id), KeyRole: []byte(role)}}
}

// An agent drops a batch after a 4xx, so an unknown token is no 401 before
// the credentials are in.
func TestGatewayBeforeItsCredentials(t *testing.T) {
	creds := &Credentials{}
	u, _ := url.Parse("http://192.0.2.1")
	g := New(u, creds)
	loaded := false
	g.Ready = func() bool { return loaded }
	push := func() int {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/push", nil)
		r.Header.Set("Authorization", "Bearer x")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w.Code
	}
	if c := push(); c != http.StatusServiceUnavailable {
		t.Errorf("before: %d", c)
	}
	loaded = true
	if c := push(); c != http.StatusUnauthorized {
		t.Errorf("after: %d", c)
	}
}

func TestFromSecrets(t *testing.T) {
	shared := Sum("shared")
	m, skipped := FromSecrets([]*corev1.Secret{
		secret("good", Sum("t1"), idA, RoleWrite),
		secret("bad-role", Sum("t2"), idA, "admin"),
		secret("bad-id", Sum("t3"), "team-a", RoleWrite),
		secret("bad-sum", "abc", idA, RoleWrite),
		secret("dup-1", shared, idA, RoleWrite),
		secret("dup-2", shared, idB, RoleWrite),
		secret("same-twice-1", Sum("t4"), idB, RoleWrite),
		secret("same-twice-2", Sum("t4"), idB, RoleWrite),
	})
	if len(m) != 2 || m[Sum("t1")].TenantID != idA || m[Sum("t4")].TenantID != idB {
		t.Errorf("credentials %v", m)
	}
	if _, ok := m[shared]; ok {
		t.Error("a token claimed by two tenants is trusted")
	}
	if strings.Join(skipped, ",") != "bad-role,bad-id,bad-sum,dup-2" {
		t.Errorf("skipped %v", skipped)
	}
}

func TestNewToken(t *testing.T) {
	a, sa, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := NewToken()
	if a == b || len(a) != 43 || sa != Sum(a) || !hexSum.MatchString(sa) {
		t.Errorf("tokens %q %q sum %q", a, b, sa)
	}
}
