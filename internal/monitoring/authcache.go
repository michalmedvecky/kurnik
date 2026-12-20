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

package monitoring

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// cacheLimit bounds the answers kept; past it, expired answers are dropped
// and, if that is not enough, all of them.
const cacheLimit = 10000

// CachedAuthorizer keeps the answers of next for a short while, as the
// Kubernetes delegating authorizer does: a dashboard sends many reads at
// once, and each would otherwise cost a SubjectAccessReview. A grant taken
// away counts after at most allowTTL, a new grant after at most denyTTL;
// errors are not kept. Requests for the same answer that arrive together
// share one review.
func CachedAuthorizer(next Authorizer, allowTTL, denyTTL time.Duration, now func() time.Time) Authorizer {
	type answer struct {
		allowed bool
		reason  string
		until   time.Time
	}
	var mu sync.Mutex
	var flight singleflight.Group
	cache := map[string]answer{}
	return func(ctx context.Context, c Caller, tenant string) (bool, string, error) {
		key := authKey(c, tenant)
		t := now()
		mu.Lock()
		a, ok := cache[key]
		mu.Unlock()
		if ok && t.Before(a.until) {
			return a.allowed, a.reason, nil
		}
		v, err, _ := flight.Do(key, func() (any, error) {
			allowed, reason, err := next(ctx, c, tenant)
			return answer{allowed: allowed, reason: reason}, err
		})
		if err != nil {
			return false, "", err
		}
		got, _ := v.(answer)
		allowed, reason := got.allowed, got.reason
		ttl := denyTTL
		if allowed {
			ttl = allowTTL
		}
		mu.Lock()
		defer mu.Unlock()
		if len(cache) >= cacheLimit {
			for k, v := range cache {
				if !t.Before(v.until) {
					delete(cache, k)
				}
			}
			if len(cache) >= cacheLimit {
				clear(cache)
			}
		}
		cache[key] = answer{allowed: allowed, reason: reason, until: t.Add(ttl)}
		return allowed, reason, nil
	}
}

// authKey is one string for everything the answer depends on: JSON, so
// no two callers share a key whatever their names hold.
func authKey(c Caller, tenant string) string {
	groups := slices.Clone(c.Groups)
	slices.Sort(groups)
	extra := make(map[string][]string, len(c.Extra))
	for k, v := range c.Extra {
		v = slices.Clone(v)
		slices.Sort(v)
		extra[k] = v
	}
	// Marshalling strings, slices and a map of them cannot fail; map keys
	// come out sorted.
	b, _ := json.Marshal(struct {
		Tenant string              `json:"t"`
		User   string              `json:"u"`
		Groups []string            `json:"g"`
		Extra  map[string][]string `json:"e"`
	}{tenant, c.User, groups, extra})
	return string(b)
}
