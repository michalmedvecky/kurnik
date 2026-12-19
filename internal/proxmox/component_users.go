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
	"crypto/rand"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// One Proxmox user per tenant component (decision 0030, point 6). A tenant
// made after decision 0030 (ComponentUsers) has, for each token of a
// component, a user kurnik-<ID>-<tenant>_<name>@pve, name being
// TokenName(component, n), with one token of the same name and without
// privilege separation, so the token has exactly its user's rights. The
// user is in the component's group (ComponentGroup). kurnik makes the user
// with a random password, signs in as it to have it create its own token,
// and forgets the password. A new token (rotation, a lost Secret) is a new
// user; the old one is deleted with its token and grants.

// ComponentUser is the user that holds the token name of a component. The
// "_" cannot be in a Kubernetes name, so no tenant's user, of either
// scheme, can have the name of another tenant's component user (with "-",
// tenant a's csi user would be tenant a-csi's one user).
func (p TenantPlan) ComponentUser(name string) string { return p.componentUserPrefix() + name + "@pve" }

func (p TenantPlan) componentUserPrefix() string { return p.Prefix + p.Tenant + "_" }

// legacyComment marks a tenant's one user (tenants made before decision
// 0030).
func (p TenantPlan) legacyComment() string {
	return "kurnik " + ParentPool(p.Prefix) + " tenant " + p.Tenant
}

// TokenID is the full ID of the tenant's token name.
func (p TenantPlan) TokenID(name string) string {
	if p.ComponentUsers {
		return p.ComponentUser(name) + "!" + name
	}
	return p.User() + "!" + name
}

// userComment marks a component user as this tenant's: a user named like
// one but without it (made by a person) is never taken for one.
func (p TenantPlan) userComment(comp string) string {
	return "kurnik " + ParentPool(p.Prefix) + " tenant " + p.Tenant + ": " + comp
}

// userGroups are the groups of a component's users: the component's
// group and, for CAPMOX and CSI, the group of each storage the tenant was
// given (StorageGroup), sorted.
func (p TenantPlan) userGroups(comp string) []string {
	groups := []string{ComponentGroup(p.Prefix, comp)}
	if comp == ComponentCAPMOX || comp == ComponentCSI {
		for _, s := range p.Storage {
			groups = append(groups, StorageGroup(p.Prefix, s))
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

// syncGroups puts a component user into exactly its groups, as when the
// tenant's storages changed.
func (c *Client) syncGroups(ctx context.Context, p TenantPlan, comp, name string) error {
	user := p.ComponentUser(name)
	var u struct {
		Groups []string `json:"groups"`
	}
	if err := c.Get(ctx, "/access/users/"+user, nil, &u); err != nil {
		return err
	}
	have := slices.Clone(u.Groups)
	slices.Sort(have)
	want := p.userGroups(comp)
	if slices.Equal(have, want) {
		return nil
	}
	if err := c.Put(ctx, "/access/users/"+user, url.Values{paramGroups: {strings.Join(want, ",")}}, nil); err != nil {
		return fmt.Errorf("putting user %s into groups %v: %w", user, want, err)
	}
	return nil
}

// componentOf returns the component whose token is called name, or "".
func componentOf(name string) string {
	for _, comp := range Components {
		if _, ok := tokenNumber(comp, name); ok {
			return comp
		}
	}
	return ""
}

// componentUsers lists the tenant's component users on Proxmox by token
// name, checked by their comment.
func (c *Client) componentUsers(ctx context.Context, p TenantPlan) ([]string, error) {
	var users []struct {
		UserID  string `json:"userid"`
		Comment string `json:"comment"`
	}
	if err := c.Get(ctx, "/access/users", nil, &users); err != nil {
		return nil, err
	}
	pre := p.componentUserPrefix()
	var names []string
	for _, u := range users {
		rest, ok := strings.CutPrefix(u.UserID, pre)
		if !ok {
			continue
		}
		name, ok := strings.CutSuffix(rest, "@pve")
		if comp := componentOf(name); ok && comp != "" && u.Comment == p.userComment(comp) {
			names = append(names, name)
		}
	}
	return names, nil
}

// ensureComponentTokens is ensureTokens for a tenant with component users.
func (c *Client) ensureComponentTokens(ctx context.Context, p TenantPlan, want map[string]TokenWant) (map[string][]string, map[string]Token, error) {
	for _, comp := range Components {
		// Made by kurnik init; made here too for an installation whose
		// init predates the groups.
		if err := c.ensureGroup(ctx, p.Prefix, comp); err != nil {
			return nil, nil, fmt.Errorf("%w; kurnik init makes it: run it again", err)
		}
	}
	// The groups' grants give the users what every tenant's users hold;
	// the platform cannot set them (they need Permissions.Modify).
	missing, err := c.missingGroupGrants(ctx, p.Prefix, p.Storage)
	if err != nil {
		return nil, nil, err
	}
	if len(missing) > 0 {
		list := make([]string, 0, len(missing))
		for _, g := range missing {
			list = append(list, g.String())
		}
		return nil, nil, fmt.Errorf("the installation's groups lack %s: run kurnik init again with the environment's "+
			"storages, or create the group and grant it in Datacenter, Permissions (propagate as kurnik init does)",
			strings.Join(list, "; "))
	}
	existing, err := c.componentUsers(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	live := map[string][]string{}
	created := map[string]Token{}
	for _, comp := range Components {
		keep, del, create := tokenPlan(comp, existing, want[comp])
		for _, name := range del {
			// Deleting the user deletes its token and its grants.
			if err := c.deleteIfExists(ctx, "/access/users/"+p.ComponentUser(name)); err != nil {
				return live, created, err
			}
		}
		for _, name := range keep {
			if err := c.syncGroups(ctx, p, comp, name); err != nil {
				return live, created, err
			}
		}
		live[comp] = keep
		if create == "" {
			continue
		}
		tok, err := c.createComponentToken(ctx, p, comp, create)
		if err != nil {
			return live, created, err
		}
		created[comp] = tok
		live[comp] = append([]string{create}, keep...)
	}
	return live, created, nil
}

// createComponentToken makes the user of token name and has it create
// that token. A user left without its token, by a failure between the two
// steps, is no one's: the next call deletes it and uses the next name.
func (c *Client) createComponentToken(ctx context.Context, p TenantPlan, comp, name string) (Token, error) {
	user := p.ComponentUser(name)
	if len(user) > 64 {
		return Token{}, fmt.Errorf("user %s is longer than the 64 characters Proxmox allows; "+
			"choose a tenant name of at most %d characters", user, len(p.Tenant)-(len(user)-64))
	}
	password := rand.Text() // 26 characters of base32, 130 bits
	if err := c.Post(ctx, "/access/users", url.Values{
		paramUserID: {user}, "password": {password}, paramGroups: {strings.Join(p.userGroups(comp), ",")},
		paramComment: {p.userComment(comp)},
	}, nil); err != nil {
		if isAlreadyExists(err) {
			return Token{}, fmt.Errorf("creating user %s: %w; kurnik did not make it for tenant %s (its comment "+
				"is not %q), so it does not touch it: find out whose it is from its comment", user, err, p.Tenant,
				p.userComment(comp))
		}
		return Token{}, fmt.Errorf("creating user %s: %w", user, err)
	}
	as, err := c.SignIn(ctx, user, password)
	if err != nil {
		return Token{}, err
	}
	var tok struct {
		FullTokenID string `json:"full-tokenid"`
		Value       string `json:"value"`
	}
	if err := as.Post(ctx, "/access/users/"+user+"/token/"+name, url.Values{
		paramPrivsep: {"0"}, paramComment: {p.userComment(comp)},
	}, &tok); err != nil {
		return Token{}, fmt.Errorf("user %s creating its token: %w", user, err)
	}
	return Token{ID: tok.FullTokenID, Name: name, Secret: tok.Value}, nil
}
