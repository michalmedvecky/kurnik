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

// Package monitoring is the monitoring gateway (decision 0031, contract
// monitoring.md): the only way in to Grafana Mimir for tenants. Mimir trusts
// the tenant header, and several of its endpoints ignore it altogether, so
// the gateway authenticates every request, sets the tenant from the
// credential and passes only the per-tenant paths a credential's role may
// use.
package monitoring

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Roles of a credential.
const (
	// RoleWrite may only send metrics: a workload cluster's collector.
	RoleWrite = "write"
	// RoleRead may query and manage its tenant's rules and Alertmanager
	// configuration: the console's read proxy.
	RoleRead = "read"
)

// Headers the gateway owns.
const (
	HeaderTenant = "X-Scope-OrgID"
	// headerProtection lets a caller change Mimir's protected rule
	// namespaces, where the platform's default alerts live.
	headerProtection = "X-Mimir-Ruler-Override-Namespace-Protection"
)

// noTenant is a tenant id no tenant has: a request that lost its tenant
// fails closed.
const noTenant = "kurnik-no-tenant"

// MaxBody is the largest request the gateway passes. Prometheus sends
// about 2000 samples per remote-write request, far below it.
const MaxBody = 16 << 20

// Credential is what a token stands for.
type Credential struct {
	TenantID string
	Role     string
}

// Credentials maps the SHA-256 of a token, hex, to its credential. It is
// replaced whole when the stored credentials change.
type Credentials struct {
	mu    sync.RWMutex
	bySum map[string]Credential
}

// Set replaces every credential.
func (c *Credentials) Set(m map[string]Credential) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bySum = m
}

// Lookup returns the credential of a token. Only the token's hash is
// compared, so neither the tokens nor timing say anything about another
// credential.
func (c *Credentials) Lookup(token string) (Credential, bool) {
	if token == "" {
		return Credential{}, false
	}
	sum := Sum(token)
	c.mu.RLock()
	defer c.mu.RUnlock()
	cr, ok := c.bySum[sum]
	return cr, ok
}

// route is a path a role may use, with its methods.
type route struct {
	path    *regexp.Regexp
	methods []string
	roles   []string
}

var routes = []route{
	// Writes.
	{regexp.MustCompile(`^/api/v1/push$`), []string{http.MethodPost}, []string{RoleWrite, RoleRead}},
	{regexp.MustCompile(`^/otlp/v1/metrics$`), []string{http.MethodPost}, []string{RoleWrite, RoleRead}},
	// Queries.
	{regexp.MustCompile(`^/prometheus/api/v1/(query|query_range|query_exemplars|series|labels|label/[^/]+/values|metadata|rules|alerts)$`),
		[]string{http.MethodGet, http.MethodPost}, []string{RoleRead}},
	// The tenant's own rule groups.
	{regexp.MustCompile(`^/prometheus/config/v1/rules(/[^/]+(/[^/]+)?)?$`),
		[]string{http.MethodGet, http.MethodPost, http.MethodDelete}, []string{RoleRead}},
	// The tenant's Alertmanager configuration.
	{regexp.MustCompile(`^/api/v1/alerts$`), []string{http.MethodGet, http.MethodPost, http.MethodDelete}, []string{RoleRead}},
}

// badPath matches what the gateway refuses before routing: encoded
// slashes, dots and backslashes and dot segments in the path (not the query,
// where PromQL needs them), so the allow-list does not depend on how Mimir
// cleans paths.
var badPath = regexp.MustCompile(`(?i)(%2f|%2e|%5c|\\|/\.\.?(/|$)|//)`)

// credentialKey carries the request's credential to the proxy's Rewrite.
type credentialKey struct{}

// Gateway is the HTTP handler in front of Mimir.
type Gateway struct {
	Credentials *Credentials
	// Downloads serves the snapshots of restores; nil serves none.
	Downloads *Downloads
	// Ready tells whether the credentials are loaded. Until then the gateway
	// answers 503, not 401: an agent sends a batch again after a 5xx and
	// drops it after a 4xx. Traffic can come before the pod is ready, when
	// its host restarts and the Service still lists it. Nil: always ready.
	Ready func() bool
	proxy *httputil.ReverseProxy
}

// New returns a gateway that passes allowed requests to upstream, Mimir's
// HTTP address.
func New(upstream *url.URL, creds *Credentials) *Gateway {
	p := &httputil.ReverseProxy{
		// Rewrite runs after ReverseProxy removed the hop-by-hop headers,
		// including those the caller names in Connection, so the headers
		// set here reach Mimir whatever the caller sent.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			// SetURL joins paths; keep the caller's path exactly, it was
			// checked.
			r.Out.URL.Path = r.In.URL.Path
			r.Out.URL.RawPath = r.In.URL.RawPath
			r.Out.Host = upstream.Host
			// The tenant comes from the credential alone, and nothing of
			// the caller's credential or of Mimir's escape hatches reaches
			// Mimir.
			cr, _ := r.In.Context().Value(credentialKey{}).(Credential)
			if cr.TenantID == "" {
				// Never reached through ServeHTTP; fail closed anyway.
				cr.TenantID = noTenant
			}
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del(headerProtection)
			r.Out.Header.Del(HeaderTenant)
			r.Out.Header.Set(HeaderTenant, cr.TenantID)
		},
	}
	return &Gateway{Credentials: creds, proxy: p}
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.EscapedPath()
	if badPath.MatchString(raw) {
		http.Error(w, "path not allowed", http.StatusBadRequest)
		return
	}
	if g.Ready != nil && !g.Ready() {
		http.Error(w, "credentials not loaded yet, try again", http.StatusServiceUnavailable)
		return
	}
	if g.Downloads != nil && raw == DownloadPath {
		g.Downloads.ServeHTTP(w, r)
		return
	}
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	ok = ok && strings.EqualFold(scheme, "Bearer")
	cr, found := g.Credentials.Lookup(strings.TrimSpace(token))
	if !ok || !found {
		w.Header().Set("WWW-Authenticate", `Bearer realm="kurnik metrics"`)
		http.Error(w, "a valid kurnik monitoring token is needed", http.StatusUnauthorized)
		return
	}
	allowed, pathKnown := allowed(cr.Role, r.Method, raw)
	if !allowed {
		msg := "not available to tenants"
		if pathKnown {
			msg = "this credential may not do that"
		}
		http.Error(w, msg, http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	g.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), credentialKey{}, cr)))
}

// allowed says whether role may call method on path, and whether the path
// is one the gateway passes at all.
func allowed(role, method, path string) (ok, known bool) {
	for _, rt := range routes {
		if !rt.path.MatchString(path) {
			continue
		}
		known = true
		if slices.Contains(rt.roles, role) && slices.Contains(rt.methods, method) {
			return true, true
		}
	}
	return false, known
}
