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
	"errors"
	"testing"
	"time"
)

func TestCachedAuthorizer(t *testing.T) {
	ctx := context.Background()
	clock := time.Unix(1_800_000_000, 0)
	calls := 0
	allow := map[string]bool{"alice": true}
	fail := false
	next := func(_ context.Context, c Caller, _ string) (bool, string, error) {
		calls++
		if fail {
			return false, "", errors.New("down")
		}
		return allow[c.User], "", nil
	}
	a := CachedAuthorizer(next, 10*time.Second, 5*time.Second, func() time.Time { return clock })
	alice := Caller{User: "alice", Groups: []string{"b", "a"}, Extra: map[string][]string{"k": {"1"}}}

	ask := func(c Caller, tenant string, want bool, wantCalls int) {
		t.Helper()
		got, _, err := a(ctx, c, tenant)
		if err != nil || got != want || calls != wantCalls {
			t.Fatalf("%s on %s: allowed %v err %v after %d calls, want %v after %d", c.User, tenant, got, err, calls, want, wantCalls)
		}
	}
	ask(alice, "team-a", true, 1)
	ask(Caller{User: "alice", Groups: []string{"a", "b"}, Extra: map[string][]string{"k": {"1"}}}, "team-a", true, 1)
	// Anything else of the caller or another tenant is another question.
	ask(Caller{User: "alice", Groups: []string{"a"}, Extra: map[string][]string{"k": {"1"}}}, "team-a", true, 2)
	ask(Caller{User: "alice", Groups: []string{"a", "b"}, Extra: map[string][]string{"k": {"2"}}}, "team-a", true, 3)
	ask(alice, "team-b", true, 4)
	ask(Caller{User: "bob"}, "team-a", false, 5)
	ask(Caller{User: "bob"}, "team-a", false, 5)

	// A grant taken away counts once the answer expires.
	allow["alice"] = false
	clock = clock.Add(9 * time.Second)
	ask(alice, "team-a", true, 5)
	clock = clock.Add(2 * time.Second)
	ask(alice, "team-a", false, 6)
	// A refusal is kept for its own, shorter time.
	allow["bob"] = true
	clock = clock.Add(6 * time.Second)
	ask(Caller{User: "bob"}, "team-a", true, 7)

	// Errors are not kept.
	fail = true
	if _, _, err := a(ctx, Caller{User: "carol"}, "team-a"); err == nil {
		t.Fatal("error not passed on")
	}
	fail = false
	ask(Caller{User: "carol"}, "team-a", false, 9)
}
