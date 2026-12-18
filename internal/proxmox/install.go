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
	"fmt"
	"net/url"
)

// What `kurnik init` makes on Proxmox for an installation (decision 0030,
// points 1, 5 and 6): the installation's roles, one group per tenant
// component, and the parent pool. It runs with the administrator
// credential given to `kurnik init`; the operator later only reads these.

// ComponentGroup is the group of every tenant's user of one component,
// kurnik-<ID>-capmox, -csi or -ccm, which carries the grants that are the
// same for every tenant (decision 0030, point 6).
func ComponentGroup(prefix, component string) string { return prefix + component }

// ensureGroup makes a component's group unless it exists.
func (c *Client) ensureGroup(ctx context.Context, prefix, comp string) error {
	g := ComponentGroup(prefix, comp)
	if err := c.ensure(ctx, "/access/groups/"+g, "/access/groups", url.Values{
		paramGroupID: {g}, paramComment: {"kurnik: every tenant's " + comp + " user"},
	}); err != nil {
		return fmt.Errorf("group %s: %w", g, err)
	}
	return nil
}

// EnsureInstallation makes the installation's roles, component groups and
// parent pool, and corrects a role whose privileges differ. Running it
// again changes nothing.
func (c *Client) EnsureInstallation(ctx context.Context, prefix string) error {
	if prefix == "" {
		return fmt.Errorf("no installation prefix")
	}
	if err := c.ensureRoles(ctx, prefix); err != nil {
		return fmt.Errorf("installation roles: %w", err)
	}
	for _, comp := range Components {
		if err := c.ensureGroup(ctx, prefix, comp); err != nil {
			return err
		}
	}
	parent := ParentPool(prefix)
	if err := c.ensurePool(ctx, parent, "kurnik installation "+parent); err != nil {
		return fmt.Errorf("parent pool %s: %w", parent, err)
	}
	return nil
}
