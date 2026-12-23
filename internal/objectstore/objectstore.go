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

// Package objectstore is a small client for an S3 store: the requests kurnik
// makes, signed with AWS Signature Version 4, in path style.
package objectstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNotFound is the error for an object that is not there.
var ErrNotFound = errors.New("no such object")

// Bucket is a bucket in an S3 store and the key to it.
type Bucket struct {
	// Endpoint is host[:port], without a scheme or path.
	Endpoint string
	Name     string
	// Region is us-east-1 when empty.
	Region            string
	AccessKey, Secret string
	// Insecure talks to the store over plain HTTP.
	Insecure bool
	// CA is what signed the store's certificate, in PEM; empty means the
	// authorities the system trusts.
	CA []byte
	// Timeout bounds one request, its body included; 0 means none but the
	// context's.
	Timeout time.Duration
}

// Object is one object of a listing.
type Object struct {
	Key      string
	Size     int64
	Modified time.Time
}

func (b *Bucket) url() string {
	scheme := "https"
	if b.Insecure {
		scheme = "http"
	}
	return scheme + "://" + b.Endpoint + "/" + url.PathEscape(b.Name)
}

func (b *Bucket) object(key string) string {
	return b.url() + "/" + strings.ReplaceAll(awsEscape(key), "%2F", "/")
}

// do sends one request, with the first size bytes of body, and returns the
// answer when it is a success; the caller closes its body.
func (b *Bucket) do(ctx context.Context, method, rawURL string, body io.ReaderAt, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	// The signature covers the body's checksum, so it is read twice.
	sum := sha256.New()
	if size > 0 {
		if n, err := io.Copy(sum, io.NewSectionReader(body, 0, size)); err != nil {
			return nil, err
		} else if n != size {
			return nil, fmt.Errorf("the body has %d bytes, not %d", n, size)
		}
		// A reader of its own for each time the body is sent: for a redirect,
		// and because the transport may still read when the answer is there.
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(body, 0, size)), nil }
		req.Body, _ = req.GetBody()
		req.ContentLength = size
	}
	signV4(req, hex.EncodeToString(sum.Sum(nil)), b.AccessKey, b.Secret, b.region(), time.Now())
	transport, err := transportFor(b.CA)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: transport, Timeout: b.Timeout, CheckRedirect: sameMethod}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("the S3 store at %s does not answer: %w", b.Endpoint, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	err = fmt.Errorf("%s in bucket %s at %s: %s %s", method, b.Name, b.Endpoint, resp.Status, strings.TrimSpace(string(msg)))
	// A bucket that is not there has the same status, and is no answer about
	// the object.
	if resp.StatusCode == http.StatusNotFound && !bytes.Contains(msg, []byte("NoSuchBucket")) {
		err = fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return nil, err
}

// Roots is the pool for a store's CA in PEM, or nil, the system's, for none.
// With a CA the system's authorities do not count: Mimir takes it the same way.
func Roots(ca []byte) (*x509.CertPool, error) {
	if len(ca) == 0 {
		return nil, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the CA of the S3 store holds no PEM certificate")
	}
	return pool, nil
}

// transports holds a transport for each CA, so that requests share
// connections. An installation has one store, so there are few.
var transports sync.Map

func transportFor(ca []byte) (http.RoundTripper, error) {
	if len(ca) == 0 {
		return http.DefaultTransport, nil
	}
	if t, ok := transports.Load(string(ca)); ok {
		return t.(*http.Transport), nil
	}
	roots, err := Roots(ca)
	if err != nil {
		return nil, err
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	shared, _ := transports.LoadOrStore(string(ca), t)
	return shared.(*http.Transport), nil
}

// sameMethod refuses a redirect that turns an upload or a deletion into a
// read, whose success would say nothing.
func sameMethod(req *http.Request, via []*http.Request) error {
	if req.Method != via[0].Method {
		return fmt.Errorf("a redirect to %s turns %s into %s; use the store's own address", req.URL.Host, via[0].Method, req.Method)
	}
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	return nil
}

// Put writes an object, the first size bytes of body.
func (b *Bucket) Put(ctx context.Context, key string, body io.ReaderAt, size int64) error {
	resp, err := b.do(ctx, http.MethodPut, b.object(key), body, size)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Get opens an object; the caller closes it.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := b.do(ctx, http.MethodGet, b.object(key), nil, 0)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Delete removes an object; one that is not there is no error.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	resp, err := b.do(ctx, http.MethodDelete, b.object(key), nil, 0)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// List lists the objects whose keys start with prefix, following
// continuation tokens. With oneLevel it leaves out those that have another
// "/" after the prefix.
func (b *Bucket) List(ctx context.Context, prefix string, oneLevel bool) ([]Object, error) {
	var out []Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if oneLevel {
			q.Set("delimiter", "/")
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := b.do(ctx, http.MethodGet, b.url()+"?"+q.Encode(), nil, 0)
		if err != nil {
			return nil, err
		}
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var res struct {
			Contents []struct {
				Key          string    `xml:"Key"`
				Size         int64     `xml:"Size"`
				LastModified time.Time `xml:"LastModified"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(answer, &res); err != nil {
			return nil, fmt.Errorf("the S3 store's list answer cannot be read: %w", err)
		}
		for _, c := range res.Contents {
			out = append(out, Object{Key: c.Key, Size: c.Size, Modified: c.LastModified})
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return out, nil
		}
		token = res.NextContinuationToken
	}
}

// Check tells whether the key may list, write and delete in the bucket. It
// writes the object probe and deletes it again.
func (b *Bucket) Check(ctx context.Context, probe string) error {
	for _, c := range []struct {
		what string
		do   func() error
	}{
		{"list the bucket", func() error {
			resp, err := b.do(ctx, http.MethodGet, b.url()+"?list-type=2&max-keys=1", nil, 0)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		}},
		{"write to the bucket", func() error { return b.Put(ctx, probe, strings.NewReader("kurnik"), 6) }},
		{"delete in the bucket", func() error { return b.Delete(ctx, probe) }},
	} {
		if err := c.do(); err != nil {
			return fmt.Errorf("cannot %s: %w", c.what, err)
		}
	}
	return nil
}

// Presign returns an address from which whoever has it can read the object
// until ttl has passed; S3 allows a week at most.
func (b *Bucket) Presign(key string, ttl time.Duration) (string, error) {
	u, err := url.Parse(b.object(key))
	if err != nil {
		return "", err
	}
	presign(u, b.AccessKey, b.Secret, b.region(), time.Now(), ttl)
	return u.String(), nil
}

func (b *Bucket) region() string {
	if b.Region == "" {
		return "us-east-1"
	}
	return b.Region
}

const (
	algorithm  = "AWS4-HMAC-SHA256"
	amzTime    = "20060102T150405Z"
	headerHost = "host"
)

func presign(u *url.URL, access, secret, region string, now time.Time, ttl time.Duration) {
	date := now.UTC().Format(amzTime)
	q := url.Values{"X-Amz-Algorithm": {algorithm}, "X-Amz-Credential": {access + "/" + scope(date, region)}, "X-Amz-Date": {date},
		"X-Amz-Expires": {strconv.Itoa(int(ttl.Seconds()))}, "X-Amz-SignedHeaders": {headerHost}}
	sig := signature(http.MethodGet, u, q, map[string]string{headerHost: u.Host}, "UNSIGNED-PAYLOAD", secret, region, date)
	u.RawQuery = canonicalQuery(q) + "&X-Amz-Signature=" + sig
}

// signV4 signs a request whose body has the SHA-256 payload, in hex.
func signV4(req *http.Request, payload, access, secret, region string, now time.Time) {
	date := now.UTC().Format(amzTime)
	req.Header.Set("X-Amz-Date", date)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	headers := map[string]string{headerHost: req.URL.Host, "x-amz-content-sha256": payload, "x-amz-date": date}
	sig := signature(req.Method, req.URL, req.URL.Query(), headers, payload, secret, region, date)
	req.Header.Set("Authorization", algorithm+" Credential="+access+"/"+scope(date, region)+
		", SignedHeaders="+strings.Join(slices.Sorted(maps.Keys(headers)), ";")+", Signature="+sig)
}

func scope(date, region string) string { return date[:8] + "/" + region + "/s3/aws4_request" }

// signature is that of Signature Version 4 for a request with these headers,
// their names in lower case.
func signature(method string, u *url.URL, q url.Values, headers map[string]string, payload, secret, region, date string) string {
	names := slices.Sorted(maps.Keys(headers))
	var lines strings.Builder
	for _, k := range names {
		lines.WriteString(k + ":" + headers[k] + "\n")
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	canon := strings.Join([]string{method, path, canonicalQuery(q), lines.String(), strings.Join(names, ";"), payload}, "\n")
	toSign := algorithm + "\n" + date + "\n" + scope(date, region) + "\n" + sha256Hex([]byte(canon))
	key := hmacSHA256([]byte("AWS4"+secret), date[:8])
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, "s3")
	key = hmacSHA256(key, "aws4_request")
	return hex.EncodeToString(hmacSHA256(key, toSign))
}

func canonicalQuery(q url.Values) string {
	parts := make([]string, 0, len(q))
	for _, k := range slices.Sorted(maps.Keys(q)) {
		for _, v := range q[k] {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

// awsEscape is URI encoding as Signature Version 4 wants it.
func awsEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte(data))
	return h.Sum(nil)
}
