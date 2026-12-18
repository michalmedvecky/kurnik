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
	"strings"
	"testing"
	"time"
)

func TestPushGauges(t *testing.T) {
	var path, tenant, ctype, body string
	answer := `{}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, tenant, ctype = r.URL.Path, r.Header.Get(HeaderTenant), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	m := &Mimir{URL: srv.URL}
	now := time.Unix(1_800_000_000, 0)
	g := []Gauge{
		{Name: "kurnik_tenant_quota", Labels: map[string]string{"resource": "vcpus"}, Value: 20},
		{Name: "kurnik_tenant_quota", Labels: map[string]string{"resource": "clusters"}, Value: 3},
		{Name: "kurnik_pool_replicas", Labels: map[string]string{"pool": "md-0", "cluster": "web"}, Value: 2},
	}
	if err := m.PushGauges(context.Background(), "team-a_u", now, g); err != nil {
		t.Fatal(err)
	}
	if path != "/otlp/v1/metrics" || tenant != "team-a_u" || ctype != "application/json" {
		t.Errorf("sent %s for %q as %q", path, tenant, ctype)
	}
	for _, want := range []string{
		`"service.name","value":{"stringValue":"kurnik-platform"}`,
		`{"name":"kurnik_tenant_quota","gauge":{"dataPoints":[{"attributes":[{"key":"resource","value":{"stringValue":"vcpus"}}],"timeUnixNano":"1800000000000000000","asDouble":20},`,
		`"attributes":[{"key":"cluster","value":{"stringValue":"web"}},{"key":"pool","value":{"stringValue":"md-0"}}]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s:\n%s", want, body)
		}
	}
	if strings.Count(body, `"name":"kurnik_tenant_quota"`) != 1 {
		t.Errorf("one metric per name expected: %s", body)
	}

	// Mimir 3.2's answer when it drops samples (snake case, a number), and
	// the OTLP JSON mapping's camel case.
	for _, a := range []string{
		`{"partial_success":{"rejected_data_points":2,"error_message":"err-mimir-max-series-per-user"}}`,
		`{"partialSuccess":{"rejectedDataPoints":"2","errorMessage":"per-user series limit"}}`,
	} {
		answer = a
		if err := m.PushGauges(context.Background(), "team-a_u", now, g); err == nil || !strings.Contains(err.Error(), "2 of 3 dropped") {
			t.Errorf("partial success %s not reported: %v", a, err)
		}
	}
	answer = `{"partial_success":{}}`
	if err := m.PushGauges(context.Background(), "team-a_u", now, g); err != nil {
		t.Errorf("an empty partial success is no error: %v", err)
	}
	if err := m.PushGauges(context.Background(), "team-a_u", now, []Gauge{{Name: "bad-name"}}); err == nil {
		t.Error("a bad metric name was sent")
	}
}
