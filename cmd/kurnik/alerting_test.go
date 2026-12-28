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
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

func TestAlertOptions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte(" pass word \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var parsed alertOptions
	f := flag.NewFlagSet("t", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	parsed.flags(f)
	if err := f.Parse([]string{"--alert-smtp-password-file", file}); err != nil || parsed.smtpPassword != " pass word " {
		t.Fatalf("password %q, %v", parsed.smtpPassword, err)
	}
	password := parsed.smtpPassword
	for _, bad := range []string{"/none", os.DevNull} {
		if f.Parse([]string{"--alert-smtp-password-file", bad}) == nil {
			t.Errorf("the password file %s passes", bad)
		}
	}
	const host, from = "mail.example.com:587", "kurnik@example.com"
	server := alertOptions{smtpHost: host, smtpFrom: from, smtpUser: "kurnik", smtpPassword: password}
	for name, o := range map[string]alertOptions{
		"no host":        {smtpFrom: from},
		"none, and more": {smtpHost: optionNone, smtpUser: "kurnik"},
		"no TLS":         {smtpHost: host, smtpFrom: from, smtpUser: "k", smtpPassword: "p", smtpInsecure: true},
		"no sender":      {smtpHost: host},
		"no password":    {smtpHost: host, smtpFrom: from, smtpUser: "kurnik"},
		"no network":     {webhookAllow: "192.0.2.1"},
	} {
		if o.validate() == nil {
			t.Errorf("%s passes", name)
		}
	}
	for name, o := range map[string]alertOptions{"nothing": {}, "server": server,
		"none":     {smtpHost: optionNone, webhookAllow: optionNone},
		"networks": {webhookAllow: "192.0.2.0/24,2001:db8::/32"}} {
		if err := o.validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	bytes := func(m map[string]string) map[string][]byte {
		out := map[string][]byte{}
		for k, v := range m {
			out[k] = []byte(v)
		}
		return out
	}
	first, err := server.settings(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Networks alone keep the mail server, and the operator reads all of it.
	second, err := alertOptions{webhookAllow: "10.1.0.0/24"}.settings(bytes(first))
	if err != nil {
		t.Fatal(err)
	}
	s, err := monitoring.ParseAlertSettings(bytes(second))
	if err != nil || s.Mail == nil || len(s.WebhookAllow) != 1 ||
		*s.Mail != (monitoring.MailServer{Host: host, From: from, Username: "kurnik", Password: " pass word "}) {
		t.Fatalf("settings %+v, %v", s, err)
	}
	// A new server does not keep the old one's user; none takes both away.
	relay := alertOptions{smtpHost: "relay.example.com:25", smtpFrom: from, smtpInsecure: true}
	third, _ := relay.settings(bytes(second))
	if s, err = monitoring.ParseAlertSettings(bytes(third)); err != nil ||
		s.Mail.Username != "" || !s.Mail.Insecure || len(s.WebhookAllow) != 1 {
		t.Errorf("settings %+v, %v", s, err)
	}
	last, _ := alertOptions{smtpHost: optionNone, webhookAllow: optionNone}.settings(bytes(third))
	if s, err = monitoring.ParseAlertSettings(bytes(last)); err != nil ||
		s.Mail != nil || len(s.WebhookAllow) != 0 || len(last) != 6 {
		t.Errorf("settings %+v of %v, %v", s, last, err)
	}
}

func TestAlertOptionsApply(t *testing.T) {
	manifests := applied(t)
	if err := (alertOptions{}).apply("ctx"); err != nil {
		t.Fatal(err)
	}
	if m := manifests(); strings.Contains(m, "kurnik-alerting") {
		t.Errorf("no option, but the settings are written:\n%s", m)
	}
	if err := (alertOptions{webhookAllow: "10.1.0.0/24"}).apply("ctx"); err != nil {
		t.Fatal(err)
	}
	if m := manifests(); !strings.Contains(m, "name: kurnik-alerting") ||
		!strings.Contains(m, "webhookAllow: 10.1.0.0/24") {
		t.Errorf("applied\n%s", m)
	}
}

func TestCheckMailServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = fmt.Fprint(c, "220 test\r\n")
			for s := bufio.NewScanner(c); s.Scan(); {
				answer := "250 ok"
				if strings.Contains(s.Text(), "stranger") {
					answer = "550 not allowed"
				}
				_, _ = fmt.Fprint(c, answer+"\r\n")
			}
			_ = c.Close()
		}
	}()
	m := monitoring.MailServer{Host: l.Addr().String(), From: "kurnik@example.com", Insecure: true}
	if err := checkMailServer(m); err != nil {
		t.Error(err)
	}
	m.From = "stranger@example.com"
	if err := checkMailServer(m); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("a refused sender: %v", err)
	}
	m.Insecure = false
	if err := checkMailServer(m); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("no TLS: %v", err)
	}
}

func TestMailAuth(t *testing.T) {
	m := monitoring.MailServer{Username: "kurnik", Password: "hunter2"}
	for offered, want := range map[string]string{"PLAIN LOGIN": "PLAIN", "XOAUTH2 LOGIN PLAIN": "LOGIN",
		"XOAUTH2 NTLM": "", "": ""} {
		auth := mailAuth(offered, m, "mail.example.com")
		if auth == nil {
			if want != "" {
				t.Errorf("%q: nothing, want %s", offered, want)
			}
			continue
		}
		if name, _, err := auth.Start(&smtp.ServerInfo{Name: "mail.example.com", TLS: true}); err != nil || name != want {
			t.Errorf("%q: %s, %v; want %s", offered, name, err, want)
		}
		if _, _, err := auth.Start(&smtp.ServerInfo{Name: "mail.example.com"}); err == nil {
			t.Errorf("%q: the password goes out without TLS", offered)
		}
	}
	login := mailAuth("LOGIN", m, "mail.example.com")
	for question, want := range map[string]string{"Username:": "kurnik", "Password:": "hunter2"} {
		if got, err := login.Next([]byte(question), true); err != nil || string(got) != want {
			t.Errorf("%s %q, %v", question, got, err)
		}
	}
	if _, err := login.Next([]byte("Token:"), true); err == nil {
		t.Error("an unknown question is answered")
	}
}
