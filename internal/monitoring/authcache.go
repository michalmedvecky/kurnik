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
	"slices"
	"strings"
	"sync"
	"time"
)

// cacheLimit bounds the answers kept; past it, expired answers are dropped
// and, if that is not enough, all of them.
const cacheLimit = 10000

// CachedAuthorizer keeps the answers of next for a short while, as the
// Kubernetes delegating authorizer does: a dashboard sends many reads at
// once, and each would otherwise cost a SubjectAccessReview. A grant taken
// away counts after at most allowTTL; errors are not kept.
func CachedAuthorizer(next Authorizer, allowTTL, denyTTL time.Duration, now func() time.Time) Authorizer {
	type answer struct {
		allowed bool
		reason  string
		until   time.Time
	}
	var mu sync.Mutex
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
		allowed, reason, err := next(ctx, c, tenant)
		if err != nil {
			return false, "", err
		}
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

// authKey is one string for everything the answer depends on. Values are
// joined by NUL, which no header value carries.
func authKey(c Caller, tenant string) string {
	groups := slices.Clone(c.Groups)
	slices.Sort(groups)
	keys := make([]string, 0, len(c.Extra))
	for k := range c.Extra {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, s := range []string{tenant, c.User} {
		b.WriteString(s)
		b.WriteByte(0)
	}
	b.WriteString(strings.Join(groups, "\x00"))
	for _, k := range keys {
		b.WriteString("\x01" + k + "\x00")
		v := slices.Clone(c.Extra[k])
		slices.Sort(v)
		b.WriteString(strings.Join(v, "\x00"))
	}
	return b.String()
}
