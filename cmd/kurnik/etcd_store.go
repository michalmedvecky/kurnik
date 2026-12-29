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
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/michalmedvecky/kurnik/internal/controller"
)

// The store of the backups of clusters' etcd (decision 0039) is the one of
// the metrics: in the bundled store a bucket and a key of its own, so that
// Mimir's key does not open the backups; in the site's store the same bucket,
// where the backups are under etcd/.
const etcdBucket = "kurnik-etcd"

// etcdStore reads what an earlier run wrote for the operator, or nil.
func etcdStore(ctx string) (map[string][]byte, error) {
	out, err := output("kubectl", flagContext, ctx, "-n", controller.SystemNamespace, "get", "secret",
		controller.EtcdStoreSecret,
		"--ignore-not-found", "-o", "jsonpath={.data}")
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s/%s: %w", controller.SystemNamespace, controller.EtcdStoreSecret, err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var data map[string][]byte
	return data, json.Unmarshal([]byte(out), &data)
}

// bundledEtcdStore is the backups' part of the bundled store. A key from an
// earlier run stays.
func bundledEtcdStore(prev map[string][]byte) (map[string]string, error) {
	secret := string(prev[controller.KeyStoreSecretKey])
	if string(prev[controller.KeyStoreEndpoint]) != bundledEndpoint || secret == "" {
		b := make([]byte, 20)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		secret = hex.EncodeToString(b)
	}
	return map[string]string{
		controller.KeyStoreEndpoint:  bundledEndpoint,
		controller.KeyStoreBucket:    etcdBucket,
		controller.KeyStoreAccessKey: etcdBucket,
		controller.KeyStoreSecretKey: secret,
		controller.KeyStoreInsecure:  "true",
	}, nil
}

// siteEtcdStore is the backups' part of the site's store, from Mimir's
// settings for it.
func siteEtcdStore(env map[string]string) map[string]string {
	store := map[string]string{
		controller.KeyStoreEndpoint:  env[mimirEndpoint],
		controller.KeyStoreBucket:    env[mimirBucket],
		controller.KeyStoreRegion:    env[mimirRegion],
		controller.KeyStoreAccessKey: env[mimirAccessKey],
		controller.KeyStoreSecretKey: env[mimirSecretKey],
		controller.KeyStoreInsecure:  env[mimirInsecure],
	}
	if env[mimirCA] != "" {
		store[controller.KeyStoreCA] = env[mimirCA]
	}
	return store
}

// siteOfBackups is siteEtcdStore the other way round: Mimir's settings for the
// site's store that so far only the backups use, or nil.
func siteOfBackups(prev map[string][]byte) map[string][]byte {
	if e := string(prev[controller.KeyStoreEndpoint]); e == "" || e == bundledEndpoint {
		return nil
	}
	env := map[string][]byte{
		mimirEndpoint:  prev[controller.KeyStoreEndpoint],
		mimirBucket:    prev[controller.KeyStoreBucket],
		mimirRegion:    prev[controller.KeyStoreRegion],
		mimirAccessKey: prev[controller.KeyStoreAccessKey],
		mimirSecretKey: prev[controller.KeyStoreSecretKey],
		mimirInsecure:  prev[controller.KeyStoreInsecure],
	}
	if ca := prev[controller.KeyStoreCA]; len(ca) > 0 {
		env[mimirCA], env[mimirCAPath] = ca, []byte(mimirCAFile)
	}
	return env
}

// applyEtcdStore tells the operator where the backups go and who, besides the
// operator, can open them.
func (o monitoringOptions) applyEtcdStore(ctx string, store map[string]string, prev map[string][]byte) error {
	switch {
	case o.backupRecipients != "":
		b, err := os.ReadFile(o.backupRecipients)
		if err != nil {
			return err
		}
		store[controller.KeyStoreRecipients] = string(b)
	case len(prev[controller.KeyStoreRecipients]) > 0:
		store[controller.KeyStoreRecipients] = string(prev[controller.KeyStoreRecipients])
	}
	emptyIfUnset(store, controller.KeyStoreRegion, controller.KeyStoreCA)
	b, err := yaml.Marshal(map[string]any{keyAPIVersion: "v1", keyKind: kindSecret, keyStringData: store,
		keyMetadata: map[string]any{keyName: controller.EtcdStoreSecret, keyNamespace: controller.SystemNamespace}})
	if err != nil {
		return err
	}
	if err := apply(ctx, b); err != nil {
		return err
	}
	place := func(endpoint, bucket string) string { return "bucket " + bucket + " at " + endpoint }
	now := place(store[controller.KeyStoreEndpoint], store[controller.KeyStoreBucket])
	was := place(string(prev[controller.KeyStoreEndpoint]), string(prev[controller.KeyStoreBucket]))
	if prev != nil && was != now {
		fmt.Printf("  Backups of clusters' etcd now go to %s. Those in %s\n"+
			"  are no longer listed and cannot be restored.\n", now, was)
	}
	if store[controller.KeyStoreEndpoint] == bundledEndpoint {
		fmt.Println("  WARNING: backups of clusters' etcd go to the bundled object store, which is lost together with the\n" +
			"  management host. For production give your own S3 store: --monitoring-s3-endpoint and the options with it.")
	}
	if store[controller.KeyStoreRecipients] == "" {
		fmt.Println("  Only this installation can open these backups. With --backup-recipients-file, the owner of an\n" +
			"  age key can open them too when the installation is gone.")
	}
	return nil
}
