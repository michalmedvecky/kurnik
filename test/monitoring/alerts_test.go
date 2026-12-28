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

// Package monitoring has the parts of the check on kind (kind.sh) that use
// kurnik's own code against the Mimir it installs.
package monitoring

import (
	"os"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// TestAlertsAreSent sends a test alert to each kind of receiver, with the
// configuration the operator writes. kind.sh runs the other side, trusted by
// Mimir, and then looks at what came there.
func TestAlertsAreSent(t *testing.T) {
	m := &monitoring.Mimir{URL: os.Getenv("KURNIK_E2E_MIMIR")}
	tenant := os.Getenv("KURNIK_E2E_TENANT")
	if m.URL == "" || tenant == "" {
		t.Skip("set KURNIK_E2E_MIMIR and KURNIK_E2E_TENANT; test/monitoring/kind.sh does")
	}
	hook := func(name, url string, format kurnikv1.WebhookFormat) kurnikv1.AlertReceiver {
		return kurnikv1.AlertReceiver{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kurnikv1.AlertReceiverSpec{Webhook: &kurnikv1.WebhookReceiver{URL: url, Format: format}}}
	}
	const open, blocked = "https://alert-sink.default.svc", "https://alert-sink-blocked.default.svc"
	receivers := []kurnikv1.AlertReceiver{
		hook("json", open+"/json", kurnikv1.WebhookJSON),
		hook("other", open+"/other", kurnikv1.WebhookJSON),
		hook("slack", open+"/slack", kurnikv1.WebhookSlack),
		{ObjectMeta: metav1.ObjectMeta{Name: "mail"}, Spec: kurnikv1.AlertReceiverSpec{
			Email: &kurnikv1.EmailReceiver{To: []kurnikv1.EmailAddress{"ops@example.com"}}}},
		hook("blocked", blocked+"/blocked", kurnikv1.WebhookSlack),
		hook("redirect", open+"/redirect", kurnikv1.WebhookJSON),
	}
	config, err := monitoring.AlertmanagerConfig("tenant-a", receivers,
		&monitoring.MailServer{Host: "alert-sink.default.svc:25", From: "kurnik@example.com", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetAlertmanagerConfig(t.Context(), tenant, config); err != nil {
		t.Fatal(err)
	}
	// Alertmanager tries again what fails, and Mimir counts by kind: a kind has
	// one that fails, as its last.
	for _, tc := range []struct {
		name, kind string
		arrives    bool
	}{
		{"json", "webhook", true}, {"slack", "slack", true}, {"mail", "email", true},
		{"blocked", "slack", false}, {"redirect", "webhook", false},
	} {
		before, err := m.Deliveries(t.Context(), tenant, tc.kind)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for {
			if err := m.SendTestAlert(t.Context(), tenant, tc.name, tc.name, start); err != nil {
				t.Logf("%s: %v", tc.name, err)
			}
			time.Sleep(3 * time.Second)
			now, err := m.Deliveries(t.Context(), tenant, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			tried, failed := now.Total-before.Total, now.Failed-before.Failed
			if tried > 0 {
				if (tried > failed) != tc.arrives {
					t.Errorf("%s: %d tries, %d failed", tc.name, tried, failed)
				}
				break
			}
			if time.Since(start) > 80*time.Second {
				t.Fatalf("%s: nothing was tried", tc.name)
			}
		}
	}
}
