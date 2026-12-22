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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
)

// backupFormat is the version of the archive layout. Restore refuses
// archives of another format.
const backupFormat = 1

// Members of a backup archive (decision 0034).
const (
	memberManifest  = "manifest.json"
	memberSnapshot  = "etcd/snapshot.db"
	memberInventory = "inventory.json"
	memberPKIDir    = "pki/"
)

// pkiFiles are the CA material of a kubeadm cluster, relative to
// /etc/kubernetes/pki. kubeadm keeps a CA it finds and makes the leaf
// certificates from it, so a cluster made with these accepts every
// certificate and service account token the old one issued.
var pkiFiles = []string{
	"ca.crt", "ca.key",
	"front-proxy-ca.crt", "front-proxy-ca.key",
	"etcd/ca.crt", "etcd/ca.key",
	"sa.key", "sa.pub",
}

// backupManifest describes an archive.
type backupManifest struct {
	Format            int       `json:"format"`
	KurnikVersion     string    `json:"kurnikVersion"`
	Created           time.Time `json:"created"`
	InstallationID    string    `json:"installationID,omitempty"`
	KindCluster       string    `json:"kindCluster"`
	NodeImage         string    `json:"nodeImage"`
	KubernetesVersion string    `json:"kubernetesVersion"`
	Images            []string  `json:"images,omitempty"`
	// HostedPorts: the kind cluster published the ports of hosted clusters.
	HostedPorts bool `json:"hostedPorts,omitempty"`
	// Hosted are the datastores of hosted clusters.
	Hosted []hostedDatastore `json:"hosted,omitempty"`
	// UnreadyPods were not running and ready at backup time; restore does
	// not wait for them.
	UnreadyPods []string          `json:"unreadyPods,omitempty"`
	SHA256      map[string]string `json:"sha256"`
}

// inventoryItem is one object that restore checks for, by UID.
type inventoryItem struct {
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

func (i inventoryItem) String() string {
	if i.Namespace == "" {
		return i.Resource + " " + i.Name
	}
	return i.Resource + " " + i.Namespace + "/" + i.Name
}

// missingItems lists what of want is not in have with the same UID.
func missingItems(want, have []inventoryItem) []inventoryItem {
	got := map[inventoryItem]bool{}
	for _, i := range have {
		got[i] = true
	}
	var missing []inventoryItem
	for _, i := range want {
		if !got[i] {
			missing = append(missing, i)
		}
	}
	return missing
}

// writeArchive packs the files of dir (snapshot, pki, inventory) and the
// manifest into a gzipped tar, encrypted to the recipients. It fills in
// the manifest's checksums.
func writeArchive(w io.Writer, dir string, m backupManifest, recipients []age.Recipient) error {
	if len(recipients) == 0 {
		return errors.New("a backup is always encrypted: give --recipient or --recipients-file")
	}
	var names []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(names)
	m.Format = backupFormat
	m.SHA256 = map[string]string{}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m.SHA256[n] = hex.EncodeToString(sum[:])
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}

	enc, err := age.Encrypt(w, recipients...)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(enc)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)),
			ModTime: m.Created, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := add(memberManifest, manifest); err != nil {
		return err
	}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		if err := add(n, b); err != nil {
			return err
		}
	}
	for _, c := range []io.Closer{tw, gz, enc} {
		if err := c.Close(); err != nil {
			return err
		}
	}
	return nil
}

// maxMember is the largest member restore reads: etcd's own limit on its
// database is 8 GiB.
const maxMember = 8 << 30

// allowedMember tells whether name is one of the members an archive has.
func allowedMember(name string) bool {
	if name == memberManifest || name == memberSnapshot || name == memberInventory ||
		hostedMemberRE.MatchString(name) {
		return true
	}
	f, ok := strings.CutPrefix(name, memberPKIDir)
	return ok && slices.Contains(pkiFiles, f)
}

// readArchive decrypts an archive into dir (which must exist, mode 0700)
// and checks every member against the manifest.
func readArchive(r io.Reader, dir string, identities []age.Identity) (backupManifest, error) {
	var m backupManifest
	dec, err := age.Decrypt(r, identities...)
	if err != nil {
		return m, fmt.Errorf("cannot decrypt the backup with the --identity key: %w", err)
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		return m, fmt.Errorf("the backup is not a kurnik backup archive: %w", err)
	}
	tr := tar.NewReader(gz)
	sums := map[string]string{}
	var manifest []byte
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return m, fmt.Errorf("the backup archive is damaged: %w", err)
		}
		name := h.Name
		if h.Typeflag != tar.TypeReg || !allowedMember(name) {
			return m, fmt.Errorf("the backup archive holds an unexpected entry %q", h.Name)
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxMember+1))
		if err != nil {
			return m, fmt.Errorf("the backup archive is damaged: %w", err)
		}
		if len(b) > maxMember {
			return m, fmt.Errorf("%s in the backup is larger than %d bytes", name, maxMember)
		}
		if name == memberManifest {
			manifest = b
			continue
		}
		sum := sha256.Sum256(b)
		sums[name] = hex.EncodeToString(sum[:])
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return m, err
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			return m, err
		}
	}
	if manifest == nil {
		return m, errors.New("the backup archive has no manifest")
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return m, fmt.Errorf("the backup's manifest cannot be read: %w", err)
	}
	if m.Format != backupFormat {
		return m, fmt.Errorf("the backup has format %d; this kurnik reads format %d", m.Format, backupFormat)
	}
	for name, want := range m.SHA256 {
		if sums[name] != want {
			return m, fmt.Errorf("%s in the backup does not match its checksum", name)
		}
	}
	for name := range sums {
		if _, ok := m.SHA256[name]; !ok {
			return m, fmt.Errorf("%s in the backup is not listed in its manifest", name)
		}
	}
	if _, ok := m.SHA256[memberSnapshot]; !ok {
		return m, errors.New("the backup has no etcd snapshot")
	}
	for _, f := range pkiFiles {
		if _, ok := m.SHA256[memberPKIDir+f]; !ok {
			return m, fmt.Errorf("the backup lacks %s of the cluster's CA", f)
		}
	}
	return m, checkHosted(m)
}

// readRecipients reads age recipients from --recipient values and files.
// Only post-quantum (hybrid, age1pq1...) keys are taken: an archive may be
// kept for years and holds every tenant's token.
func readRecipients(values, files []string) ([]age.Recipient, error) {
	var out []age.Recipient
	for _, v := range values {
		r, err := age.ParseHybridRecipient(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("--recipient: %w (a post-quantum age key, age1pq1..., is needed: "+
				"age-keygen of age 1.4 or newer makes one by default, 1.3 with -pq)", err)
		}
		out = append(out, r)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		rs, err := age.ParsePostQuantumRecipients(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w (post-quantum age keys, age1pq1..., are needed: "+
				"age-keygen of age 1.4 or newer makes them by default, 1.3 with -pq)", f, err)
		}
		out = append(out, rs...)
	}
	return out, nil
}

// readIdentities reads age private keys from a file.
func readIdentities(file string) ([]age.Identity, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	ids, err := age.ParseIdentities(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return ids, nil
}

// archiveName is the name of an archive: installation, then UTC time, so
// names of one installation sort by age.
func archiveName(m backupManifest) string {
	return archivePrefix(m) + m.Created.UTC().Format("20060102T150405Z") + ".tar.gz.age"
}

func archivePrefix(m backupManifest) string {
	who := m.InstallationID
	if who == "" {
		who = m.KindCluster
	}
	return "kurnik-backup-" + who + "-"
}

// archiveNameRE matches the names archiveName makes; group 1 is the
// prefix (installation), group 2 the time.
var archiveNameRE = regexp.MustCompile(`^(kurnik-backup-.+-)(\d{8}T\d{6}Z)\.tar\.gz\.age$`)

// isArchiveName tells whether name is an archive kurnik backup wrote.
func isArchiveName(name string) bool { return archiveNameRE.MatchString(name) }

// archiveOwner is the prefix of an archive's name: whose it is. A prefix
// that is itself the start of another installation's prefix does not
// match it.
func archiveOwner(name string) string {
	m := archiveNameRE.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return m[1]
}

// expired picks the archives beyond the newest keep, among names that
// start with prefix.
func expired(names []string, prefix string, keep int) []string {
	var mine []string
	for _, n := range names {
		if archiveOwner(n) == prefix {
			mine = append(mine, n)
		}
	}
	if keep <= 0 || len(mine) <= keep {
		return nil
	}
	slices.Sort(mine)
	return mine[:len(mine)-keep]
}
