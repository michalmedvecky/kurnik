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

package etcdarchive

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"testing"
	"time"

	"filippo.io/age"
)

func newID(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func write(t *testing.T, db []byte, to ...age.Recipient) []byte {
	t.Helper()
	var out bytes.Buffer
	err := Write(&out, Manifest{Cluster: "web", Created: time.Unix(1700000000, 0).UTC()},
		map[string][]byte{"ca.crt": []byte("CA"), "etcd/ca.key": []byte("KEY")}, to, func(w io.Writer, m *Manifest) error {
			m.Revision = 7
			// In pieces that do not fit the parts.
			for b := db; len(b) > 0; {
				n := min(len(b), 100_001)
				if _, err := w.Write(b[:n]); err != nil {
					return err
				}
				b = b[n:]
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestArchive(t *testing.T) {
	tenant, admin := newID(t), newID(t)
	for _, size := range []int{0, 1, partSize, 2*partSize + 5} {
		db := make([]byte, size)
		_, _ = rand.NewChaCha8([32]byte{1}).Read(db)
		archive := write(t, db, tenant.Recipient(), admin.Recipient())
		if size > 0 && bytes.Contains(archive, db[:1+size/8]) && size > 100 {
			t.Error("the archive holds the snapshot in the clear")
		}
		for who, id := range map[string]age.Identity{"tenant": tenant, "administrator": admin} {
			var got bytes.Buffer
			m, pki, err := Read(bytes.NewReader(archive), &got, id)
			if err != nil {
				t.Fatalf("%d bytes, %s: %v", size, who, err)
			}
			if !bytes.Equal(got.Bytes(), db) || m.Cluster != "web" || m.Revision != 7 || m.SnapshotSize != int64(size) ||
				string(pki["etcd/ca.key"]) != "KEY" || len(pki) != 2 {
				t.Errorf("%d bytes, %s: manifest %+v, CAs %v, %d bytes back", size, who, m, pki, got.Len())
			}
		}
	}
}

func TestArchiveRefused(t *testing.T) {
	id := newID(t)
	archive := write(t, bytes.Repeat([]byte("x"), 1<<20), id.Recipient())
	if _, _, err := Read(bytes.NewReader(archive), io.Discard, newID(t)); err == nil {
		t.Error("another tenant's key opened the archive")
	}
	if _, _, err := Read(bytes.NewReader(archive[:len(archive)-1]), io.Discard, id); err == nil {
		t.Error("an archive cut short was accepted")
	}
	if err := Write(io.Discard, Manifest{}, nil, nil, func(io.Writer, *Manifest) error { return nil }); err == nil {
		t.Error("an archive without a recipient was written")
	}
	broken := errors.New("broken")
	if err := Write(io.Discard, Manifest{}, nil, []age.Recipient{id.Recipient()},
		func(io.Writer, *Manifest) error { return broken }); !errors.Is(err, broken) {
		t.Errorf("a failed snapshot gave %v", err)
	}
}

func TestKey(t *testing.T) {
	s := Snapshot{Owner: Owner{Installation: "x7k2p", Tenant: "team-a", TenantUID: "u1-2", Cluster: "web", ClusterUID: "c1-2"},
		Time: time.Date(2026, 12, 21, 18, 0, 5, 0, time.UTC), Reason: ReasonBefore + "v1.37.0", KubernetesVersion: "v1.36.7",
		Class: "standard-v0.5.0", Size: 9}
	const want = "etcd/x7k2p/team-a_u1-2/web_c1-2/20261221T180005Z_before-v1.37.0_v1.36.7_standard-v0.5.0.tar.gz.age"
	if s.Key() != want || s.Name() != "web-20261221-180005" {
		t.Errorf("key %s, name %s", s.Key(), s.Name())
	}
	if got, ok := ParseKey(want, 9); !ok || got != s {
		t.Errorf("read back %+v %v", got, ok)
	}
	for _, k := range []string{"", "etcd/x7k2p/.kurnik-probe", want + "/x", "a" + want, "etcd/x7k2p/team-a_u/web_c/notime_a_b_c.tar.gz.age"} {
		if _, ok := ParseKey(k, 0); ok {
			t.Errorf("%q was read as a snapshot", k)
		}
	}
}
