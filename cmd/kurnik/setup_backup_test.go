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
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"
)

func backupHarness(t *testing.T) (*setupHarness, *[]string) {
	t.Helper()
	h := newSetupHarness(t)
	var calls []string
	h.s.runBackup = func(_ context.Context, args []string, out io.Writer) error {
		calls = append(calls, strings.Join(args, " "))
		_, _ = io.WriteString(out, "backed up\n")
		return nil
	}
	h.login()
	return h, &calls
}

func TestSetupBackupNeedsInstall(t *testing.T) {
	h, calls := backupHarness(t)
	if code, m := h.do("POST", "/api/backup", map[string]any{"skip": true}); code != 409 {
		t.Fatalf("before install: %d %v", code, m)
	}
	if len(*calls) != 0 {
		t.Fatal("backup ran before install")
	}
}

func TestSetupBackupConfigured(t *testing.T) {
	h, calls := backupHarness(t)
	h.s.install.state = stateSucceeded
	id, _ := age.GenerateHybridIdentity()
	share := t.TempDir()
	h.s.runBackup = func(_ context.Context, args []string, out io.Writer) error {
		*calls = append(*calls, strings.Join(args, " "))
		return nil
	}
	ca, _ := os.ReadFile(testCA(t))
	code, m := h.do("POST", "/api/backup", map[string]any{"recipients": id.Recipient().String(),
		"to": "s3://bucket/appliance", "s3Endpoint": "s3.example.com", "s3AccessKey": "ak", "s3SecretKey": "sk",
		"s3CA": string(ca)})
	if code != 200 || m["backup"] != "configured" {
		t.Fatalf("backup: %d %v", code, m)
	}
	dir := filepath.Join(h.s.stateDir, setupBackupDir)
	cfgPath := filepath.Join(dir, setupBackupConfig)
	if len(*calls) != 1 || (*calls)[0] != "backup --config "+cfgPath+".new" {
		t.Fatalf("calls %v", *calls)
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var c backupConfig
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.To != "s3://bucket/appliance" || c.Keep != setupBackupKeep || c.S3 == nil ||
		c.S3.Endpoint != "s3.example.com" || c.RecipientsFile != filepath.Join(dir, setupBackupRecipients) {
		t.Fatalf("config %+v", c)
	}
	key, _ := os.ReadFile(c.S3.CredentialsFile)
	if string(key) != "ak:sk\n" {
		t.Fatalf("key file %q", key)
	}
	if got, _ := os.ReadFile(c.S3.CAFile); string(got) != string(ca) {
		t.Fatalf("CA file %q", got)
	}
	for _, f := range []string{setupBackupConfig, setupBackupRecipients, setupBackupS3Key, setupBackupS3CA} {
		st, _ := os.Stat(filepath.Join(dir, f))
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f, st.Mode())
		}
	}
	if _, st := h.do("GET", "/api/state", nil); st["backup"] != "configured" {
		t.Fatalf("state %v", st)
	}

	// The config is read by kurnik backup --config; flags win.
	o := backupOptions{config: cfgPath, kindName: "kurnik", to: share}
	if err := o.loadConfig(map[string]bool{"to": true}); err != nil {
		t.Fatal(err)
	}
	if o.to != share || o.keep != setupBackupKeep || o.s3.endpoint != "s3.example.com" ||
		o.s3.caFile != c.S3.CAFile || len(o.recipientFiles) != 1 {
		t.Fatalf("options %+v", o)
	}
}

func TestSetupBackupReconfigureFails(t *testing.T) {
	h, _ := backupHarness(t)
	h.s.install.state = stateSucceeded
	id, _ := age.GenerateHybridIdentity()
	req := map[string]any{"recipients": id.Recipient().String(), "to": "s3://bucket", "s3Endpoint": "s3.example.com",
		"s3AccessKey": "ak", "s3SecretKey": "sk"}
	if code, m := h.do("POST", "/api/backup", req); code != 200 || m["backup"] != "configured" {
		t.Fatalf("first: %d %v", code, m)
	}
	dir := filepath.Join(h.s.stateDir, setupBackupDir)
	before := map[string]string{}
	for _, f := range []string{setupBackupConfig, setupBackupRecipients, setupBackupS3Key} {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		before[f] = string(b)
	}
	h.s.runBackup = func(context.Context, []string, io.Writer) error { return errors.New("exit status 1") }
	other, _ := age.GenerateHybridIdentity()
	req["recipients"], req["s3SecretKey"], req["to"] = other.Recipient().String(), "other", "s3://elsewhere"
	if code, m := h.do("POST", "/api/backup", req); code != 200 || m["error"] == nil {
		t.Fatalf("second: %d %v", code, m)
	}
	for f, want := range before {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); string(b) != want {
			t.Errorf("%s changed by a failed reconfiguration", f)
		}
	}
	if es, _ := filepath.Glob(filepath.Join(dir, "*.new")); len(es) > 0 {
		t.Errorf("left behind: %v", es)
	}
	var c backupConfig
	b, _ := os.ReadFile(filepath.Join(dir, setupBackupConfig))
	_ = json.Unmarshal(b, &c)
	if strings.Contains(string(b), ".new") || c.To != "s3://bucket" {
		t.Errorf("config after failed reconfiguration: %s", b)
	}
}

func TestSetupBackupFirstRunFails(t *testing.T) {
	h, _ := backupHarness(t)
	h.s.install.state = stateSucceeded
	h.s.runBackup = func(_ context.Context, _ []string, out io.Writer) error {
		_, _ = io.WriteString(out, "access denied\n")
		return errors.New("exit status 1")
	}
	id, _ := age.GenerateHybridIdentity()
	code, m := h.do("POST", "/api/backup", map[string]any{"recipients": id.Recipient().String(),
		"to": "s3://bucket", "s3Endpoint": "s3.example.com", "s3AccessKey": "ak", "s3SecretKey": "sk"})
	if code != 200 || !strings.Contains(m["error"].(string), "first backup failed") ||
		!strings.Contains(m["log"].(string), "access denied") {
		t.Fatalf("failed backup: %d %v", code, m)
	}
	if h.s.backupState() != "" {
		t.Fatal("a backup that failed must not be configured for the timer")
	}
}

func TestSetupBackupRefuses(t *testing.T) {
	h, calls := backupHarness(t)
	h.s.install.state = stateSucceeded
	id, _ := age.GenerateHybridIdentity()
	classic, _ := age.GenerateX25519Identity() //nolint:staticcheck // the classic key that is refused
	pq := id.Recipient().String()
	for name, req := range map[string]map[string]any{
		"no key":       {"to": "s3://b", "s3Endpoint": "e", "s3AccessKey": "a", "s3SecretKey": "s"},
		"private key":  {"recipients": id.String(), "to": "/mnt"},
		"classic key":  {"recipients": classic.Recipient().String(), "to": "/mnt"},
		"relative":     {"recipients": pq, "to": "backups"},
		"local disk":   {"recipients": pq, "to": t.TempDir()},
		"s3 no secret": {"recipients": pq, "to": "s3://b", "s3Endpoint": "e", "s3AccessKey": "a"},
		"colon in key": {"recipients": pq, "to": "s3://b", "s3Endpoint": "e", "s3AccessKey": "a:b", "s3SecretKey": "s"},
		"space secret": {"recipients": pq, "to": "s3://b", "s3Endpoint": "e", "s3AccessKey": "a", "s3SecretKey": "s "},
		"no bucket":    {"recipients": pq, "to": "s3://", "s3Endpoint": "e", "s3AccessKey": "a", "s3SecretKey": "s"},
	} {
		if code, m := h.do("POST", "/api/backup", req); code != 400 {
			t.Errorf("%s: %d %v", name, code, m)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("backup ran: %v", *calls)
	}
}

func TestSetupBackupSkip(t *testing.T) {
	h, _ := backupHarness(t)
	h.s.install.state = stateSucceeded
	if code, m := h.do("POST", "/api/backup", map[string]any{"skip": true}); code != 200 || m["backup"] != "skipped" {
		t.Fatalf("skip: %d %v", code, m)
	}
	if h.s.backupState() != setupBackupSkipped {
		t.Fatal("skip not recorded")
	}
}

// A backup directory from --config that is not (any more) on a network
// share, as after an upgrade without the share mounted, is refused; so is
// a relative one. An s3:// target loads.
func TestBackupConfigRefusesLocalDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isNetworkFS tells only on Linux")
	}
	dir := t.TempDir()
	if network, err := isNetworkFS(dir); err != nil || network {
		t.Skipf("the test's own directory is on a network file system (%v)", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "share"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "backup.json")
	write := func(c backupConfig) {
		t.Helper()
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, to := range []string{filepath.Join(dir, "share"), "share", filepath.Join(dir, "missing")} {
		write(backupConfig{To: to, RecipientsFile: "/dev/null"})
		o := backupOptions{config: cfg}
		err := o.loadConfig(map[string]bool{})
		if err == nil || !strings.Contains(err.Error(), "mount the backup share") &&
			!strings.Contains(err.Error(), "not on a network share") {
			t.Errorf("%s was accepted: %v", to, err)
		}
	}
	// --to on the command line is the operator's own choice: not checked.
	o := backupOptions{config: cfg, to: dir}
	if err := o.loadConfig(map[string]bool{"to": true}); err != nil {
		t.Fatal(err)
	}
	write(backupConfig{To: "s3://bucket/appliance", RecipientsFile: "/dev/null",
		S3: &backupS3Config{Endpoint: "s3.example.com", CredentialsFile: "/dev/null"}})
	o = backupOptions{config: cfg}
	if err := o.loadConfig(map[string]bool{}); err != nil || o.to != "s3://bucket/appliance" {
		t.Fatalf("s3 config: %v %+v", err, o)
	}
}
