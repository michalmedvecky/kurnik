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
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/michalmedvecky/kurnik/internal/objectstore"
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
		b, err := s.open(access, secret)
		if err != nil {
			return nil, err
		}
		return &s3Store{bucket: b, prefix: prefix, site: s}, nil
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
	bucket *objectstore.Bucket
	prefix string
	site   siteS3
}

// explain adds what to do about a certificate of an unknown CA.
func (s *s3Store) explain(err error) error {
	if hint := s.site.caHint(err, "--s3-ca-file"); hint != "" {
		return fmt.Errorf("%w\n%s", err, hint)
	}
	return err
}

func (s *s3Store) String() string { return "s3://" + s.bucket.Name + "/" + s.prefix }

func (s *s3Store) put(name string, b []byte) error {
	return s.explain(s.bucket.Put(context.Background(), s.prefix+name, bytes.NewReader(b), int64(len(b))))
}

func (s *s3Store) get(name string) ([]byte, error) {
	r, err := s.bucket.Get(context.Background(), s.prefix+name)
	if err != nil {
		return nil, s.explain(err)
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

func (s *s3Store) remove(name string) error {
	return s.bucket.Delete(context.Background(), s.prefix+name)
}

// list lists the names under the prefix, without the prefix, one level deep.
func (s *s3Store) list() ([]string, error) {
	objects, err := s.bucket.List(context.Background(), s.prefix, true)
	if err != nil {
		return nil, s.explain(err)
	}
	out := make([]string, 0, len(objects))
	for _, o := range objects {
		out = append(out, strings.TrimPrefix(o.Key, s.prefix))
	}
	return out, nil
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
		prefixes[archiveOwner(n)] = true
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
