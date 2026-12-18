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

package controller

import (
	"fmt"
	"net/netip"
	"strings"

	"go4.org/netipx"
)

// nodePrefixes are the addresses a node of the cluster may have, as CIDR
// prefixes: the tenant's node pool (ranges a-b, prefixes or single
// addresses, as InClusterIPPool takes them) without the given addresses,
// which are the cluster's API endpoint and LoadBalancer addresses. The
// kubelet serving certificate approver signs only these, so no node can
// get a certificate the cluster's clients would take for the API server's.
func nodePrefixes(pool []string, exclude ...string) ([]string, error) {
	var b netipx.IPSetBuilder
	for _, a := range pool {
		a = strings.TrimSpace(a)
		switch {
		case strings.Contains(a, "-"):
			r, err := netipx.ParseIPRange(a)
			if err != nil {
				return nil, fmt.Errorf("node address range %q: %w", a, err)
			}
			b.AddRange(r)
		case strings.Contains(a, "/"):
			p, err := netip.ParsePrefix(a)
			if err != nil {
				return nil, fmt.Errorf("node address prefix %q: %w", a, err)
			}
			b.AddPrefix(p.Masked())
		default:
			ip, err := netip.ParseAddr(a)
			if err != nil {
				return nil, fmt.Errorf("node address %q: %w", a, err)
			}
			b.Add(ip)
		}
	}
	for _, a := range exclude {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			// Not removing it would leave the address approvable.
			return nil, fmt.Errorf("address %q to leave out: %w", a, err)
		}
		b.Remove(ip)
	}
	set, err := b.IPSet()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range set.Prefixes() {
		out = append(out, p.String())
	}
	return out, nil
}
