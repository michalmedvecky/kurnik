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

// MinPackages are the oldest Proxmox packages kurnik's delegated platform
// role works with (decision 0030): libpve-access-control 9.2.3 lets
// SDN.Allocate set ACLs on a vnet, and is newer than 9.2.1, from which a
// token without privilege separation for another user needs
// Permissions.Modify. pve-manager 9.2.34 (vnets as pool members) is not
// needed while kurnik grants vnets directly.
var MinPackages = map[string]string{
	"libpve-access-control": "9.2.3",
}

// PackageVersions returns the version of each Proxmox package installed on
// node. Proxmox reports the installed version as OldVersion; Version is the
// one apt would install, and packages that are only available have no
// OldVersion. It needs Sys.Audit on /nodes/<node>.
func (c *Client) PackageVersions(ctx context.Context, node string) (map[string]string, error) {
	var pkgs []struct {
		Package   string `json:"Package"`
		Installed string `json:"OldVersion"`
	}
	if err := c.Get(ctx, "/nodes/"+url.PathEscape(node)+"/apt/versions", nil, &pkgs); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		if p.Package != "" && p.Installed != "" {
			out[p.Package] = p.Installed
		}
	}
	return out, nil
}

// TooOld lists, for each node, the packages of MinPackages that are older
// than required or missing, as "node: package version (needs min)", sorted.
func TooOld(byNode map[string]map[string]string) []string {
	var out []string
	for node, pkgs := range byNode {
		for name, min := range MinPackages {
			have, ok := pkgs[name]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("%s: %s missing (needs %s)", node, name, min))
			case CompareVersions(have, min) < 0:
				out = append(out, fmt.Sprintf("%s: %s %s (needs %s)", node, name, have, min))
			}
		}
	}
	slices.Sort(out)
	return out
}

// CompareVersions compares two Debian-style versions of the form
// a.b.c[-rev|~rev|+rev] by their numeric parts, -1, 0 or 1. A missing part
// counts as 0; a non-numeric part ends the comparison there. A pre-release
// (a.b.c~rc1) counts as a.b.c, unlike Debian; Proxmox's repositories ship
// none.
func CompareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func versionParts(v string) []int {
	if i := strings.IndexAny(v, "-~+"); i >= 0 {
		v = v[:i]
	}
	var out []int
	for s := range strings.SplitSeq(v, ".") {
		n, err := strconv.Atoi(s)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}
