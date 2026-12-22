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
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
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
	return b.url() + "/" + (&url.URL{Path: key}).EscapedPath()
}

// do sends one request and returns the answer when it is a success; the
// caller closes its body.
func (b *Bucket) do(ctx context.Context, method, rawURL string, body io.ReadSeeker) (*http.Response, error) {
	var size int64
	sum := sha256.New()
	if body != nil {
		// The signature covers the body's checksum, so it is read twice.
		var err error
		if size, err = io.Copy(sum, body); err != nil {
			return nil, err
		}
		if _, err = body.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	var r io.Reader = http.NoBody
	if size > 0 {
		r = io.NopCloser(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	region := b.Region
	if region == "" {
		region = "us-east-1"
	}
	signV4(req, hex.EncodeToString(sum.Sum(nil)), b.AccessKey, b.Secret, region, time.Now())
	resp, err := (&http.Client{Timeout: b.Timeout}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("the S3 store at %s does not answer: %w", b.Endpoint, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	err = fmt.Errorf("%s in bucket %s at %s: %s %s", method, b.Name, b.Endpoint, resp.Status, strings.TrimSpace(string(msg)))
	if resp.StatusCode == http.StatusNotFound {
		err = fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return nil, err
}

// Put writes an object; it reads body twice.
func (b *Bucket) Put(ctx context.Context, key string, body io.ReadSeeker) error {
	resp, err := b.do(ctx, http.MethodPut, b.object(key), body)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Get opens an object; the caller closes it.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := b.do(ctx, http.MethodGet, b.object(key), nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Delete removes an object; one that is not there is no error.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	resp, err := b.do(ctx, http.MethodDelete, b.object(key), nil)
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
		resp, err := b.do(ctx, http.MethodGet, b.url()+"?"+q.Encode(), nil)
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
			resp, err := b.do(ctx, http.MethodGet, b.url()+"?list-type=2&max-keys=1", nil)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		}},
		{"write to the bucket", func() error { return b.Put(ctx, probe, bytes.NewReader([]byte("kurnik"))) }},
		{"delete in the bucket", func() error { return b.Delete(ctx, probe) }},
	} {
		if err := c.do(); err != nil {
			return fmt.Errorf("cannot %s: %w", c.what, err)
		}
	}
	return nil
}

// signV4 signs a request whose body has the SHA-256 payload, in hex.
func signV4(req *http.Request, payload, access, secret, region string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	day := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	headers := map[string]string{"host": req.URL.Host, "x-amz-content-sha256": payload, "x-amz-date": amzDate}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	slices.Sort(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")
	q := req.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canon := strings.Join([]string{req.Method, path, strings.Join(parts, "&"), canonHeaders.String(), signed,
		payload}, "\n")
	scope := day + "/" + region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canon))
	key := hmacSHA256([]byte("AWS4"+secret), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, "s3")
	key = hmacSHA256(key, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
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
