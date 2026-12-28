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
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestMimirDeleteTenant(t *testing.T) {
	const tenant = "team-a_0f8fad5b-d9cb-469f-a165-70867728950e"
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get(HeaderTenant) != tenant || r.Header.Get(headerProtection) != PlatformRuleNamespace {
			http.Error(w, "headers", http.StatusBadRequest)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte("team/x:\n- name: g\nkurnik-platform:\n- name: p\n"))
		case strings.HasPrefix(r.URL.Path, "/prometheus/"):
			w.WriteHeader(http.StatusAccepted)
		case r.URL.Path == "/api/v1/alerts":
			http.Error(w, "alertmanager storage object not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	m := &Mimir{URL: srv.URL + "/"}
	if err := m.DeleteTenant(context.Background(), tenant); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /prometheus/config/v1/rules",
		"DELETE /prometheus/config/v1/rules/kurnik-platform",
		"DELETE /prometheus/config/v1/rules/team%2Fx",
		"DELETE /api/v1/alerts",
		"POST /compactor/delete_tenant",
	}
	slices.Sort(calls[1:3])
	if !slices.Equal(calls, want) {
		t.Errorf("calls\n%v\nwant\n%v", calls, want)
	}
}

func TestMimirDeleteTenantFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/compactor/delete_tenant" {
			http.Error(w, "bucket unavailable", http.StatusInternalServerError)
			return
		}
		http.Error(w, "no rule groups found", http.StatusNotFound)
	}))
	defer srv.Close()
	err := (&Mimir{URL: srv.URL}).DeleteTenant(context.Background(), "t_x")
	if err == nil || !strings.Contains(err.Error(), "bucket unavailable") {
		t.Errorf("error %v, want the store's answer", err)
	}
	if err := (&Mimir{URL: srv.URL}).DeleteTenant(context.Background(), ""); err == nil {
		t.Error("no error for an empty tenant")
	}
}

func TestMimirSetPlatformRules(t *testing.T) {
	const tenant = "team-a_0f8fad5b-d9cb-469f-a165-70867728950e"
	var calls []string
	var posted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HeaderTenant) != tenant || r.Header.Get(headerProtection) != PlatformRuleNamespace {
			http.Error(w, "headers", http.StatusBadRequest)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		switch r.Method {
		case http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			posted = string(b)
			w.WriteHeader(http.StatusAccepted)
		case http.MethodGet:
			_, _ = w.Write([]byte("kurnik-platform:\n- name: kurnik-default-v0\n- name: " + PlatformRuleGroup + "\n"))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	if err := (&Mimir{URL: srv.URL}).SetPlatformRules(context.Background(), tenant); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /prometheus/config/v1/rules/kurnik-platform",
		"DELETE /prometheus/config/v1/rules/kurnik-platform/kurnik-default-v0",
		"POST /prometheus/config/v1/rules/kurnik-platform",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls\n%v\nwant\n%v", calls, want)
	}
	if !strings.Contains(posted, "alert: KurnikNodeNotReady") || !strings.HasPrefix(PlatformRuleGroup, "kurnik-default-v") {
		t.Errorf("posted group %q (%s)", PlatformRuleGroup, posted[:min(len(posted), 80)])
	}
}

func TestMimirDeletePlatformRules(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get(headerProtection))
		http.Error(w, "no rule groups found", http.StatusNotFound)
	}))
	defer srv.Close()
	if err := (&Mimir{URL: srv.URL}).DeletePlatformRules(context.Background(), "t_x"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"DELETE /prometheus/config/v1/rules/kurnik-platform kurnik-platform"}; !slices.Equal(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
}

func TestMimirAlertmanagerConfig(t *testing.T) {
	const tenant = "team-a_u1"
	status := http.StatusCreated
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get(HeaderTenant)+" "+string(b))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	ctx, m := context.Background(), &Mimir{URL: srv.URL}
	if err := m.SetAlertmanagerConfig(ctx, tenant, []byte("route:\n  receiver: x\n")); err != nil {
		t.Fatal(err)
	}
	status = http.StatusNotFound // nothing to delete is done
	if err := m.DeleteAlertmanagerConfig(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/v1/alerts team-a_u1 alertmanager_config: |\n  route:\n    receiver: x\n", "DELETE /api/v1/alerts team-a_u1 "}
	if !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	status = http.StatusBadRequest
	if m.SetAlertmanagerConfig(ctx, tenant, nil) == nil || m.DeleteAlertmanagerConfig(ctx, tenant) == nil {
		t.Error("a refusal is no error")
	}
	if m.SetAlertmanagerConfig(ctx, "", nil) == nil || m.DeleteAlertmanagerConfig(ctx, "") == nil {
		t.Error("no error without a tenant")
	}
}
