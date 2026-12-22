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

// Package etcdarchive is the format and the naming of the backups of
// workload clusters' etcd (decision 0039): an age-encrypted, gzipped tar like
// that of kurnik backup. The snapshot is in it in parts, so that it goes from
// the cluster to the archive without ever being on a disk in the clear.
package etcdarchive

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
	"regexp"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
)

// Kind tells these archives from those of kurnik backup.
const Kind = "WorkloadEtcdBackup"

const (
	format = 1
	// partSize is how much of the snapshot one member holds, and one part is
	// in memory.
	partSize = 4 << 20
	// maxSmall bounds a member that is read into memory whole.
	maxSmall = 1 << 20

	memberManifest = "manifest.json"
	// memberParts and a number: "cat etcd/snapshot.db.*" is the snapshot.
	memberParts = "etcd/snapshot.db."
	dirPKI      = "pki/"
)

// Manifest says what an archive holds. It is the archive's last member, since
// the snapshot's checksum is known only then; an archive without it is cut
// short.
type Manifest struct {
	Format            int       `json:"format"`
	Kind              string    `json:"kind"`
	Created           time.Time `json:"created"`
	Installation      string    `json:"installation"`
	Tenant            string    `json:"tenant"`
	Cluster           string    `json:"cluster"`
	ClusterUID        string    `json:"clusterUID"`
	Class             string    `json:"class"`
	KubernetesVersion string    `json:"kubernetesVersion"`
	EtcdVersion       string    `json:"etcdVersion"`
	Revision          int64     `json:"revision"`
	// SnapshotSize and SnapshotSHA256 are of the snapshot put together.
	SnapshotSize   int64             `json:"snapshotSize"`
	SnapshotSHA256 string            `json:"snapshotSHA256"`
	PKISHA256      map[string]string `json:"pkiSHA256"`
}

// Write writes an archive to w. pki are the cluster's CAs by file name as
// kubeadm lays them out. take writes the snapshot and then fills in what is
// known only after it. What w has received is worthless when Write returns an
// error.
func Write(w io.Writer, m Manifest, pki map[string][]byte, recipients []age.Recipient, take func(io.Writer, *Manifest) error) error {
	enc, err := age.Encrypt(w, recipients...)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(enc)
	tw := tar.NewWriter(zw)
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: m.Created}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	m.Format, m.Kind, m.PKISHA256 = format, Kind, map[string]string{}
	names := make([]string, 0, len(pki))
	for n := range pki {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		m.PKISHA256[n] = sum(pki[n])
		if err := add(dirPKI+n, pki[n]); err != nil {
			return err
		}
	}
	p := &parts{add: add}
	total := sha256.New()
	if err := take(io.MultiWriter(p, total), &m); err != nil {
		return err
	}
	if err := p.flush(); err != nil {
		return err
	}
	m.SnapshotSize, m.SnapshotSHA256 = p.size, hex.EncodeToString(total.Sum(nil))
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := add(memberManifest, b); err != nil {
		return err
	}
	return errors.Join(tw.Close(), zw.Close(), enc.Close())
}

// parts makes a member of every partSize bytes written to it.
type parts struct {
	add  func(string, []byte) error
	buf  bytes.Buffer
	n    int
	size int64
}

func (p *parts) Write(b []byte) (int, error) {
	written := 0
	for len(b) > 0 {
		k := min(len(b), partSize-p.buf.Len())
		p.buf.Write(b[:k])
		b, written = b[k:], written+k
		if p.buf.Len() == partSize {
			if err := p.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (p *parts) flush() error {
	if p.buf.Len() == 0 {
		return nil
	}
	err := p.add(fmt.Sprintf("%s%05d", memberParts, p.n), p.buf.Bytes())
	p.size += int64(p.buf.Len())
	p.n++
	p.buf.Reset()
	return err
}

// Read opens an archive, writes the snapshot to snapshot and returns the
// manifest and the CAs. What it wrote may be used only when the error is nil:
// the checksums are compared at the end.
func Read(r io.Reader, snapshot io.Writer, ids ...age.Identity) (*Manifest, map[string][]byte, error) {
	dec, err := age.Decrypt(r, ids...)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the archive: %w", err)
	}
	zr, err := gzip.NewReader(dec)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the archive: %w", err)
	}
	pki, total, next, size := map[string][]byte{}, sha256.New(), 0, int64(0)
	var m *Manifest
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading the archive: %w", err)
		}
		switch {
		case m != nil:
			return nil, nil, fmt.Errorf("the archive goes on after its manifest, with %q", h.Name)
		case h.Name == fmt.Sprintf("%s%05d", memberParts, next):
			n, err := io.Copy(io.MultiWriter(snapshot, total), tr)
			if err != nil {
				return nil, nil, fmt.Errorf("reading %s: %w", h.Name, err)
			}
			next, size = next+1, size+n
		case h.Name == memberManifest || strings.HasPrefix(h.Name, dirPKI):
			b, err := io.ReadAll(io.LimitReader(tr, maxSmall+1))
			if err == nil && len(b) > maxSmall {
				err = errors.New("the file is too large")
			}
			if err != nil {
				return nil, nil, fmt.Errorf("reading %s: %w", h.Name, err)
			}
			if h.Name != memberManifest {
				pki[strings.TrimPrefix(h.Name, dirPKI)] = b
				continue
			}
			m = &Manifest{}
			if err := json.Unmarshal(b, m); err != nil {
				return nil, nil, fmt.Errorf("reading the archive's manifest: %w", err)
			}
		default:
			return nil, nil, fmt.Errorf("the archive holds an unexpected file %q", h.Name)
		}
	}
	if m == nil {
		return nil, nil, errors.New("the archive is cut short: it has no manifest")
	}
	return m, pki, m.check(pki, size, hex.EncodeToString(total.Sum(nil)))
}

func (m *Manifest) check(pki map[string][]byte, size int64, sha string) error {
	if m.Kind != Kind || m.Format != format {
		return fmt.Errorf("the archive is of kind %q, format %d; this kurnik reads %s, format %d", m.Kind, m.Format, Kind, format)
	}
	if size != m.SnapshotSize || sha != m.SnapshotSHA256 {
		return errors.New("the snapshot in the archive does not fit its checksum")
	}
	if len(pki) != len(m.PKISHA256) {
		return errors.New("the archive does not hold the CA files its manifest names")
	}
	for n, b := range pki {
		if m.PKISHA256[n] != sum(b) {
			return fmt.Errorf("the archive's file %s does not fit its checksum", n)
		}
	}
	return nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ReasonScheduled is the reason of a snapshot that the schedule asked for.
// Every other reason is ReasonBefore and the release or version that the
// cluster was about to change to, or ReasonRestore.
const (
	ReasonScheduled = "scheduled"
	ReasonBefore    = "before-"
	ReasonRestore   = "before-restore"
)

const (
	keyTime   = "20060102T150405Z"
	extension = ".tar.gz.age"
)

// Owner is the cluster that a snapshot is of. The UIDs keep a tenant or
// cluster made later under the same name from what is not its own.
type Owner struct {
	Installation, Tenant, TenantUID, Cluster, ClusterUID string
}

// InstallationPrefix starts the keys of all of an installation's snapshots.
func InstallationPrefix(installation string) string { return "etcd/" + installation + "/" }

// TenantPrefix starts the keys of all of a tenant's snapshots.
func (o Owner) TenantPrefix() string {
	return InstallationPrefix(o.Installation) + o.Tenant + "_" + o.TenantUID + "/"
}

// Snapshot is one stored archive. Everything is in the key, so that the list
// of snapshots can be made from the store alone.
type Snapshot struct {
	Owner
	Time              time.Time
	Reason            string
	KubernetesVersion string
	Class             string
	// Size of the archive in the store.
	Size int64
}

// Key is the object's key in the store.
func (s Snapshot) Key() string {
	return s.TenantPrefix() + s.Cluster + "_" + s.ClusterUID + "/" +
		strings.Join([]string{s.Time.UTC().Format(keyTime), s.Reason, s.KubernetesVersion, s.Class}, "_") + extension
}

// Name is the name of the snapshot's EtcdSnapshot.
func (s Snapshot) Name() string { return s.Cluster + "-" + s.Time.UTC().Format("20060102-150405") }

// Scheduled tells whether the snapshot counts towards those the owner keeps.
func (s Snapshot) Scheduled() bool { return s.Reason == ReasonScheduled }

const word = `([^/_]+)`

var keyRE = regexp.MustCompile(`^etcd/` + word + `/` + word + `_` + word + `/` + word + `_` + word + `/` +
	word + `_` + word + `_` + word + `_` + word + regexp.QuoteMeta(extension) + `$`)

// ParseKey reads a key that Key made; ok is false for every other key.
func ParseKey(key string, size int64) (s Snapshot, ok bool) {
	m := keyRE.FindStringSubmatch(key)
	if m == nil {
		return Snapshot{}, false
	}
	t, err := time.Parse(keyTime, m[6])
	if err != nil {
		return Snapshot{}, false
	}
	return Snapshot{Owner: Owner{Installation: m[1], Tenant: m[2], TenantUID: m[3], Cluster: m[4], ClusterUID: m[5]},
		Time: t, Reason: m[7], KubernetesVersion: m[8], Class: m[9], Size: size}, true
}
