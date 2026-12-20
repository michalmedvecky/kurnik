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

// Command foreignfw puts a hand-made VM behind the firewall kurnik writes for
// a tenant's node VMs (proxmox.EnsureVMFirewall), so the CI's "other
// tenant" service is isolated exactly as a kurnik node is. Used by
// test/nested/foreign.sh only.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

func main() {
	url := flag.String("url", "https://192.0.2.10:8006", "Proxmox API")
	tokenFile := flag.String("token-file", "", "file with user@realm!name=secret")
	prefix := flag.String("prefix", "", "the installation's prefix, kurnik-<ID>-")
	node := flag.String("node", "pve", "Proxmox node of the VM")
	vmid := flag.Int("vmid", 0, "the VM")
	bridge := flag.String("bridge", "", "the tenant's vnet")
	own := flag.String("own", "", "the tenant's subnets, comma-separated")
	tenants := flag.String("tenants", "", "every tenant subnet, comma-separated")
	hosts := flag.String("hosts", "", "the Proxmox hosts' addresses, comma-separated")
	flag.Parse()
	if err := run(*url, *tokenFile, *prefix, *node, *vmid, *bridge, *own, *tenants, *hosts); err != nil {
		fmt.Fprintln(os.Stderr, "foreignfw:", err)
		os.Exit(1)
	}
}

func run(url, tokenFile, prefix, node string, vmid int, bridge, own, tenants, hosts string) error {
	b, err := os.ReadFile(tokenFile)
	if err != nil {
		return err
	}
	id, secret, ok := strings.Cut(strings.TrimSpace(string(b)), "=")
	if !ok {
		return fmt.Errorf("%s: want user@realm!name=secret", tokenFile)
	}
	guard := &proxmox.Guard{Prefix: prefix, VMIDMin: vmid, VMIDMax: vmid}
	c, err := proxmox.NewClient(url, id, secret, nil, true, guard)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	split := func(s string) []string { return strings.Split(s, ",") }
	v := proxmox.VMFirewall{Prefix: prefix, Node: node, VMID: vmid, Own: split(own), Tenants: split(tenants),
		Hosts: split(hosts), Sources: split(own), NICs: []proxmox.NIC{{Name: "net0", Bridge: bridge}}}
	changed, _, err := c.EnsureVMFirewall(ctx, v)
	if err != nil {
		return err
	}
	fmt.Printf("VM %d firewall written: %s\n", vmid, strings.Join(changed, ", "))
	return nil
}
