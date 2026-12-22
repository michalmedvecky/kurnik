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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// applied puts a kubectl on PATH that keeps what it is told to apply.
func applied(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "applied")
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\ncat >> "+file+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(file)
		return string(b)
	}
}

func siteBackups() map[string][]byte {
	return map[string][]byte{controller.KeyStoreEndpoint: []byte("s3.example.org"), controller.KeyStoreBucket: []byte("a"),
		controller.KeyStoreAccessKey: []byte("id"), controller.KeyStoreSecretKey: []byte("x"),
		controller.KeyStoreInsecure: []byte("false"), controller.KeyStoreCA: []byte("PEM")}
}

// Backups in the site's store stay there when monitoring is turned on later.
func TestMonitoringKeepsStoreOfBackups(t *testing.T) {
	manifests := applied(t)
	o := monitoringOptions{enabled: true}
	prev := previous{s3: siteOfBackups(siteBackups())}
	o.fill(prev)
	env, etcd, err := o.objectStoreSecrets("ctx", prev, siteBackups())
	if err != nil || !o.site() {
		t.Fatalf("site %v, %v", o.site(), err)
	}
	if etcd[controller.KeyStoreEndpoint] != "s3.example.org" || etcd[controller.KeyStoreSecretKey] != "x" ||
		env[mimirBucket] != "a" {
		t.Errorf("backups go to %v, metrics to %v", etcd, env)
	}
	if etcd[controller.KeyStoreCA] != "PEM" || env[mimirCA] != "PEM" || env[mimirCAPath] != mimirCAFile {
		t.Errorf("the store's CA is lost: %v, %v", etcd, env)
	}
	if !strings.Contains(manifests(), "mimir-s3") {
		t.Error("Mimir is not told its store")
	}
	bundled := map[string][]byte{controller.KeyStoreEndpoint: []byte(bundledEndpoint)}
	if siteOfBackups(nil) != nil || siteOfBackups(bundled) != nil {
		t.Error("the bundled store taken for the site's")
	}
}

func TestBackupRecipientsWithoutMonitoring(t *testing.T) {
	manifests := applied(t)
	file := filepath.Join(t.TempDir(), "key.pub")
	if err := os.WriteFile(file, []byte("age1example"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The fake kubectl answers that there is no earlier store.
	err := monitoringOptions{backupRecipients: file}.install("ctx", t.TempDir(), "image")
	if err == nil || !strings.Contains(err.Error(), "--monitoring-s3-endpoint") || manifests() != "" {
		t.Errorf("recipients without a store: %v", err)
	}
}

func TestSumBackupQuotas(t *testing.T) {
	if got := sumBackupQuotas("q50\nq\nq0\n"); got != 50+controller.DefaultBackupGiB {
		t.Errorf("sum %d", got)
	}
}
