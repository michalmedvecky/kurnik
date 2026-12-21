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
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// backupStore is where archives go: a directory or an S3 bucket.
type backupStore interface {
	put(name string, b []byte) error
	get(name string) ([]byte, error)
	list() ([]string, error)
	remove(name string) error
	String() string
}

// openStore parses a --to or --from location: s3://bucket/prefix or a
// directory. For S3, s holds the endpoint, region and credentials file.
func openStore(loc string, s siteS3) (backupStore, error) {
	if rest, ok := strings.CutPrefix(loc, "s3://"); ok {
		bucket, prefix, _ := strings.Cut(rest, "/")
		if bucket == "" {
			return nil, fmt.Errorf("%q names no bucket; write s3://bucket[/prefix]", loc)
		}
		if s.endpoint == "" || s.credentialsFile == "" {
			return nil, errors.New("an s3:// location needs --s3-endpoint and --s3-credentials-file")
		}
		if strings.Contains(s.endpoint, "/") {
			return nil, fmt.Errorf("--s3-endpoint %q must be host[:port], without a scheme or path", s.endpoint)
		}
		access, secret, err := readS3Credentials(s.credentialsFile)
		if err != nil {
			return nil, err
		}
		if prefix != "" && !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		s.bucket = bucket
		return &s3Store{site: s, prefix: prefix, access: access, secret: secret}, nil
	}
	if strings.Contains(loc, "://") {
		return nil, fmt.Errorf("%q: only s3:// or a directory is supported", loc)
	}
	return dirStore(loc), nil
}

type dirStore string

func (d dirStore) String() string { return string(d) }

func (d dirStore) put(name string, b []byte) error {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(string(d), "."+name+".part")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(string(d), name))
}

func (d dirStore) get(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), name))
}

func (d dirStore) list() ([]string, error) {
	es, err := os.ReadDir(string(d))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (d dirStore) remove(name string) error { return os.Remove(filepath.Join(string(d), name)) }

type s3Store struct {
	site           siteS3
	prefix         string
	access, secret string
}

func (s *s3Store) String() string { return "s3://" + s.site.bucket + "/" + s.prefix }

func (s *s3Store) base() string {
	scheme := "https"
	if s.site.insecure {
		scheme = "http"
	}
	return scheme + "://" + s.site.endpoint + "/" + url.PathEscape(s.site.bucket)
}

func (s *s3Store) do(method, rawURL string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	region := s.site.region
	if region == "" {
		region = "us-east-1"
	}
	signV4(req, body, s.access, s.secret, region, time.Now())
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("the S3 store at %s does not answer: %w", s.site.endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		msg := b
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return nil, fmt.Errorf("%s %s: %s %s", method, s, resp.Status, strings.TrimSpace(string(msg)))
	}
	return b, nil
}

func (s *s3Store) object(name string) string {
	return s.base() + "/" + (&url.URL{Path: s.prefix + name}).EscapedPath()
}

func (s *s3Store) put(name string, b []byte) error {
	_, err := s.do(http.MethodPut, s.object(name), b)
	return err
}

func (s *s3Store) get(name string) ([]byte, error) { return s.do(http.MethodGet, s.object(name), nil) }

func (s *s3Store) remove(name string) error {
	_, err := s.do(http.MethodDelete, s.object(name), nil)
	return err
}

// list lists the names under the prefix, without the prefix, one level
// deep, following continuation tokens.
func (s *s3Store) list() ([]string, error) {
	var out []string
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.prefix}, "delimiter": {"/"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		b, err := s.do(http.MethodGet, s.base()+"?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Contents []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(b, &res); err != nil {
			return nil, fmt.Errorf("the S3 store's list answer cannot be read: %w", err)
		}
		for _, c := range res.Contents {
			out = append(out, strings.TrimPrefix(c.Key, s.prefix))
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return out, nil
		}
		token = res.NextContinuationToken
	}
}

// newestArchive picks the newest archive in a store. Archives of more than
// one installation are refused: restore must not guess which one.
func newestArchive(names []string) (string, error) {
	var mine []string
	prefixes := map[string]bool{}
	for _, n := range names {
		if !isArchiveName(n) {
			continue
		}
		mine = append(mine, n)
		// kurnik-backup-<who>-<time>.tar.gz.age
		trimmed := strings.TrimSuffix(n, ".tar.gz.age")
		if i := strings.LastIndex(trimmed, "-"); i > 0 {
			prefixes[trimmed[:i+1]] = true
		}
	}
	if len(mine) == 0 {
		return "", errors.New("there is no kurnik backup archive there")
	}
	if len(prefixes) > 1 {
		var ps []string
		for p := range prefixes {
			ps = append(ps, p+"*")
		}
		slices.Sort(ps)
		return "", fmt.Errorf("there are archives of more than one installation (%s); name the archive",
			strings.Join(ps, ", "))
	}
	slices.Sort(mine)
	return mine[len(mine)-1], nil
}
