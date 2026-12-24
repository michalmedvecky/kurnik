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
	"strings"
)

// ApplianceTag marks the VM that runs the kurnik appliance (proposal 0002).
const ApplianceTag = "kurnik-appliance"

// typeQemu is the resource type of a QEMU VM in /cluster/resources.
const typeQemu = "qemu"

// VMRef names one VM of the cluster.
type VMRef struct {
	Node string
	VMID int
}

// FindVMBySMBIOS returns the QEMU VM whose smbios1 UUID is uuid: inside a
// VM, /sys/class/dmi/id/product_uuid shows that UUID, so the appliance finds
// its own VM by it. ok is false when no VM has it.
func (c *Client) FindVMBySMBIOS(ctx context.Context, uuid string) (VMRef, bool, error) {
	uuid = strings.ToLower(strings.TrimSpace(uuid))
	if uuid == "" {
		return VMRef{}, false, nil
	}
	var vms []struct {
		Node string `json:"node"`
		VMID int    `json:"vmid"`
		Type string `json:"type"`
	}
	if err := c.Get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &vms); err != nil {
		return VMRef{}, false, err
	}
	for _, vm := range vms {
		if vm.Type != typeQemu {
			continue
		}
		var cfg struct {
			SMBIOS string `json:"smbios1"`
		}
		if err := c.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", vm.Node, vm.VMID), nil, &cfg); err != nil {
			continue // a VM that cannot be read is not ours to find
		}
		for kv := range strings.SplitSeq(cfg.SMBIOS, ",") {
			if k, v, _ := strings.Cut(kv, "="); k == "uuid" && strings.ToLower(v) == uuid {
				return VMRef{Node: vm.Node, VMID: vm.VMID}, true, nil
			}
		}
	}
	return VMRef{}, false, nil
}

// MarkAppliance adds ApplianceTag to the VM's tags and the line note to
// its notes, keeping what is there; a second run changes nothing. The
// client's guard must have ApplianceVMID set to vm.VMID.
func (c *Client) MarkAppliance(ctx context.Context, vm VMRef, note string) error {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", vm.Node, vm.VMID)
	var cfg struct {
		Tags        string `json:"tags"`
		Description string `json:"description"`
	}
	if err := c.Get(ctx, path, nil, &cfg); err != nil {
		return err
	}
	params := url.Values{}
	tags := strings.FieldsFunc(cfg.Tags, func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
	if !slices.Contains(tags, ApplianceTag) {
		params.Set(paramTags, strings.Join(append(tags, ApplianceTag), ";"))
	}
	if note != "" && !strings.Contains(cfg.Description, note) {
		d := strings.TrimRight(cfg.Description, "\n")
		if d != "" {
			d += "\n\n"
		}
		params.Set(paramDescription, d+note)
	}
	if len(params) == 0 {
		return nil
	}
	return c.Put(ctx, path, params, nil)
}
