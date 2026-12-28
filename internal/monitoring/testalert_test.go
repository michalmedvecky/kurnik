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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseDeliveries(t *testing.T) {
	const metrics = `# TYPE cortex_alertmanager_notification_requests_total counter
cortex_alertmanager_notification_requests_total{integration="email",user="a_u"} 5
cortex_alertmanager_notification_requests_total{integration="webhook",user="a_u"} 1.2e+01
cortex_alertmanager_notification_requests_total{integration="webhook",user="aa_u"} 99
cortex_alertmanager_notification_requests_failed_total{integration="webhook",user="a_u"} 3
cortex_alertmanager_notifications_total{integration="webhook",user="a_u"} 50
`
	for _, tc := range []struct {
		tenant, kind string
		want         Deliveries
	}{
		{"a_u", Integration(false, false), Deliveries{12, 3}},
		{"a_u", Integration(true, false), Deliveries{5, 0}},
		{"a_u", Integration(false, true), Deliveries{}},
	} {
		got, err := parseDeliveries(strings.NewReader(metrics), tc.tenant, tc.kind)
		if err != nil || got != tc.want {
			t.Errorf("%s of %s: %+v, %v; want %+v", tc.kind, tc.tenant, got, err, tc.want)
		}
	}
}

func TestSendTestAlert(t *testing.T) {
	var got []struct {
		Labels           map[string]string
		StartsAt, EndsAt time.Time
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/alertmanager/api/v2/alerts" || r.Header.Get("X-Scope-OrgID") != "a_u" {
			http.Error(w, "wrong", http.StatusBadRequest)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	m := &Mimir{URL: srv.URL}
	start := time.Unix(1_800_000_000, 0)
	if err := m.SendTestAlert(context.Background(), "a_u", "ops", "id1", start); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Labels["alertname"] != TestAlertName || got[0].Labels["kurnik_receiver"] != "ops" ||
		got[0].Labels["kurnik_test"] != "id1" || !got[0].StartsAt.Equal(start) || !got[0].EndsAt.Equal(start.Add(TestAlertFor)) {
		t.Errorf("sent %+v", got)
	}
	if err := m.SendTestAlert(context.Background(), "other", "ops", "id1", start); err == nil {
		t.Error("a refusal is no error")
	}
}
