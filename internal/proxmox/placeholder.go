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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// A placeholder is a stopped VM without disks or network on a cluster's
// controller VMID, in the tenant's pool (decision 0030, point 2). The CSI
// controller names a cluster's volumes after that VMID, so the placeholder
// is their owner on Proxmox: the CSI token reaches them through its pool
// grant, the VMID cannot be taken by anyone else, and the operator deletes
// a released volume through the placeholder's configuration, which needs
// VM.Config.Disk on it instead of Datastore.Allocate on the whole storage
// (spike S9, T7).

// TagPlaceholder marks a placeholder VM, besides the installation's tag.
const TagPlaceholder = "kurnik-volumes"

// Placeholder names one placeholder VM.
type Placeholder struct {
	VMID int
	Name string // kurnik-<ID>-<tenant>-<cluster>-volumes, at most 63 characters
	Pool string // the tenant's pool
	Tag  string // the installation's tag, kurnik-<ID>
}

// PlaceholderName is the name of a cluster's placeholder VM. Proxmox
// allows 63 characters in a VM name (a DNS name); a long one keeps its
// start and gets a hash, so two clusters never share a name.
func PlaceholderName(prefix, tenant, cluster string) string {
	n := prefix + tenant + "-" + cluster + "-volumes"
	if len(n) <= 63 {
		return n
	}
	return n[:54] + "-" + shortHash(n)
}

// ErrForeignVM is returned when a VMID meant for a placeholder holds a VM
// that is not that placeholder.
var ErrForeignVM = errors.New("the VMID holds a VM that is not kurnik's placeholder")

// IsPlaceholder tells whether v is a placeholder of the installation tag.
func IsPlaceholder(v VMResource, tag string) bool {
	return slices.Contains(v.Tags, TagPlaceholder) && slices.Contains(v.Tags, tag)
}

// findVM returns the VM of vmid, or nil.
func (c *Client) findVM(ctx context.Context, vmid int) (*VMResource, error) {
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, err
	}
	for i := range res.VMs {
		if res.VMs[i].VMID == vmid {
			return &res.VMs[i], nil
		}
	}
	return nil, nil
}

// EnsurePlaceholder creates the placeholder on node unless it exists. A VM
// on its VMID that is not this placeholder is ErrForeignVM: kurnik never
// takes over a VM it did not make.
func (c *Client) EnsurePlaceholder(ctx context.Context, node string, p Placeholder) error {
	vm, err := c.findVM(ctx, p.VMID)
	if err != nil {
		return err
	}
	if vm != nil {
		if vm.Name != p.Name || vm.Pool != p.Pool || !IsPlaceholder(*vm, p.Tag) {
			return fmt.Errorf("%w: VM %d on %s is %q in pool %q", ErrForeignVM, p.VMID, vm.Node, vm.Name, vm.Pool)
		}
		return nil
	}
	params := url.Values{
		"vmid": {strconv.Itoa(p.VMID)}, "name": {p.Name}, "pool": {p.Pool},
		"tags": {p.Tag + ";" + TagPlaceholder}, "memory": {"16"}, "cores": {"1"}, "onboot": {"0"},
		"description": {"kurnik: owner of the volumes of a cluster. Never started; kurnik deletes it with the cluster."},
	}
	var upid string
	if err := c.Post(ctx, "/nodes/"+url.PathEscape(node)+"/qemu", params, &upid); err != nil {
		return fmt.Errorf("creating placeholder VM %d: %w", p.VMID, err)
	}
	if upid != "" {
		if err := c.WaitTask(ctx, upid); err != nil {
			return fmt.Errorf("creating placeholder VM %d: %w", p.VMID, err)
		}
	}
	return nil
}

// placeholderOn returns the node of the placeholder of vmid, moving it
// first to node when that is given and differs: a volume on a node-local
// storage is reachable only from its own node.
func (c *Client) placeholderOn(ctx context.Context, vmid int, tag, node string) (string, error) {
	vm, err := c.findVM(ctx, vmid)
	if err != nil {
		return "", err
	}
	if vm == nil || !IsPlaceholder(*vm, tag) {
		return "", fmt.Errorf("no placeholder VM on VMID %d", vmid)
	}
	if node == "" || vm.Node == node {
		return vm.Node, nil
	}
	var upid string
	if err := c.Post(ctx, "/nodes/"+url.PathEscape(vm.Node)+"/qemu/"+strconv.Itoa(vmid)+"/migrate",
		url.Values{"target": {node}}, &upid); err != nil {
		return "", fmt.Errorf("moving placeholder VM %d to %s: %w", vmid, node, err)
	}
	if upid != "" {
		if err := c.WaitTask(ctx, upid); err != nil {
			return "", fmt.Errorf("moving placeholder VM %d to %s: %w", vmid, node, err)
		}
	}
	return node, nil
}

// DeleteThroughPlaceholder deletes volume volid ("storage:vm-<vmid>-...")
// by adding it to the placeholder of vmid as an unused disk and removing
// that disk, which Proxmox does by freeing the volume. node is the volume's
// node for a node-local storage, empty for a shared one. A volume that is
// gone already is no error.
func (c *Client) DeleteThroughPlaceholder(ctx context.Context, vmid int, tag, node, volid string) error {
	_, name, ok := strings.Cut(volid, ":")
	if !ok || !strings.HasPrefix(name, fmt.Sprintf("vm-%d-", vmid)) {
		return fmt.Errorf("volume %q is not owned by VMID %d", volid, vmid)
	}
	at, err := c.placeholderOn(ctx, vmid, tag, node)
	if err != nil {
		return err
	}
	cfgPath := "/nodes/" + url.PathEscape(at) + "/qemu/" + strconv.Itoa(vmid) + "/config"
	var cfg map[string]any
	if err := c.Get(ctx, cfgPath, nil, &cfg); err != nil {
		return err
	}
	key := ""
	for k, v := range cfg {
		// Already there from an earlier pass that stopped half way.
		if s, _ := v.(string); strings.HasPrefix(k, "unused") && s == volid {
			key = k
		}
	}
	if key == "" {
		for i := 0; key == ""; i++ {
			if _, used := cfg["unused"+strconv.Itoa(i)]; !used {
				key = "unused" + strconv.Itoa(i)
			}
		}
		if err := c.Put(ctx, cfgPath, url.Values{key: {volid}}, nil); err != nil {
			if IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("adding %s to placeholder VM %d: %w", volid, vmid, err)
		}
	}
	if err := c.Put(ctx, cfgPath, url.Values{"delete": {key}}, nil); err != nil {
		return fmt.Errorf("deleting %s through placeholder VM %d: %w", volid, vmid, err)
	}
	return nil
}

// OwnedVolumes lists the volumes of owner VMID vmid on the given storages,
// as seen from node.
func (c *Client) OwnedVolumes(ctx context.Context, node string, storages []string, vmid int) ([]string, error) {
	var out []string
	prefix := fmt.Sprintf("vm-%d-", vmid)
	for _, s := range storages {
		var content []struct {
			VolID string `json:"volid"`
			VMID  int    `json:"vmid"`
		}
		q := url.Values{"vmid": {strconv.Itoa(vmid)}}
		if err := c.Get(ctx, "/nodes/"+url.PathEscape(node)+"/storage/"+url.PathEscape(s)+"/content", q, &content); err != nil {
			if IsNotFound(err) {
				continue
			}
			return out, err
		}
		for _, v := range content {
			_, name, _ := strings.Cut(v.VolID, ":")
			if v.VMID == vmid && strings.HasPrefix(name, prefix) {
				out = append(out, v.VolID)
			}
		}
	}
	return out, nil
}

// DeletePlaceholder deletes the placeholder of vmid, after its volumes on
// the given shared storages, and with every other volume Proxmox finds for
// it on its node. A missing placeholder is no error; a VM on vmid that is
// not a placeholder is ErrForeignVM.
func (c *Client) DeletePlaceholder(ctx context.Context, vmid int, tag string, storages []string) ([]string, error) {
	vm, err := c.findVM(ctx, vmid)
	if err != nil || vm == nil {
		return nil, err
	}
	if !IsPlaceholder(*vm, tag) {
		return nil, fmt.Errorf("%w: VM %d is %q", ErrForeignVM, vmid, vm.Name)
	}
	vols, err := c.OwnedVolumes(ctx, vm.Node, storages, vmid)
	if err != nil {
		return nil, err
	}
	var deleted []string
	for _, v := range vols {
		if err := c.DeleteThroughPlaceholder(ctx, vmid, tag, "", v); err != nil {
			return deleted, err
		}
		deleted = append(deleted, v)
	}
	var upid string
	if err := c.Delete(ctx, "/nodes/"+url.PathEscape(vm.Node)+"/qemu/"+strconv.Itoa(vmid),
		url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}}, &upid); err != nil {
		if IsNotFound(err) {
			return deleted, nil
		}
		return deleted, fmt.Errorf("deleting placeholder VM %d: %w", vmid, err)
	}
	if upid != "" {
		if err := c.WaitTask(ctx, upid); err != nil {
			return deleted, fmt.Errorf("deleting placeholder VM %d: %w", vmid, err)
		}
	}
	return deleted, nil
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}
