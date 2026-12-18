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

// The read API (contract monitoring.md, section 8): an aggregated
// Kubernetes API through which a tenant's members query its metrics with
// their own Kubernetes credentials. The Kubernetes API server
// authenticates the caller and authorizes `get` on the subresource
// tenants/prometheus of the Tenant (group monitoring.kurnik.run) before it
// forwards the request here. This handler accepts only requests that
// carry the API server's front-proxy client certificate, and authorizes
// the caller the API server names once more with a SubjectAccessReview.

package monitoring

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// API group and version of the read API.
const (
	APIGroup   = "monitoring.kurnik.run"
	APIVersion = "v1alpha1"
	apiPrefix  = "/apis/" + APIGroup + "/" + APIVersion
)

// readPaths are the Prometheus HTTP API reads a tenant member may make,
// after /apis/monitoring.kurnik.run/v1alpha1/tenants/<tenant>/prometheus.
var readPaths = regexp.MustCompile(`^/api/v1/(query|query_range|query_exemplars|series|labels|label/[A-Za-z_][A-Za-z0-9_]*/values|metadata|rules|alerts|status/buildinfo)$`)

// tenantName is a Tenant's name (a DNS label).
var tenantName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// TenantIDs finds the Mimir tenant id of a Tenant by name ("" when there
// is no such Tenant or its monitoring is off).
type TenantIDs func(ctx context.Context, tenant string) (string, error)

// FrontProxySettings are the API server's front-proxy settings, as every
// cluster publishes them in kube-system/extension-apiserver-authentication.
type FrontProxySettings struct {
	// CA is the PEM bundle that signs the API server's client certificate.
	CA []byte
	// AllowedNames are the common names that certificate may carry. None
	// would mean any certificate the CA signed, which the read API refuses:
	// where that CA also signs user certificates, a user could pose as the
	// API server.
	AllowedNames []string
	// UserHeaders, GroupHeaders and ExtraPrefixes name the headers that
	// carry the authenticated caller (empty: X-Remote-User,
	// X-Remote-Group, X-Remote-Extra-).
	UserHeaders, GroupHeaders, ExtraPrefixes []string
}

// FrontProxy says which client certificates are the API server's, and
// reads the caller the API server authenticated.
type FrontProxy struct {
	mu sync.RWMutex
	s  FrontProxySettings
	ca *x509.CertPool
}

// Set replaces the settings. It refuses settings with no CA or no allowed
// names and then keeps the ones it had.
func (f *FrontProxy) Set(s FrontProxySettings) error {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(s.CA) {
		return errors.New("no front-proxy CA: the API server has no front proxy configured")
	}
	if len(s.AllowedNames) == 0 {
		return errors.New("the front proxy has no allowed names (--requestheader-allowed-names): " +
			"the read API cannot tell the API server's certificate from other certificates its CA signed")
	}
	if len(s.UserHeaders) == 0 {
		s.UserHeaders = []string{"X-Remote-User"}
	}
	if len(s.GroupHeaders) == 0 {
		s.GroupHeaders = []string{"X-Remote-Group"}
	}
	if len(s.ExtraPrefixes) == 0 {
		s.ExtraPrefixes = []string{"X-Remote-Extra-"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s, f.ca = s, pool
	return nil
}

// Caller is the user the API server authenticated.
type Caller struct {
	User   string
	Groups []string
	Extra  map[string][]string
}

// Verify checks that the request came from the API server, by its client
// certificate, and returns the caller it names (User is empty when it
// names none).
func (f *FrontProxy) Verify(r *http.Request) (Caller, bool) {
	state := r.TLS
	if state == nil || len(state.PeerCertificates) == 0 {
		return Caller{}, false
	}
	f.mu.RLock()
	s, pool := f.s, f.ca
	f.mu.RUnlock()
	if pool == nil {
		return Caller{}, false
	}
	leaf := state.PeerCertificates[0]
	inter := x509.NewCertPool()
	for _, c := range state.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return Caller{}, false
	}
	if !slices.Contains(s.AllowedNames, leaf.Subject.CommonName) {
		return Caller{}, false
	}
	c := Caller{}
	for _, h := range s.UserHeaders {
		if v := r.Header.Get(h); v != "" {
			c.User = v
			break
		}
	}
	for _, h := range s.GroupHeaders {
		c.Groups = append(c.Groups, r.Header.Values(h)...)
	}
	for name, values := range r.Header {
		for _, p := range s.ExtraPrefixes {
			if len(name) <= len(p) || !strings.EqualFold(name[:len(p)], p) {
				continue
			}
			key, err := url.PathUnescape(strings.ToLower(name[len(p):]))
			if err != nil {
				continue
			}
			if c.Extra == nil {
				c.Extra = map[string][]string{}
			}
			c.Extra[key] = append(c.Extra[key], values...)
		}
	}
	return c, true
}

// Authorizer asks whether a caller may read a tenant's metrics, that is
// `get` on tenants/prometheus of the group monitoring.kurnik.run, name
// tenant. The API server has asked the same before it forwarded the
// request; the read API asks again so that it never relies on the network
// alone to keep other callers out.
type Authorizer func(ctx context.Context, c Caller, tenant string) (allowed bool, reason string, err error)

// apiTenantKey carries the Mimir tenant id from the handler to Rewrite.
type apiTenantKey struct{}

// NewAPI returns the read API's handler, which forwards allowed reads to
// Mimir at upstream for the tenant the path names.
func NewAPI(upstream *url.URL, front *FrontProxy, ids TenantIDs, authz Authorizer) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			// Nothing of the caller's reaches Mimir but the query.
			r.Out.Header = http.Header{}
			r.Out.Header.Set(HeaderTenant, tenantOrNone(r.In.Context().Value(apiTenantKey{})))
			r.Out.Header.Set("Accept", "application/json")
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := front.Verify(r)
		if ok && caller.User == "" {
			apiStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "the request names no user")
			return
		}
		if !ok {
			apiStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "only the Kubernetes API server may call this API")
			return
		}
		if badPath.MatchString(r.URL.EscapedPath()) {
			apiStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the path is not canonical")
			return
		}
		if r.URL.Path == apiPrefix || r.URL.Path == apiPrefix+"/" {
			discovery(w)
			return
		}
		rest, found := strings.CutPrefix(r.URL.Path, apiPrefix+"/tenants/")
		if !found {
			apiStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "no such path")
			return
		}
		name, sub, _ := strings.Cut(rest, "/")
		sub, found = strings.CutPrefix(sub, "prometheus")
		if !found || !tenantName.MatchString(name) || !readPaths.MatchString(sub) {
			apiStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
				"the read API serves GET "+apiPrefix+"/tenants/<tenant>/prometheus/api/v1/{query,query_range,"+
					"query_exemplars,series,labels,label/<name>/values,metadata,rules,alerts,status/buildinfo}")
			return
		}
		if r.Method != http.MethodGet {
			apiStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "the read API only reads: use GET")
			return
		}
		allowed, reason, err := authz(r.Context(), caller, name)
		if err != nil {
			slog.Error("read API: authorization failed", "tenant", name, "user", caller.User, "error", err)
			apiStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable,
				"cannot check access now; try again later")
			return
		}
		if !allowed {
			msg := "user " + caller.User + " may not read the metrics of tenant " + name +
				": ask the tenant's owner or the platform admin (needs get on tenants/prometheus in " + APIGroup + ")"
			if reason != "" {
				msg += ": " + reason
			}
			apiStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, msg)
			return
		}
		id, err := ids(r.Context(), name)
		if err != nil {
			slog.Error("read API: reading the Tenant failed", "tenant", name, "error", err)
			apiStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable,
				"cannot read the Tenant now; try again later")
			return
		}
		if id == "" {
			apiStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
				"tenant "+name+" does not exist or its managed monitoring is off (quota metrics.activeSeries is 0)")
			return
		}
		out := r.Clone(context.WithValue(r.Context(), apiTenantKey{}, id))
		out.URL.Path = "/prometheus" + sub
		out.URL.RawPath = ""
		out.Body = http.NoBody
		out.ContentLength = 0
		proxy.ServeHTTP(w, out)
	})
}

// discovery answers the API server's discovery of this group version.
func discovery(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
		TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"},
		GroupVersion: APIGroup + "/" + APIVersion,
		APIResources: []metav1.APIResource{
			{Name: "tenants", SingularName: "tenant", Kind: "TenantMetrics", Verbs: metav1.Verbs{}},
			{Name: "tenants/prometheus", Kind: "TenantMetrics", Verbs: metav1.Verbs{"get"}},
		},
	})
}

// apiStatus writes a Kubernetes Status, which kubectl and the console show.
func apiStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Code: int32(code), Reason: reason, Message: msg,
	})
}

func tenantOrNone(v any) string {
	if s, _ := v.(string); s != "" {
		return s
	}
	return noTenant
}
