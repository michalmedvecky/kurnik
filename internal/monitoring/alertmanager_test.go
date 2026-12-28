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
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
)

func blocked(blocks []netip.Prefix, a string) bool {
	return slices.ContainsFunc(blocks, func(p netip.Prefix) bool { return p.Contains(netip.MustParseAddr(a)) })
}

func TestWebhookBlocks(t *testing.T) {
	own := prefixes("203.0.113.10/32", "10.20.0.0/24")
	for _, tc := range []struct {
		name  string
		allow []netip.Prefix
		no    []string
		yes   []string
	}{
		{"nothing allowed", nil,
			[]string{"10.0.0.1", "172.31.255.255", "192.168.1.1", "100.64.0.1", "127.0.0.1", "169.254.169.254", "0.0.0.0",
				"::1", "::", "fd00::1", "fe80::1", "64:ff9b::a00:1", "203.0.113.10", "10.20.0.5"},
			[]string{"198.51.100.7", "203.0.113.11", "172.32.0.1", "2001:db8::1", "11.0.0.0"}},
		{"a part of a private network", prefixes("10.1.2.0/24", "10.3.0.4/32"),
			[]string{"10.1.1.255", "10.1.3.0", "10.3.0.3", "10.3.0.5", "10.255.255.255", "192.168.1.1"},
			[]string{"10.1.2.0", "10.1.2.255", "10.3.0.4"}},
		// What must never be reached stays blocked however much is allowed.
		{"everything", prefixes("0.0.0.0/0", "::/0"),
			[]string{"127.0.0.1", "169.254.169.254", "0.0.0.0", "::1", "fe80::1", "203.0.113.10", "10.20.0.5", "64:ff9b::1"},
			[]string{"10.0.0.1", "192.168.1.1", "fd00::1"}},
	} {
		blocks := WebhookBlocks(tc.allow, own)
		for _, a := range tc.no {
			if !blocked(blocks, a) {
				t.Errorf("%s: %s is not blocked", tc.name, a)
			}
		}
		for _, a := range tc.yes {
			if blocked(blocks, a) {
				t.Errorf("%s: %s is blocked", tc.name, a)
			}
		}
	}
}

// Mimir adds the tenant's list to its global one, so a network there could not
// be allowed.
func TestMimirDefaultBlocks(t *testing.T) {
	b, err := os.ReadFile("../../config/monitoring/mimir.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Limits struct {
			Networks string `json:"alertmanager_receivers_firewall_block_cidr_networks"`
			Private  bool   `json:"alertmanager_receivers_firewall_block_private_addresses"`
		} `json:"limits"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	nets, err := ParseNetworks(c.Limits.Networks)
	if err != nil || len(nets) == 0 || !c.Limits.Private {
		t.Fatalf("defaults %+v: %v", c.Limits, err)
	}
	for _, n := range nets {
		if !slices.Contains(neverReached, n) {
			t.Errorf("%s can be allowed, but Mimir blocks it for every tenant", n)
		}
	}
}

// Networks inside another blocked one do not make the list longer.
func TestWebhookBlocksShort(t *testing.T) {
	want := WebhookBlocks(nil, nil)
	got := WebhookBlocks(nil, prefixes("10.1.0.0/24", "10.1.1.0/24", "192.168.0.0/16", "172.16.0.1/32", "fd00::/64"))
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestCheckWebhookURL(t *testing.T) {
	for _, u := range []string{"https://hooks.example.com/services/T0/B0/x", "https://198.51.100.7:8443/x", "https://10.1.2.3/x",
		"https://[2001:db8::1]/"} {
		if err := CheckWebhookURL(u, prefixes("10.1.2.0/24")); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"", "http://hooks.example.com/", "https://", "https:///x", "https://hooks.example.com/{{ .X }}",
		"https://10.0.0.1/", "https://127.0.0.1:9009/", "https://[::1]/", "https://[::ffff:10.0.0.1]/", "https://[fe80::1%25eth0]/",
		"https://10.1.2.3:8006\n/"} {
		err := CheckWebhookURL(u, prefixes("10.9.0.0/16"))
		if err == nil {
			t.Errorf("%q passes", u)
		}
	}
	if err := CheckWebhookURL("https://hooks.example.com:x/secret", nil); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("error %v, want one that does not repeat the address", err)
	}
}

func TestParseAlertSettings(t *testing.T) {
	s, err := ParseAlertSettings(nil)
	if err != nil || s.Mail != nil || s.WebhookAllow != nil {
		t.Fatalf("no settings: %+v %v", s, err)
	}
	s, err = ParseAlertSettings(map[string][]byte{KeySMTPHost: []byte("mail.example.com:587\n"), KeySMTPFrom: []byte("kurnik@example.com"),
		KeySMTPUsername: []byte("kurnik"), KeySMTPPassword: []byte(" p "), KeyWebhookAllow: []byte("10.1.2.3/24, fd00:1::/64")})
	if err != nil || *s.Mail != (MailServer{Host: "mail.example.com:587", From: "kurnik@example.com", Username: "kurnik", Password: " p "}) ||
		!slices.Equal(s.WebhookAllow, prefixes("10.1.2.0/24", "fd00:1::/64")) {
		t.Fatalf("settings %+v %v", s, err)
	}
	for name, m := range map[string]MailServer{
		"no port":           {Host: "mail.example.com", From: "k@example.com"},
		"a scheme":          {Host: "smtp://k:hunter2@mail.example.com:25", From: "k@example.com"},
		"a user":            {Host: "k:hunter2@mail.example.com", From: "k@example.com"},
		"a secret sender":   {Host: "mail.example.com:25", From: "hunter2"},
		"password, no TLS":  {Host: "mail.example.com:25", From: "k@example.com", Username: "k", Password: "hunter2", Insecure: true},
		"a name in from":    {Host: "mail.example.com:25", From: "Kurnik <k@example.com>"},
		"no from":           {Host: "mail.example.com:25"},
		"user, no password": {Host: "mail.example.com:25", From: "k@example.com", Username: "k"},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%s passes", name)
		} else if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "mail.example.com") {
			t.Errorf("%s: the error repeats a value: %v", name, err)
		}
	}
	if err := (MailServer{Host: "[2001:db8::1]:25", From: "k@example.com"}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestAlertmanagerConfig(t *testing.T) {
	rs := []kurnikv1.AlertReceiver{
		{ObjectMeta: metav1.ObjectMeta{Name: "ops"}, Spec: kurnikv1.AlertReceiverSpec{MinSeverity: kurnikv1.AlertWarning,
			Email: &kurnikv1.EmailReceiver{To: []kurnikv1.EmailAddress{"a@example.com", "b@example.com"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "none"}, Spec: kurnikv1.AlertReceiverSpec{MinSeverity: kurnikv1.AlertCritical,
			Webhook: &kurnikv1.WebhookReceiver{URL: "https://hooks.example.com/a", Format: kurnikv1.WebhookSlack}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "json"}, Spec: kurnikv1.AlertReceiverSpec{
			Webhook: &kurnikv1.WebhookReceiver{URL: "https://hooks.example.com/b", Format: kurnikv1.WebhookJSON}}},
	}
	b, err := AlertmanagerConfig("team-a", rs, &MailServer{Host: "mail.example.com:587", From: "kurnik@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var c amConfig
	if err := yaml.UnmarshalStrict(b, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Receivers) != 7 || len(c.Route.Routes) != 4 || c.Route.Receiver != noReceiver || !c.Global.SMTPRequireTLS {
		t.Fatalf("configuration\n%s", b)
	}
	names := map[string]bool{}
	for _, r := range c.Receivers {
		names[r.Name] = true
	}
	test := c.Route.Routes[0]
	c.Route.Routes = c.Route.Routes[1:]
	checkTestRoute(t, test, c.Receivers)
	for i, r := range c.Route.Routes {
		if !r.Continue || !names[r.Receiver] || r.Receiver == noReceiver {
			t.Errorf("route %d: %+v", i, r)
		}
	}
	if len(names) != 7 || len(c.Route.Routes[0].Matchers) != 0 || !slices.Equal(c.Route.Routes[1].Matchers, []string{`severity="critical"`}) {
		t.Errorf("routes %+v", c.Route.Routes)
	}
	if c.Receivers[1].Email[0].To != "a@example.com, b@example.com" || c.Receivers[3].Slack[0].APIURL != "https://hooks.example.com/a" ||
		c.Receivers[5].Webhooks[0].URL != "https://hooks.example.com/b" {
		t.Errorf("receivers\n%s", b)
	}
	if _, err := AlertmanagerConfig("team-a", rs, nil); err == nil {
		t.Error("an e-mail receiver without a mail server passes")
	}
}

// checkTestRoute checks that a test goes at once, once, and to its receiver only.
func checkTestRoute(t *testing.T, test amRoute, receivers []amReceiver) {
	t.Helper()
	if test.Continue || test.Receiver != noReceiver || len(test.Routes) != 3 ||
		!slices.Equal(test.Matchers, []string{`alertname="KurnikTestAlert"`}) ||
		test.Routes[0].GroupWait != "0s" || test.Routes[0].GroupInterval != "30s" ||
		!slices.Equal(test.Routes[0].GroupBy, []string{"kurnik_test"}) ||
		test.Routes[0].Receiver != "test/ops" || !slices.Equal(test.Routes[0].Matchers, []string{`kurnik_receiver="ops"`}) {
		t.Errorf("route of tests: %+v", test)
	}
	if receivers[2].Name != "test/ops" || receivers[2].Email[0].SendResolved || !receivers[1].Email[0].SendResolved {
		t.Errorf("the test's receiver %+v", receivers[2])
	}
}
