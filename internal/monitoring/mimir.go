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
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"sigs.k8s.io/yaml"
)

// PlatformRuleNamespace is the rule namespace of every tenant that holds
// the platform's rules; Mimir protects it (ruler_protected_namespaces).
const PlatformRuleNamespace = "kurnik-platform"

// pathAlertmanagerConfig is a tenant's Alertmanager configuration.
const pathAlertmanagerConfig = "/api/v1/alerts"

// platformRules is the rule group the platform keeps in every tenant's
// PlatformRuleNamespace.
//
//go:embed platform-rules.yaml
var platformRules []byte

// PlatformRuleGroup is the name of that group; it carries a version.
var PlatformRuleGroup = func() string {
	var g struct{ Name string }
	if err := yaml.Unmarshal(platformRules, &g); err != nil || g.Name == "" {
		panic("platform-rules.yaml has no group name")
	}
	return g.Name
}()

// Mimir talks to Mimir's own API for what only the platform may do. It
// reaches Mimir directly, never through the gateway.
type Mimir struct {
	// URL is Mimir's HTTP address, such as http://mimir.kurnik-monitoring.svc:9009.
	URL  string
	HTTP *http.Client
}

// DeleteTenant removes everything Mimir keeps for a tenant: its rule
// groups (the platform's protected namespace too), its Alertmanager
// configuration and, through a deletion mark the compactor acts on, its
// blocks. It can be repeated.
func (m *Mimir) DeleteTenant(ctx context.Context, tenant string) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	code, body, err := m.do(ctx, http.MethodGet, "/prometheus/config/v1/rules", tenant)
	if err != nil {
		return err
	}
	var namespaces map[string]any
	switch code {
	case http.StatusOK:
		if err := yaml.Unmarshal(body, &namespaces); err != nil {
			return fmt.Errorf("reading the rule groups of %s: %w", tenant, err)
		}
	case http.StatusNotFound: // no rule groups
	default:
		return fmt.Errorf("listing the rule groups of %s: %d %s", tenant, code, short(body))
	}
	for ns := range namespaces {
		code, body, err := m.do(ctx, http.MethodDelete, "/prometheus/config/v1/rules/"+url.PathEscape(ns), tenant)
		if err != nil {
			return err
		}
		if code != http.StatusAccepted && code != http.StatusOK && code != http.StatusNotFound {
			return fmt.Errorf("deleting rule namespace %s of %s: %d %s", ns, tenant, code, short(body))
		}
	}
	steps := []struct{ method, path, what string }{
		{http.MethodDelete, pathAlertmanagerConfig, "the Alertmanager configuration"},
		{http.MethodPost, "/compactor/delete_tenant", "the blocks"},
	}
	for _, s := range steps {
		code, body, err := m.do(ctx, s.method, s.path, tenant)
		if err != nil {
			return err
		}
		if code != http.StatusOK && code != http.StatusAccepted && code != http.StatusNotFound {
			return fmt.Errorf("deleting %s of %s: %d %s", s.what, tenant, code, short(body))
		}
	}
	return nil
}

// SetPlatformRules writes the platform's rule group into the tenant's
// protected namespace, after deleting groups of earlier versions there (a
// version change then needs no spare slot under the tenant's rule group
// limit). It can be repeated.
func (m *Mimir) SetPlatformRules(ctx context.Context, tenant string) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	path := "/prometheus/config/v1/rules/" + PlatformRuleNamespace
	code, body, err := m.do(ctx, http.MethodGet, path, tenant)
	if err != nil {
		return err
	}
	var groups map[string][]struct{ Name string }
	switch code {
	case http.StatusOK:
		if err := yaml.Unmarshal(body, &groups); err != nil {
			return fmt.Errorf("reading the platform rules of %s: %w", tenant, err)
		}
	case http.StatusNotFound:
	default:
		return fmt.Errorf("reading the platform rules of %s: %d %s", tenant, code, short(body))
	}
	for _, g := range groups[PlatformRuleNamespace] {
		if g.Name == PlatformRuleGroup {
			continue
		}
		code, body, err := m.do(ctx, http.MethodDelete, path+"/"+url.PathEscape(g.Name), tenant)
		if err != nil {
			return err
		}
		if code != http.StatusAccepted && code != http.StatusOK && code != http.StatusNotFound {
			return fmt.Errorf("deleting old platform rule group %s of %s: %d %s", g.Name, tenant, code, short(body))
		}
	}
	code, body, err = m.send(ctx, http.MethodPost, path, tenant, platformRules, "application/yaml")
	if err != nil {
		return err
	}
	if code != http.StatusAccepted && code != http.StatusOK {
		return fmt.Errorf("writing the platform rules of %s: %d %s", tenant, code, short(body))
	}
	return nil
}

// DeletePlatformRules deletes the platform's rule namespace of a tenant
// whose monitoring is off. It can be repeated.
func (m *Mimir) DeletePlatformRules(ctx context.Context, tenant string) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	code, body, err := m.do(ctx, http.MethodDelete, "/prometheus/config/v1/rules/"+PlatformRuleNamespace, tenant)
	if err != nil {
		return err
	}
	if code != http.StatusAccepted && code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("deleting the platform rules of %s: %d %s", tenant, code, short(body))
	}
	return nil
}

// SetAlertmanagerConfig writes the tenant's Alertmanager configuration. It can
// be repeated.
func (m *Mimir) SetAlertmanagerConfig(ctx context.Context, tenant string, config []byte) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	body, err := yaml.Marshal(map[string]string{"alertmanager_config": string(config)})
	if err != nil {
		return err
	}
	code, out, err := m.send(ctx, http.MethodPost, pathAlertmanagerConfig, tenant, body, "application/yaml")
	if err != nil {
		return err
	}
	if code != http.StatusCreated && code != http.StatusOK {
		return fmt.Errorf("writing the Alertmanager configuration of %s: %d %s", tenant, code, short(out))
	}
	return nil
}

// DeleteAlertmanagerConfig takes the tenant back to the configuration that
// sends alerts nowhere. It can be repeated.
func (m *Mimir) DeleteAlertmanagerConfig(ctx context.Context, tenant string) error {
	if tenant == "" {
		return errors.New("no tenant")
	}
	code, out, err := m.do(ctx, http.MethodDelete, pathAlertmanagerConfig, tenant)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusAccepted && code != http.StatusNotFound {
		return fmt.Errorf("deleting the Alertmanager configuration of %s: %d %s", tenant, code, short(out))
	}
	return nil
}

func (m *Mimir) do(ctx context.Context, method, path, tenant string) (int, []byte, error) {
	return m.send(ctx, method, path, tenant, nil, "")
}

func (m *Mimir) send(ctx context.Context, method, path, tenant string, body []byte, contentType string) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(m.URL, "/")+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set(HeaderTenant, tenant)
	// Only the platform may change its protected namespace; this client
	// is the platform.
	req.Header.Set(headerProtection, PlatformRuleNamespace)
	c := m.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

func short(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
