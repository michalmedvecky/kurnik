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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Files of the backup that the wizard sets up (issue #145), under the
// state directory. The kurnik-backup timer of the appliance runs
// `kurnik backup --config` with setupBackupConfig once it exists.
const (
	cmdBackup             = "backup"
	setupBackupDir        = cmdBackup
	setupBackupConfigured = "configured"
	keyError              = "error"
	setupBackupConfig     = "config.json"
	setupBackupRecipients = "recipients.txt"
	setupBackupS3Key      = "s3-credentials"
	setupBackupSkipped    = "skipped"
	setupBackupKeep       = 48 // two days of hourly archives
	setupBackupTimeout    = 10 * time.Minute
)

// setupBackupRequest is what the wizard's backup step sends.
type setupBackupRequest struct {
	// Recipients are age public keys, one per line (age1pq1...).
	Recipients string `json:"recipients"`
	// To is s3://bucket[/prefix] or an absolute directory.
	To          string `json:"to"`
	Keep        int    `json:"keep"`
	S3Endpoint  string `json:"s3Endpoint"`
	S3Region    string `json:"s3Region"`
	S3AccessKey string `json:"s3AccessKey"`
	S3SecretKey string `json:"s3SecretKey"`
	S3Insecure  bool   `json:"s3Insecure"`
	Skip        bool   `json:"skip"`
}

// backupState is "configured", "skipped" or "".
func (s *setupServer) backupState() string {
	dir := filepath.Join(s.stateDir, setupBackupDir)
	if _, err := os.Stat(filepath.Join(dir, setupBackupConfig)); err == nil {
		return setupBackupConfigured
	}
	if _, err := os.Stat(filepath.Join(dir, setupBackupSkipped)); err == nil {
		return setupBackupSkipped
	}
	return ""
}

// backup sets up the appliance's hourly backup: it checks the keys and the
// location, writes the files, takes a first backup with them and only then
// writes the configuration the timer runs. With skip, it records that the
// administrator chose no backup; finish then says so.
func (s *setupServer) backup(w http.ResponseWriter, r *http.Request) {
	var req setupBackupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	st := s.install.state
	s.mu.Unlock()
	if st != stateSucceeded {
		jsonError(w, http.StatusConflict, "kurnik init has not succeeded yet")
		return
	}
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	dir := filepath.Join(s.stateDir, setupBackupDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.Skip {
		if err := os.WriteFile(filepath.Join(dir, setupBackupSkipped),
			[]byte(s.now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{cmdBackup: setupBackupSkipped})
		return
	}
	cfg, err := req.write(dir)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	pending := filepath.Join(dir, setupBackupConfig+".new")
	if err := os.WriteFile(pending, cfg, 0o600); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(r.Context(), setupBackupTimeout)
	defer cancel()
	if err := s.runBackup(ctx, []string{cmdBackup, "--config", pending}, &out); err != nil {
		_ = os.Remove(pending)
		writeJSON(w, map[string]any{keyError: "the first backup failed: " + err.Error(), "log": out.String()})
		return
	}
	if err := os.Rename(pending, filepath.Join(dir, setupBackupConfig)); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = os.Remove(filepath.Join(dir, setupBackupSkipped))
	writeJSON(w, map[string]any{cmdBackup: setupBackupConfigured, "log": out.String()})
}

// write checks the request and writes the recipients and the S3 key into
// dir; it returns the configuration for kurnik backup --config.
func (req setupBackupRequest) write(dir string) ([]byte, error) {
	recipients := strings.TrimSpace(req.Recipients)
	if recipients == "" {
		return nil, errors.New("give at least one age public key (age1pq1...); its private key stays with you")
	}
	if strings.Contains(recipients, "AGE-SECRET-KEY") {
		return nil, errors.New("that is a private key: give the public key (age-keygen -y prints it), " +
			"and keep the private key away from this appliance")
	}
	recPath := filepath.Join(dir, setupBackupRecipients)
	if err := os.WriteFile(recPath, []byte(recipients+"\n"), 0o600); err != nil {
		return nil, err
	}
	if _, err := readRecipients(nil, []string{recPath}); err != nil {
		return nil, err
	}
	keep := req.Keep
	if keep <= 0 {
		keep = setupBackupKeep
	}
	cfg := backupConfig{To: strings.TrimSpace(req.To), Keep: keep, RecipientsFile: recPath}
	switch {
	case strings.HasPrefix(cfg.To, "s3://"):
		if req.S3Endpoint == "" || req.S3AccessKey == "" || req.S3SecretKey == "" {
			return nil, errors.New("an s3:// location needs the endpoint, an access key and its secret")
		}
		if strings.ContainsAny(req.S3AccessKey, ":\n") || strings.Contains(req.S3SecretKey, "\n") {
			return nil, errors.New("the access key must not contain ':' or a line break, the secret no line break")
		}
		keyPath := filepath.Join(dir, setupBackupS3Key)
		if err := os.WriteFile(keyPath, []byte(req.S3AccessKey+":"+req.S3SecretKey+"\n"), 0o600); err != nil {
			return nil, err
		}
		cfg.S3 = &backupS3Config{Endpoint: strings.TrimSpace(req.S3Endpoint), Region: strings.TrimSpace(req.S3Region),
			CredentialsFile: keyPath, Insecure: req.S3Insecure}
		if _, err := openStore(cfg.To, siteS3{endpoint: cfg.S3.Endpoint, credentialsFile: keyPath}); err != nil {
			return nil, err
		}
	case filepath.IsAbs(cfg.To):
		network, err := isNetworkFS(cfg.To)
		if err != nil {
			return nil, fmt.Errorf("%s: %w; mount the share first", cfg.To, err)
		}
		if !network {
			return nil, fmt.Errorf("%s is on this appliance's own disks; a backup must survive the appliance: "+
				"give s3:// or a directory on a mounted network share (NFS, SMB)", cfg.To)
		}
	default:
		return nil, fmt.Errorf("%q: give s3://bucket[/prefix] or the absolute path of a mounted network share", cfg.To)
	}
	return json.MarshalIndent(cfg, "", "  ")
}
