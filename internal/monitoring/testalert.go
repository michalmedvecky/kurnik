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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TestAlertFor is how long a test alert fires. Until its end Alertmanager tries
// again when it is not delivered.
const TestAlertFor = 90 * time.Second

// SendTestAlert gives the tenant's Alertmanager a test alert for one receiver.
// Mimir reads a new configuration only after some seconds; until it has the
// receiver, the alert goes nowhere, so it is sent again with the same id. Once
// it went out, that changes nothing. started is when it was sent first.
func (m *Mimir) SendTestAlert(ctx context.Context, tenant, receiver, id string, started time.Time) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	body, err := json.Marshal([]map[string]any{{
		"labels": map[string]string{"alertname": TestAlertName, "severity": "test", labelTestReceiver: receiver, labelTest: id},
		"annotations": map[string]string{"summary": "This is a test from kurnik: alerts are sent here by the receiver " +
			receiver},
		"startsAt": started.UTC().Format(time.RFC3339),
		"endsAt":   started.Add(TestAlertFor).UTC().Format(time.RFC3339),
	}})
	if err != nil {
		return err
	}
	code, out, err := m.send(ctx, http.MethodPost, "/alertmanager/api/v2/alerts", tenant, body, "application/json")
	if err != nil {
		return err
	}
	// A tenant whose configuration Mimir has not read yet has no Alertmanager
	// that is not the fallback; that one takes the alert too.
	if code != http.StatusOK {
		return fmt.Errorf("sending a test alert of %s: %d %s", tenant, code, short(out))
	}
	return nil
}

// Deliveries counts the requests that a tenant's Alertmanager made to deliver
// messages of one kind, such as email, since Mimir started.
type Deliveries struct{ Total, Failed int64 }

// Integration is Alertmanager's name for the receiver's kind.
func Integration(email, slack bool) string {
	switch {
	case email:
		return "email"
	case slack:
		return "slack"
	}
	return "webhook"
}

// Deliveries reads them from Mimir's own metrics, which name no receiver.
func (m *Mimir) Deliveries(ctx context.Context, tenant, integration string) (Deliveries, error) {
	var d Deliveries
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(m.URL, "/")+"/metrics", nil)
	if err != nil {
		return d, err
	}
	c := m.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return d, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("reading Mimir's metrics: %d", resp.StatusCode)
	}
	return parseDeliveries(resp.Body, tenant, integration)
}

func parseDeliveries(r io.Reader, tenant, integration string) (Deliveries, error) {
	const prefix = "cortex_alertmanager_notification_requests_"
	var d Deliveries
	s := bufio.NewScanner(r)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		line, ok := strings.CutPrefix(s.Text(), prefix)
		// Neither a tenant's id nor an integration has a quote or a backslash.
		if !ok || !strings.Contains(line, fmt.Sprintf("user=%q", tenant)) ||
			!strings.Contains(line, fmt.Sprintf("integration=%q", integration)) {
			continue
		}
		name, _, _ := strings.Cut(line, "{")
		_, value, _ := strings.Cut(line, "} ")
		value, _, _ = strings.Cut(value, " ") // a timestamp may follow
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return d, fmt.Errorf("reading Mimir's metrics: %w", err)
		}
		switch name {
		case "total":
			d.Total += int64(n)
		case "failed_total":
			d.Failed += int64(n)
		}
	}
	return d, s.Err()
}
