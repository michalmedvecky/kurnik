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

package proxmox

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Token is a new token secret; Proxmox shows it only once.
type Token struct {
	ID     string // user@pve!name
	Name   string // the part after "!"
	Secret string
}

// TokenWant is what the caller holds of one component's tokens.
type TokenWant struct {
	// Current names the token whose secret the caller holds; empty when it
	// holds none.
	Current string
	// Previous names an older token that consumers may still use during a
	// rotation. It is kept while named here and deleted once it is not.
	Previous string
	// Rotate asks for a new token although Current is valid. Current is
	// kept: the caller names it as Previous until every consumer has moved.
	Rotate bool
}

// TokenName is the n-th token of a component: "capmox", "capmox-2",
// "capmox-3" and so on. Proxmox token names are unique per user, so a
// rotation needs a new name while the old token still lives (conventions,
// section 4).
func TokenName(comp string, n int) string {
	if n <= 1 {
		return comp
	}
	return comp + "-" + strconv.Itoa(n)
}

// tokenNumber is the inverse of TokenName; ok is false for a name that is
// not one of comp's tokens.
func tokenNumber(comp, name string) (n int, ok bool) {
	if name == comp {
		return 1, true
	}
	rest, found := strings.CutPrefix(name, comp+"-")
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 2 || strconv.Itoa(n) != rest {
		return 0, false
	}
	return n, true
}

// tokenPlan decides, for one component, which existing tokens stay, which
// are deleted, and the name of a token to create ("" for none).
func tokenPlan(comp string, existing []string, w TokenWant) (keep, del []string, create string) {
	mine := map[string]bool{}
	highest := 0
	for _, name := range existing {
		if n, ok := tokenNumber(comp, name); ok {
			mine[name] = true
			highest = max(highest, n)
		}
	}
	if w.Current != "" && mine[w.Current] {
		keep = append(keep, w.Current)
	}
	if w.Previous != "" && w.Previous != w.Current && mine[w.Previous] {
		keep = append(keep, w.Previous)
	}
	if w.Current == "" || !mine[w.Current] || w.Rotate {
		// Higher than any name that existed, deleted ones included, so a
		// new token never takes the name of one deleted in the same call.
		create = TokenName(comp, highest+1)
	}
	cur, _ := tokenNumber(comp, w.Current)
	for _, name := range existing {
		if !mine[name] || slices.Contains(keep, name) {
			continue
		}
		// The newest token, newer than the one the caller holds, while a
		// new one is made: the caller may have read an old copy of its
		// Secret, so that token may be in use. It stays for now; once the
		// caller holds a newer token it is an orphan and goes. Only the
		// newest: older ones in between were never in use, and keeping
		// them would pile tokens up while a step keeps failing.
		if n, _ := tokenNumber(comp, name); create != "" && w.Current != "" && mine[w.Current] && n > cur && n == highest {
			keep = append(keep, name)
			continue
		}
		// A token nobody holds a secret of: a lost Secret, a rotation that
		// stopped between creating the token and writing its Secret, or a
		// previous token whose consumers have all moved.
		del = append(del, name)
	}
	return keep, del, create
}

// ensureTokens creates, keeps and deletes each component's tokens as want
// asks, and returns the names that exist afterwards, the current one first.
// On an error it returns what it did so far, new secrets included.
func (c *Client) ensureTokens(ctx context.Context, p TenantPlan, comment string, want map[string]TokenWant) (map[string][]string, map[string]Token, error) {
	var list []struct {
		TokenID string `json:"tokenid"`
	}
	if err := c.Get(ctx, "/access/users/"+p.User()+"/token", nil, &list); err != nil {
		return nil, nil, err
	}
	existing := make([]string, 0, len(list))
	for _, t := range list {
		existing = append(existing, t.TokenID)
	}
	live := map[string][]string{}
	created := map[string]Token{}
	for _, comp := range Components {
		keep, del, create := tokenPlan(comp, existing, want[comp])
		for _, name := range del {
			if err := c.deleteIfExists(ctx, "/access/users/"+p.User()+"/token/"+name); err != nil {
				return live, created, err
			}
		}
		if create != "" {
			var tok struct {
				FullTokenID string `json:"full-tokenid"`
				Value       string `json:"value"`
			}
			params := url.Values{paramPrivsep: {"1"}, paramComment: {comment + ": " + comp}}
			if err := c.Post(ctx, "/access/users/"+p.User()+"/token/"+create, params, &tok); err != nil {
				return live, created, err
			}
			created[comp] = Token{ID: tok.FullTokenID, Name: create, Secret: tok.Value}
			live[comp] = append([]string{create}, keep...)
		} else {
			live[comp] = keep
		}
	}
	return live, created, nil
}
