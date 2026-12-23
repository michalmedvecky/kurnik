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

package objectstore

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// The example "GET Bucket (List Objects)" of the Signature Version 4
// documentation for S3.
func TestSignV4(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", nil)
	signV4(req, sha256Hex(nil), "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1",
		time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;x-amz-content-sha256;x-amz-date, " +
		"Signature=34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization\n%s\nwant\n%s", got, want)
	}
}

// The example of the same documentation for a presigned address.
func TestPresign(t *testing.T) {
	u, _ := url.Parse("https://examplebucket.s3.amazonaws.com/test.txt")
	presign(u, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1",
		time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC), 24*time.Hour)
	want := "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256&" +
		"X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z&" +
		"X-Amz-Expires=86400&X-Amz-SignedHeaders=host&" +
		"X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if u.String() != want {
		t.Errorf("address\n%s\nwant\n%s", u, want)
	}
}

// bucketServer is a bucket in memory that lists two objects at a time.
func bucketServer(t *testing.T, objects map[string]string) *Bucket {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/b/")
		switch {
		case r.URL.Path == "/b":
			var keys []string
			for k := range objects {
				rest, ok := strings.CutPrefix(k, r.URL.Query().Get("prefix"))
				if ok && k > r.URL.Query().Get("continuation-token") &&
					(r.URL.Query().Get("delimiter") == "" || !strings.Contains(rest, "/")) {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			more := len(keys) > 2
			keys = keys[:min(len(keys), 2)]
			_, _ = fmt.Fprint(w, "<ListBucketResult>")
			for _, k := range keys {
				_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><LastModified>2026-12-22T06:00:00.000Z</LastModified></Contents>",
					k, len(objects[k]))
			}
			if more {
				_, _ = fmt.Fprintf(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>%s</NextContinuationToken>", keys[1])
			}
			_, _ = fmt.Fprint(w, "</ListBucketResult>")
		case r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("X-Amz-Content-Sha256") != sha256Hex(b) || r.ContentLength != int64(len(b)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			objects[key] = string(b)
		case r.Method == http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			b, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, b)
		}
	}))
	t.Cleanup(srv.Close)
	return &Bucket{Endpoint: strings.TrimPrefix(srv.URL, "http://"), Name: "b", AccessKey: "ak", Secret: "sk", Insecure: true}
}

func TestBucket(t *testing.T) {
	objects := map[string]string{"a/1": "x", "a/2": "xx", "a/3": "xxx", "a/b/4": "xxxx", "other": "y"}
	b := bucketServer(t, objects)
	ctx := t.Context()
	for _, tc := range []struct {
		oneLevel bool
		want     string
	}{{true, "a/1 a/2 a/3"}, {false, "a/1 a/2 a/3 a/b/4"}} {
		l, err := b.List(ctx, "a/", tc.oneLevel)
		if err != nil {
			t.Fatal(err)
		}
		keys := make([]string, 0, len(l))
		for _, o := range l {
			keys = append(keys, o.Key)
			if o.Size != int64(len(objects[o.Key])) || !o.Modified.Equal(time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)) {
				t.Errorf("object %+v", o)
			}
		}
		if got := strings.Join(keys, " "); got != tc.want {
			t.Errorf("one level %v: %s, want %s", tc.oneLevel, got, tc.want)
		}
	}
	for _, body := range []string{"snapshot", ""} {
		if err := b.Put(ctx, "new key", strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
		r, err := b.Get(ctx, "new key")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || string(got) != body {
			t.Errorf("read %q (%v), want %q", got, err, body)
		}
		_ = r.Close()
	}
	if err := b.Delete(ctx, "new key"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, "new key"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a deleted object: %v, want ErrNotFound", err)
	}
	if err := b.Check(ctx, "probe"); err != nil {
		t.Error(err)
	}
	if _, left := objects["probe"]; left {
		t.Error("the check left its object")
	}
	b.AccessKey = "wrong"
	if err := b.Check(ctx, "probe"); err == nil || !strings.Contains(err.Error(), "cannot list the bucket") {
		t.Errorf("a wrong key: %v", err)
	}
}

// A store may send a request on to another path. An upload then arrives
// whole, or fails: it never counts as done when nothing was stored.
func TestRedirects(t *testing.T) {
	for status, wantStored := range map[int]bool{http.StatusTemporaryRedirect: true, http.StatusPermanentRedirect: true,
		http.StatusMovedPermanently: false, http.StatusFound: false} {
		stored := ""
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/moved" {
				http.Redirect(w, r, "/moved", status)
				return
			}
			b, _ := io.ReadAll(r.Body)
			stored = r.Method + " " + string(b)
		}))
		b := &Bucket{Endpoint: strings.TrimPrefix(srv.URL, "http://"), Name: "b", Insecure: true}
		err := b.Put(t.Context(), "k", strings.NewReader("data"), 4)
		srv.Close()
		if wantStored && (err != nil || stored != "PUT data") {
			t.Errorf("%d: stored %q, %v", status, stored, err)
		}
		if !wantStored && err == nil {
			t.Errorf("%d: the upload counts as done, but the store got %q", status, stored)
		}
	}
}

// A bucket that is not there must not pass for an object already deleted.
func TestMissingBucket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<Error><Code>NoSuchBucket</Code></Error>")
	}))
	defer srv.Close()
	b := &Bucket{Endpoint: strings.TrimPrefix(srv.URL, "http://"), Name: "b", Insecure: true}
	if err := b.Delete(t.Context(), "k"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("deleting in a missing bucket: %v", err)
	}
}

// A store whose certificate no public authority signed needs its CA, and only
// that CA counts then.
func TestCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "content")
	}))
	defer srv.Close()
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	b := &Bucket{Endpoint: strings.TrimPrefix(srv.URL, "https://"), Name: "b"}
	var unknown x509.UnknownAuthorityError
	if _, err := b.Get(t.Context(), "a"); !errors.As(err, &unknown) {
		t.Errorf("without the CA: %v", err)
	}
	b.CA = ca
	r, err := b.Get(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	b.CA = []byte("junk")
	if _, err := b.Get(t.Context(), "a"); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("with junk for a CA: %v", err)
	}
}

// A key is encoded as the signature wants it, also where Go would leave a
// character as it is: some stores check their own encoding.
func TestObjectAddress(t *testing.T) {
	b := &Bucket{Endpoint: "s3.example.org", Name: "b", AccessKey: "ak", Secret: "sk"}
	address, err := b.Presign("etcd/a+b c:d=e.age", time.Hour)
	if want := "https://s3.example.org/b/etcd/a%2Bb%20c%3Ad%3De.age?"; err != nil || !strings.HasPrefix(address, want) {
		t.Errorf("%s, %v, want %s", address, err, want)
	}
}
