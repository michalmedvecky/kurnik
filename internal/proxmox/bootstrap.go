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
	"slices"
	"strconv"
	"strings"
)

// Bootstrap storages made at install (decision 0030, point 7). Creating a
// storage needs Datastore.Allocate on /storage, which can change or remove
// every storage entry of the cluster, so the platform gets none: kurnik
// init makes kurnik-<ID>-bs-1 ... -bs-<n>, and the operator gives each new
// tenant a free one, empties it when the tenant goes, and reports when none
// is free.

// DefaultBootstrapStorages is how many bootstrap storages kurnik init makes.
const DefaultBootstrapStorages = 16

// SharedBootstrapStorage is the installation's bootstrap storage number n.
func SharedBootstrapStorage(prefix string, n int) string { return prefix + "bs-" + strconv.Itoa(n) }

// IsSharedBootstrap tells whether s is one of the installation's bootstrap
// storages made at install.
func IsSharedBootstrap(prefix, s string) bool { return sharedBootstrapNumber(prefix, s) > 0 }

// sharedBootstrapNumber returns n of kurnik-<ID>-bs-<n>, or 0.
func sharedBootstrapNumber(prefix, s string) int {
	rest, ok := strings.CutPrefix(s, prefix+"bs-")
	if !ok || prefix == "" || rest == "" || rest[0] == '0' {
		return 0
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 || strconv.Itoa(n) != rest {
		return 0
	}
	return n
}

// EnsureBootstrapStorages makes the installation's bootstrap storages 1 to
// n: directory storages for ISO images under dir, on nodes (all when
// empty). Existing ones are kept; it never removes any.
func (c *Client) EnsureBootstrapStorages(ctx context.Context, prefix, dir string, nodes []string, n int) error {
	for i := 1; i <= n; i++ {
		name := SharedBootstrapStorage(prefix, i)
		params := url.Values{
			paramStorage: {name}, paramType: {"dir"}, "path": {strings.TrimRight(dir, "/") + "/" + name},
			paramContent: {contentISO}, "mkdir": {"1"}, "create-base-path": {"1"},
		}
		if len(nodes) > 0 {
			params.Set("nodes", strings.Join(nodes, ","))
		}
		if err := c.ensure(ctx, "/storage/"+name, "/storage", params); err != nil {
			return fmt.Errorf("bootstrap storage %s: %w", name, err)
		}
	}
	return nil
}

// SharedBootstrapStorages lists the installation's bootstrap storages that
// the token sees, in order of their number.
func (c *Client) SharedBootstrapStorages(ctx context.Context, prefix string) ([]string, error) {
	var all []struct {
		Storage string `json:"storage"`
	}
	if err := c.Get(ctx, "/storage", nil, &all); err != nil {
		return nil, err
	}
	var out []string
	for _, s := range all {
		if sharedBootstrapNumber(prefix, s.Storage) > 0 {
			out = append(out, s.Storage)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return sharedBootstrapNumber(prefix, a) - sharedBootstrapNumber(prefix, b)
	})
	return out, nil
}

// EmptyBootstrapStorage deletes everything on the tenant's bootstrap
// storage on every node, before it is given to a tenant: a bootstrap ISO
// holds a node's join secret. It fails when a node that holds the storage is
// not online, since what is on that node cannot be read.
func (c *Client) EmptyBootstrapStorage(ctx context.Context, p TenantPlan) error {
	var nodes []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err := c.Get(ctx, pathNodes, nil, &nodes); err != nil {
		return err
	}
	for _, n := range nodes {
		if len(p.Nodes) > 0 && !slices.Contains(p.Nodes, n.Node) {
			continue
		}
		if n.Status != nodeOnline {
			return fmt.Errorf("node %s is %s, so what bootstrap storage %s holds there cannot be checked",
				n.Node, n.Status, p.BootstrapStorage())
		}
	}
	return c.deleteStorageContent(ctx, p)
}
