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
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

// Keys of the Secret with the installation's alerting settings (contract
// monitoring.md, section 7b).
const (
	KeySMTPHost     = "smtpHost"
	KeySMTPFrom     = "smtpFrom"
	KeySMTPUsername = "smtpUsername"
	KeySMTPPassword = "smtpPassword"
	// KeySMTPInsecure is "true" for a server without TLS.
	KeySMTPInsecure = "smtpInsecure"
	// KeyWebhookAllow has the networks, separated by commas, that webhooks may
	// reach although they are private.
	KeyWebhookAllow = "webhookAllow"
)

// MailServer is the installation's own mail server.
type MailServer struct {
	// Host is host:port. Port 465 means TLS from the start.
	Host               string
	From               string
	Username, Password string
	// Insecure sends without TLS.
	Insecure bool
}

// AlertSettings is what the administrator set for alerts.
type AlertSettings struct {
	// Mail is nil when there is no mail server.
	Mail *MailServer
	// WebhookAllow are private networks that webhooks may reach.
	WebhookAllow []netip.Prefix
}

// ParseAlertSettings reads the settings from the Secret's data. No data is no
// mail server and no allowed network. With an error it returns what could be
// read, so a mistake in the mail server leaves the allowed networks. No error
// repeats a value: any of them may have a password in the wrong place.
func ParseAlertSettings(data map[string][]byte) (AlertSettings, error) {
	var s AlertSettings
	get := func(k string) string { return strings.TrimSpace(string(data[k])) }
	allow, err := ParseNetworks(get(KeyWebhookAllow))
	if err != nil {
		return s, fmt.Errorf("%s: %w", KeyWebhookAllow, err)
	}
	s.WebhookAllow = allow
	if get(KeySMTPHost) == "" {
		return s, nil
	}
	m := &MailServer{Host: get(KeySMTPHost), From: get(KeySMTPFrom), Username: get(KeySMTPUsername),
		Password: string(data[KeySMTPPassword]), Insecure: get(KeySMTPInsecure) == "true"}
	if err := m.Validate(); err != nil {
		return s, err
	}
	s.Mail = m
	return s, nil
}

// Validate checks the settings of a mail server.
func (m MailServer) Validate() error {
	host, port, ok := strings.Cut(m.Host, ":")
	if i := strings.LastIndex(m.Host, "]:"); i > 0 { // [IPv6]:port
		host, port, ok = m.Host[:i+1], m.Host[i+2:], true
	}
	if !ok || host == "" || port == "" || strings.ContainsAny(m.Host, "/@ {}") || strings.Trim(port, "0123456789") != "" {
		return errors.New("the mail server is not host:port, without a scheme, a user or a path")
	}
	a, err := mail.ParseAddress(m.From)
	if err != nil || a.Address != m.From || strings.ContainsAny(m.From, "{}") {
		return errors.New("the sender is not a plain e-mail address")
	}
	if (m.Username == "") != (m.Password == "") {
		return errors.New("the mail server's user and password go together")
	}
	if m.Insecure && m.Username != "" {
		return errors.New("the mail server's password is not sent without TLS: leave out the user, or use TLS")
	}
	return nil
}

// ParseNetworks reads networks separated by commas.
func ParseNetworks(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, errors.New("not a list of networks such as 192.0.2.0/24")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i := range s {
		out[i] = netip.MustParsePrefix(s[i])
	}
	return out
}

var (
	// privateNetworks are blocked unless the administrator allows a part.
	privateNetworks = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "198.18.0.0/15", "fc00::/7")
	// neverReached cannot be allowed: the sending pod itself, its link, and
	// addresses that stand for others.
	neverReached = prefixes("0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "fe80::/10", "fec0::/10", "ff00::/8")
)

// WebhookBlocks are the networks that no webhook reaches: the private ones but
// for what is allowed, and own, the platform's and the tenants', always.
// Sorted and without those inside another, so the same networks give the same
// answer, and a short one: every tenant's limits have the list.
func WebhookBlocks(allow, own []netip.Prefix) []netip.Prefix {
	blocks := slices.Clone(privateNetworks)
	for _, a := range allow {
		rest := make([]netip.Prefix, 0, len(blocks))
		for _, b := range blocks {
			rest = append(rest, subtract(b, a)...)
		}
		blocks = rest
	}
	blocks = append(blocks, neverReached...)
	for _, o := range own {
		blocks = append(blocks, o.Masked())
	}
	slices.SortFunc(blocks, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	out := blocks[:0]
	for _, b := range blocks {
		if len(out) == 0 || !out[len(out)-1].Contains(b.Addr()) {
			out = append(out, b)
		}
	}
	return out
}

// subtract is what is left of p without a.
func subtract(p, a netip.Prefix) []netip.Prefix {
	switch {
	case !p.Overlaps(a):
		return []netip.Prefix{p}
	case a.Bits() <= p.Bits():
		return nil
	}
	low := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	b := p.Addr().AsSlice()
	b[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
	addr, _ := netip.AddrFromSlice(b)
	high := netip.PrefixFrom(addr, p.Bits()+1)
	return append(subtract(low, a), subtract(high, a)...)
}

// CheckWebhookURL says what is wrong with a webhook's address, as far as that
// shows without resolving its name; Mimir checks every address it connects to.
func CheckWebhookURL(raw string, allow []netip.Prefix) error {
	u, err := url.Parse(raw)
	// The error of url.Parse repeats the address, which may be a password.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.ContainsAny(raw, "{}\\ \t\r\n") {
		return errors.New("it is not an https address")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return nil //nolint:nilerr // a name
	}
	ip = ip.Unmap().WithZone("")
	for _, b := range WebhookBlocks(allow, nil) {
		if b.Contains(ip) {
			return fmt.Errorf("%s is not an address on the internet", ip)
		}
	}
	return nil
}

// The parts of an Alertmanager configuration that kurnik uses. Only what
// Alertmanager takes as a template may hold one, and nothing a tenant wrote
// goes into it.
type (
	amConfig struct {
		Global    *amGlobal    `json:"global,omitempty"`
		Route     amRoute      `json:"route"`
		Receivers []amReceiver `json:"receivers"`
	}
	amGlobal struct {
		SMTPSmarthost    string `json:"smtp_smarthost"`
		SMTPFrom         string `json:"smtp_from"`
		SMTPHello        string `json:"smtp_hello"`
		SMTPAuthUsername string `json:"smtp_auth_username,omitempty"`
		SMTPAuthPassword string `json:"smtp_auth_password,omitempty"`
		SMTPRequireTLS   bool   `json:"smtp_require_tls"`
	}
	amRoute struct {
		Receiver       string    `json:"receiver"`
		Matchers       []string  `json:"matchers,omitempty"`
		Continue       bool      `json:"continue,omitempty"`
		GroupBy        []string  `json:"group_by,omitempty"`
		GroupWait      string    `json:"group_wait,omitempty"`
		GroupInterval  string    `json:"group_interval,omitempty"`
		RepeatInterval string    `json:"repeat_interval,omitempty"`
		Routes         []amRoute `json:"routes,omitempty"`
	}
	amReceiver struct {
		Name     string      `json:"name"`
		Email    []amEmail   `json:"email_configs,omitempty"`
		Slack    []amSlack   `json:"slack_configs,omitempty"`
		Webhooks []amWebhook `json:"webhook_configs,omitempty"`
	}
	amEmail struct {
		SendResolved bool              `json:"send_resolved"`
		To           string            `json:"to"`
		Headers      map[string]string `json:"headers"`
		HTML         string            `json:"html"`
		Text         string            `json:"text"`
	}
	amSlack struct {
		SendResolved bool   `json:"send_resolved"`
		APIURL       string `json:"api_url"`
		Username     string `json:"username"`
		Title        string `json:"title"`
		TitleLink    string `json:"title_link"`
		Text         string `json:"text"`
		Fallback     string `json:"fallback"`
	}
	amWebhook struct {
		SendResolved bool   `json:"send_resolved"`
		URL          string `json:"url"`
		MaxAlerts    int    `json:"max_alerts"`
	}
)

// What a message says. Alertmanager's own templates link to Alertmanager,
// which no tenant can open.
const (
	alertTitle = `{{ if .Alerts.Firing }}{{ .Alerts.Firing | len }} firing{{ if .Alerts.Resolved }}, {{ end }}{{ end }}` +
		`{{ if .Alerts.Resolved }}{{ .Alerts.Resolved | len }} resolved{{ end }}`
	alertLine = `- [{{ or .Labels.severity "none" }}] {{ if .Annotations.summary }}{{ .Annotations.summary }}` +
		`{{ else }}{{ .Labels.alertname }}{{ with .Labels.cluster }} in cluster {{ . }}{{ end }}{{ end }}` +
		` (since {{ .StartsAt.UTC.Format "2006-01-02 15:04" }} UTC)` + "\n"
	alertText = `{{ if .Alerts.Firing }}Firing:` + "\n" + `{{ range .Alerts.Firing }}` + alertLine + `{{ end }}{{ end }}` +
		`{{ if .Alerts.Resolved }}Resolved:` + "\n" + `{{ range .Alerts.Resolved }}` + alertLine + `{{ end }}{{ end }}`
	noReceiver = "none"
)

// A test alert goes only to the receiver that its label names.
const (
	TestAlertName     = "KurnikTestAlert"
	labelTestReceiver = "kurnik_receiver"
	labelTest         = "kurnik_test"
)

// AlertmanagerConfig is the Alertmanager configuration of a tenant that sends
// its alerts to these receivers, which the caller has checked. Every receiver
// gets all firing alerts in one message, at most one in five minutes: a limit
// on the rate would make Mimir drop messages that are due at the same time.
func AlertmanagerConfig(tenant string, receivers []kurnikv1.AlertReceiver, m *MailServer) ([]byte, error) {
	c := amConfig{
		Route:     amRoute{Receiver: noReceiver, GroupWait: "30s", GroupInterval: "5m", RepeatInterval: "12h"},
		Receivers: []amReceiver{{Name: noReceiver}},
	}
	test := amRoute{Receiver: noReceiver, Matchers: []string{fmt.Sprintf("alertname=%q", TestAlertName)}}
	title := "kurnik, tenant " + tenant + ": " + alertTitle
	for i := range receivers {
		r := &receivers[i]
		// Prefixed, so that no name is noReceiver.
		out := amReceiver{Name: "receiver/" + r.Name}
		switch {
		case r.Spec.Email != nil:
			if m == nil {
				return nil, fmt.Errorf("receiver %s: no mail server", r.Name)
			}
			_, domain, _ := strings.Cut(m.From, "@")
			c.Global = &amGlobal{SMTPSmarthost: m.Host, SMTPFrom: m.From, SMTPHello: domain,
				SMTPAuthUsername: m.Username, SMTPAuthPassword: m.Password, SMTPRequireTLS: !m.Insecure}
			to := make([]string, len(r.Spec.Email.To))
			for j, a := range r.Spec.Email.To {
				to[j] = string(a)
			}
			out.Email = []amEmail{{SendResolved: true, To: strings.Join(to, ", "),
				Headers: map[string]string{"Subject": title}, Text: alertText}}
		case r.Spec.Webhook != nil && r.Spec.Webhook.Format == kurnikv1.WebhookSlack:
			out.Slack = []amSlack{{SendResolved: true, APIURL: r.Spec.Webhook.URL, Username: "kurnik",
				Title: title, Text: alertText, Fallback: title}}
		case r.Spec.Webhook != nil:
			out.Webhooks = []amWebhook{{SendResolved: true, URL: r.Spec.Webhook.URL, MaxAlerts: 100}}
		default:
			return nil, fmt.Errorf("receiver %s has no destination", r.Name)
		}
		route := amRoute{Receiver: out.Name, Continue: true}
		if r.Spec.MinSeverity == kurnikv1.AlertCritical {
			route.Matchers = []string{`severity="critical"`}
		}
		c.Route.Routes = append(c.Route.Routes, route)
		c.Receivers = append(c.Receivers, out)

		// Each test is a group of its own, so it is sent at once, and its end is
		// no news. Within the interval Alertmanager gives up trying,
		// and begins again while the test still fires.
		out.Name = "test/" + r.Name
		out.Email, out.Slack, out.Webhooks = slices.Clone(out.Email), slices.Clone(out.Slack), slices.Clone(out.Webhooks)
		for j := range out.Email {
			out.Email[j].SendResolved = false
		}
		for j := range out.Slack {
			out.Slack[j].SendResolved = false
		}
		for j := range out.Webhooks {
			out.Webhooks[j].SendResolved = false
		}
		c.Receivers = append(c.Receivers, out)
		test.Routes = append(test.Routes, amRoute{Receiver: out.Name, GroupBy: []string{labelTest}, GroupWait: "0s", GroupInterval: "30s",
			Matchers: []string{fmt.Sprintf("%s=%q", labelTestReceiver, r.Name)}})
	}
	// First, and without continue: no other receiver gets a test.
	c.Route.Routes = append([]amRoute{test}, c.Route.Routes...)
	return yaml.Marshal(c)
}
