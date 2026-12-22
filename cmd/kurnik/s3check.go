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
	"context"
	"fmt"
	"time"

	"github.com/michalmedvecky/kurnik/internal/objectstore"
)

// open returns the bucket of the site's store, for the given key.
func (s siteS3) open(access, secret string) *objectstore.Bucket {
	return &objectstore.Bucket{Endpoint: s.endpoint, Name: s.bucket, Region: s.region, Insecure: s.insecure,
		AccessKey: access, Secret: secret, Timeout: 10 * time.Minute}
}

// checkBucket tells whether the installation's own S3 store lets the key
// list, write and delete in the bucket, as Mimir will. It runs where
// kurnik init runs; the management cluster must reach the store as well.
func checkBucket(s siteS3, access, secret string) error {
	b := s.open(access, secret)
	b.Timeout = 20 * time.Second
	if err := b.Check(context.Background(), "kurnik-init-check"); err != nil {
		return fmt.Errorf("with the key in --monitoring-s3-credentials-file, kurnik %w", err)
	}
	return nil
}
