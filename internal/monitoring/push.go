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
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// metricName is a Prometheus metric name, which Mimir keeps as is.
var metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// Gauge is one value the platform reports into a tenant's metrics: facts
// only the management cluster knows, such as the tenant's quota and what
// its clusters reserve (contract section 7a).
type Gauge struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// PushGauges writes gauges into a tenant's metrics, stamped now, through
// Mimir's OTLP endpoint (JSON). An empty list writes nothing.
func (m *Mimir) PushGauges(ctx context.Context, tenant string, now time.Time, gauges []Gauge) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	if len(gauges) == 0 {
		return nil
	}
	body, err := otlpGauges(now, gauges)
	if err != nil {
		return err
	}
	code, out, err := m.send(ctx, http.MethodPost, "/otlp/v1/metrics", tenant, body, "application/json")
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusAccepted {
		return fmt.Errorf("writing platform metrics of %s: %d %s", tenant, code, short(out))
	}
	// Mimir answers 200 with a partial success when it dropped samples
	// (over the tenant's limits, for one). Mimir writes the field names in
	// snake case, the OTLP JSON mapping in camel case: take both.
	var resp struct {
		Snake struct {
			Rejected json.Number `json:"rejected_data_points"`
			Message  string      `json:"error_message"`
		} `json:"partial_success"`
		Camel struct {
			Rejected json.Number `json:"rejectedDataPoints"`
			Message  string      `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(out, &resp) == nil {
		n, msg := resp.Snake.Rejected, resp.Snake.Message
		if n == "" {
			n, msg = resp.Camel.Rejected, resp.Camel.Message
		}
		if rejected, _ := n.Int64(); rejected > 0 {
			return fmt.Errorf("writing platform metrics of %s: %d of %d dropped: %s", tenant, rejected, len(gauges),
				short([]byte(msg)))
		}
	}
	return nil
}

// otlpGauges encodes gauges as an OTLP ExportMetricsServiceRequest, one
// metric per name.
func otlpGauges(now time.Time, gauges []Gauge) ([]byte, error) {
	type kv struct {
		Key   string            `json:"key"`
		Value map[string]string `json:"value"`
	}
	type point struct {
		Attributes   []kv    `json:"attributes,omitempty"`
		TimeUnixNano string  `json:"timeUnixNano"`
		AsDouble     float64 `json:"asDouble"`
	}
	type metric struct {
		Name  string `json:"name"`
		Gauge struct {
			DataPoints []point `json:"dataPoints"`
		} `json:"gauge"`
	}
	ts := strconv.FormatInt(now.UnixNano(), 10)
	var order []string
	byName := map[string]*metric{}
	for _, g := range gauges {
		if !metricName.MatchString(g.Name) {
			return nil, fmt.Errorf("metric name %q", g.Name)
		}
		m := byName[g.Name]
		if m == nil {
			m = &metric{Name: g.Name}
			byName[g.Name] = m
			order = append(order, g.Name)
		}
		keys := make([]string, 0, len(g.Labels))
		for k := range g.Labels {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		p := point{TimeUnixNano: ts, AsDouble: g.Value}
		for _, k := range keys {
			p.Attributes = append(p.Attributes, kv{Key: k, Value: map[string]string{"stringValue": g.Labels[k]}})
		}
		m.Gauge.DataPoints = append(m.Gauge.DataPoints, p)
	}
	metrics := make([]metric, 0, len(order))
	for _, n := range order {
		metrics = append(metrics, *byName[n])
	}
	return json.Marshal(map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": map[string]any{"attributes": []kv{
			{Key: "service.name", Value: map[string]string{"stringValue": "kurnik-platform"}},
		}},
		"scopeMetrics": []any{map[string]any{
			"scope":   map[string]string{"name": "kurnik-operator"},
			"metrics": metrics,
		}},
	}}})
}
