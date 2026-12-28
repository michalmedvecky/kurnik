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

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

// alertOptions are the installation's settings for the alerts that tenants have
// sent to them (decision 0047). What is not given stays as it was.
type alertOptions struct {
	smtpHost, smtpFrom, smtpUser, smtpPasswordFile string
	smtpInsecure                                   bool
	// webhookAllow are private networks that tenants' webhooks may reach.
	webhookAllow string
}

const (
	flagSMTPHost     = "alert-smtp-host"
	flagWebhookAllow = "alert-webhook-allow"
	// optionNone takes a setting of an earlier run away.
	optionNone = "none"
)

func (o *alertOptions) flags(f *flag.FlagSet) {
	f.StringVar(&o.smtpHost, flagSMTPHost, "", "host:port of the mail server that sends tenants' alerts by e-mail, "+
		"with TLS (from the start on port 465, STARTTLS on any other); "+optionNone+" takes it away")
	f.StringVar(&o.smtpFrom, "alert-smtp-from", "", "sender of that mail, such as kurnik@example.com")
	f.StringVar(&o.smtpUser, "alert-smtp-user", "", "user at that mail server, if it needs one")
	f.StringVar(&o.smtpPasswordFile, "alert-smtp-password-file", "", "file with that user's password")
	f.BoolVar(&o.smtpInsecure, "alert-smtp-insecure", false, "send to that mail server without TLS, and without a user")
	f.StringVar(&o.webhookAllow, flagWebhookAllow, "", "private networks that the webhooks of tenants' alerts may "+
		"reach, such as 192.0.2.0/24, separated by commas; "+optionNone+" for the internet only")
}

func (o alertOptions) given() bool { return o != alertOptions{} }

// validate checks the options before anything is installed.
func (o alertOptions) validate() error {
	if o.smtpHost == "" || o.smtpHost == optionNone {
		if o.smtpFrom != "" || o.smtpUser != "" || o.smtpPasswordFile != "" || o.smtpInsecure {
			return fmt.Errorf("the --alert-smtp-* options need --%s with a mail server", flagSMTPHost)
		}
	} else if _, err := o.mailServer(); err != nil {
		return err
	}
	if o.webhookAllow != optionNone {
		if _, err := monitoring.ParseNetworks(o.webhookAllow); err != nil {
			return fmt.Errorf("--%s: %w", flagWebhookAllow, err)
		}
	}
	return nil
}

func (o alertOptions) mailServer() (monitoring.MailServer, error) {
	m := monitoring.MailServer{Host: o.smtpHost, From: o.smtpFrom, Username: o.smtpUser, Insecure: o.smtpInsecure}
	if o.smtpPasswordFile != "" {
		b, err := os.ReadFile(o.smtpPasswordFile)
		if err != nil {
			return m, fmt.Errorf("--alert-smtp-password-file: %w", err)
		}
		m.Password = strings.TrimRight(string(b), "\r\n")
	}
	if err := m.Validate(); err != nil {
		return m, fmt.Errorf("the --alert-smtp-* options: %w", err)
	}
	return m, nil
}

// settings are the keys of the Secret: those of an earlier run with the options
// over them. Every key is there, as a Secret applied without a key keeps it.
func (o alertOptions) settings(prev map[string][]byte) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range []string{monitoring.KeySMTPHost, monitoring.KeySMTPFrom, monitoring.KeySMTPUsername,
		monitoring.KeySMTPPassword, monitoring.KeySMTPInsecure, monitoring.KeyWebhookAllow} {
		out[k] = string(prev[k])
	}
	if o.smtpHost != "" {
		var m monitoring.MailServer
		if o.smtpHost != optionNone {
			var err error
			if m, err = o.mailServer(); err != nil {
				return nil, err
			}
		}
		out[monitoring.KeySMTPHost], out[monitoring.KeySMTPFrom] = m.Host, m.From
		out[monitoring.KeySMTPUsername], out[monitoring.KeySMTPPassword] = m.Username, m.Password
		out[monitoring.KeySMTPInsecure] = strconv.FormatBool(m.Insecure)
	}
	switch o.webhookAllow {
	case "":
	case optionNone:
		out[monitoring.KeyWebhookAllow] = ""
	default:
		out[monitoring.KeyWebhookAllow] = o.webhookAllow
	}
	return out, nil
}

// apply writes the settings for the operator, if any option is given.
func (o alertOptions) apply(ctx string) error {
	out, err := output("kubectl", flagContext, ctx, "-n", controller.SystemNamespace, "get", "secret",
		controller.AlertingSecret, "--ignore-not-found", "-o", "jsonpath={.data}")
	if err != nil {
		return fmt.Errorf("reading Secret %s/%s: %w", controller.SystemNamespace, controller.AlertingSecret, err)
	}
	var prev map[string][]byte
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &prev); err != nil {
			return fmt.Errorf("reading Secret %s/%s: %w", controller.SystemNamespace, controller.AlertingSecret, err)
		}
	}
	if o.given() {
		if o.smtpHost != "" && o.smtpHost != optionNone {
			m, err := o.mailServer()
			if err != nil {
				return err
			}
			fmt.Printf("  Checking the mail server %s\n", m.Host)
			if err := checkMailServer(m); err != nil {
				fmt.Printf("  WARNING: %v. The setting is saved; tenants' alerts\n"+
					"  cannot be sent by e-mail until it works.\n", err)
			}
		}
		settings, err := o.settings(prev)
		if err != nil {
			return err
		}
		b, err := yaml.Marshal(map[string]any{keyAPIVersion: "v1", keyKind: "Secret", keyStringData: settings,
			keyMetadata: map[string]any{keyName: controller.AlertingSecret, keyNamespace: controller.SystemNamespace}})
		if err != nil {
			return err
		}
		if err := apply(ctx, b); err != nil {
			return err
		}
		prev = map[string][]byte{monitoring.KeySMTPHost: []byte(settings[monitoring.KeySMTPHost])}
	}
	if len(prev[monitoring.KeySMTPHost]) == 0 {
		fmt.Printf("  No mail server: tenants can have alerts sent to webhooks, not by e-mail (--%s).\n", flagSMTPHost)
	}
	return nil
}

// mailTimeout bounds the check of the mail server.
const mailTimeout = 15 * time.Second

// checkMailServer signs in to the mail server and names the sender, without
// sending anything. Its errors go to the administrator who runs kurnik.
func checkMailServer(m monitoring.MailServer) error {
	host, port, err := net.SplitHostPort(m.Host)
	if err != nil {
		return err
	}
	fail := func(err error) error { return fmt.Errorf("the mail server %s: %w", m.Host, err) }
	ctx, cancel := context.WithTimeout(context.Background(), mailTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", m.Host)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(mailTimeout))
	conf := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	// As Alertmanager does it: port 465 is TLS from the start.
	implicit := port == "465"
	if implicit {
		conn = tls.Client(conn, conf)
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = c.Close() }()
	_, domain, _ := strings.Cut(m.From, "@")
	if err := c.Hello(domain); err != nil {
		return fail(err)
	}
	if !implicit && !m.Insecure {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fail(errors.New("it offers no STARTTLS; --alert-smtp-insecure sends without TLS"))
		}
		if err := c.StartTLS(conf); err != nil {
			return fail(err)
		}
	}
	if m.Username != "" {
		ok, mechanisms := c.Extension("AUTH")
		if !ok {
			return fail(errors.New("it takes no user and password"))
		}
		// Alertmanager can do others too, which this check leaves out.
		if strings.Contains(" "+mechanisms+" ", " PLAIN ") {
			if err := c.Auth(smtp.PlainAuth("", m.Username, m.Password, host)); err != nil {
				return fail(err)
			}
		}
	}
	if err := c.Mail(m.From); err != nil {
		return fail(err)
	}
	_ = c.Quit()
	return nil
}
