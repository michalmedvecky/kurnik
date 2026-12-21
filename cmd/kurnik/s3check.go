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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// checkBucket tells whether the installation's own S3 store lets the key
// list, write and delete in the bucket, as Mimir will. It runs where
// kurnik init runs; the management cluster must reach the store as well.
func checkBucket(s siteS3, access, secret string) error {
	scheme := schemeHTTPS
	if s.insecure {
		scheme = "http"
	}
	base := scheme + "://" + s.endpoint + "/" + url.PathEscape(s.bucket)
	region := s.region
	if region == "" {
		region = "us-east-1"
	}
	cl := &http.Client{Timeout: 20 * time.Second}
	object := base + "/kurnik-init-check"
	for _, c := range []struct {
		method, url string
		body        []byte
		what        string
	}{
		{http.MethodGet, base + "?list-type=2&max-keys=1", nil, "list the bucket"},
		{http.MethodPut, object, []byte("kurnik"), "write to the bucket"},
		{http.MethodDelete, object, nil, "delete in the bucket"},
	} {
		req, err := http.NewRequest(c.method, c.url, bytes.NewReader(c.body))
		if err != nil {
			return err
		}
		signV4(req, c.body, access, secret, region, time.Now())
		resp, err := cl.Do(req)
		if err != nil {
			return fmt.Errorf("the S3 store at %s does not answer: %w", s.endpoint, err)
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("the key in --monitoring-s3-credentials-file cannot %s %s at %s: %s %s",
				c.what, s.bucket, s.endpoint, resp.Status, strings.TrimSpace(string(msg)))
		}
	}
	return nil
}

// signV4 signs an S3 request with AWS Signature Version 4, path style.
func signV4(req *http.Request, body []byte, access, secret, region string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	day := amzDate[:8]
	payload := sha256Hex(body)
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
