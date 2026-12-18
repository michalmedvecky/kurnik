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
// forwards the request here; this handler accepts only requests that
// carry the API server's front-proxy client certificate.

package monitoring

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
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

// FrontProxy says which client certificates are the API server's.
type FrontProxy struct {
	mu           sync.RWMutex
	pool         *x509.CertPool
	allowedNames []string
}

// Set replaces the trusted CA bundle (PEM) and the allowed common names
// (none: any certificate the CA signed).
func (f *FrontProxy) Set(caPEM []byte, allowedNames []string) bool {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pool, f.allowedNames = pool, allowedNames
	return true
}

// Verify checks a client certificate chain presented on a TLS connection.
func (f *FrontProxy) Verify(state *tls.ConnectionState) bool {
	if state == nil || len(state.PeerCertificates) == 0 {
		return false
	}
	f.mu.RLock()
	pool, names := f.pool, f.allowedNames
	f.mu.RUnlock()
	if pool == nil {
		return false
	}
	leaf := state.PeerCertificates[0]
	inter := x509.NewCertPool()
	for _, c := range state.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return false
	}
	return len(names) == 0 || slices.Contains(names, leaf.Subject.CommonName)
}

// apiTenantKey carries the Mimir tenant id from the handler to Rewrite.
type apiTenantKey struct{}

// NewAPI returns the read API's handler, which forwards allowed reads to
// Mimir at upstream for the tenant the path names.
func NewAPI(upstream *url.URL, front *FrontProxy, ids TenantIDs) http.Handler {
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
		if !front.Verify(r.TLS) {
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
		rest, ok := strings.CutPrefix(r.URL.Path, apiPrefix+"/tenants/")
		if !ok {
			apiStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "no such path")
			return
		}
		name, sub, _ := strings.Cut(rest, "/")
		sub, ok = strings.CutPrefix(sub, "prometheus")
		if !ok || !tenantName.MatchString(name) || !readPaths.MatchString(sub) {
			apiStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
				"the read API serves GET "+apiPrefix+"/tenants/<tenant>/prometheus/api/v1/{query,query_range,series,"+
					"labels,label/<name>/values,metadata,rules,alerts}")
			return
		}
		if r.Method != http.MethodGet {
			apiStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "the read API only reads: use GET")
			return
		}
		id, err := ids(r.Context(), name)
		if err != nil {
			apiStatus(w, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "cannot read the Tenant: "+err.Error())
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
