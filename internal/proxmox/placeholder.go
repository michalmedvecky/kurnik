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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// A placeholder is a stopped VM without disks or network on a cluster's
// controller VMID (decision 0030, point 2). The CSI controller names a
// cluster's volumes after that VMID, so the placeholder is their owner on
// Proxmox: the VMID cannot be taken by anyone else, and the operator deletes
// a released volume through the placeholder's configuration, which needs
// VM.Config.Disk on it instead of Datastore.Allocate on the whole storage
// (spike S9, T7).
//
// Placeholders live in a pool of their own, VolumeOwnerPool, on which no
// tenant token has a grant: the CAPMOX token, PVEVMAdmin on the tenant's
// pool, can neither delete nor reconfigure one. The CSI token reaches its
// cluster's placeholder through its grant on /vms/<controller VMID>, which
// it needs for the volumes anyway, and so may delete its own tenant's
// volumes the same way (decided by the product owner on 2026-12-17).

// TagPlaceholder marks a placeholder VM, besides the installation's tag.
const TagPlaceholder = "kurnik-volumes"

// VolumeOwnerPool is the pool of the installation's placeholder VMs, under
// its parent pool (decision 0030, point 1). A tenant's pool there is named
// after a Kubernetes name, which has no underscore, so no tenant's pool can
// have this name.
func VolumeOwnerPool(prefix string) string { return ParentPool(prefix) + "/" + volumeOwners }

const volumeOwners = "volume_owners"

// legacyVolumeOwnerPool is where placeholders were before parent pools;
// kurnik moves them to VolumeOwnerPool.
func legacyVolumeOwnerPool(tag string) string { return tag + "-" + volumeOwners }

// inPool tells whether pool is the placeholders' pool, now or before.
func (p Placeholder) inPool(pool string) bool {
	return pool == p.Pool || pool == legacyVolumeOwnerPool(p.Tag)
}

// Placeholder names one placeholder VM.
type Placeholder struct {
	VMID int
	Name string // kurnik-<ID>-<tenant>-<cluster>-volumes, at most 63 characters
	Pool string // VolumeOwnerPool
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
	return strings.TrimRight(n[:54], "-.") + "-" + shortHash(n)
}

// ErrForeignVM is returned when a VMID meant for a placeholder holds a VM
// that is not that placeholder.
var ErrForeignVM = errors.New("the VMID holds a VM that is not kurnik's placeholder")

// ErrOrphanVolumes is returned when a new placeholder's VMID already owns
// volumes, left by an earlier cluster: the new cluster would inherit them.
var ErrOrphanVolumes = errors.New("the VMID already owns volumes")

// IsPlaceholder tells whether v is a placeholder of the installation tag.
func IsPlaceholder(v VMResource, tag string) bool {
	return slices.Contains(v.Tags, TagPlaceholder) && slices.Contains(v.Tags, tag)
}

// is tells whether v is this placeholder: name, pool and both tags.
func (p Placeholder) is(v VMResource) bool {
	return v.Name == p.Name && p.inPool(v.Pool) && IsPlaceholder(v, p.Tag)
}

// reOwnedVolume is a volume ID whose owner VMID Proxmox reads from its
// name: storage:vm-<n>-... on block storages, storage:<n>/vm-<n>-... on
// file storages. A linked clone's base-<m>/vm-<n>-... is not one.
var reOwnedVolume = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]*:(?:([1-9][0-9]*)/)?vm-([1-9][0-9]*)-[A-Za-z0-9][A-Za-z0-9._-]*$`)

// VolumeOwner returns the owner VMID of volume ID volid, or false when the
// volume ID is not of an owned volume.
func VolumeOwner(volid string) (int, bool) {
	m := reOwnedVolume.FindStringSubmatch(volid)
	if m == nil || (m[1] != "" && m[1] != m[2]) || strings.Contains(volid, "..") {
		return 0, false
	}
	n, err := strconv.Atoi(m[2])
	return n, err == nil
}

// placeholderLocks holds a mutex per VMID: two deletions through the same
// placeholder must not pick the same unused disk slot.
var placeholderLocks sync.Map

func lockPlaceholder(vmid int) func() {
	m, _ := placeholderLocks.LoadOrStore(vmid, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// vmOf returns the VM of vmid in res, or nil.
func vmOf(res *ClusterResources, vmid int) *VMResource {
	for i := range res.VMs {
		if res.VMs[i].VMID == vmid {
			return &res.VMs[i]
		}
	}
	return nil
}

func online(res *ClusterResources, node string) bool {
	return slices.ContainsFunc(res.Nodes, func(n NodeResource) bool { return n.Name == node && n.Online })
}

// mine checks the VM on the placeholder's VMID. /cluster/resources takes
// the pool and tags from the configuration at once but the name some
// seconds later, so a VM in the placeholders' pool is judged by its own
// configuration. Only the platform can put a VM in that pool.
func (c *Client) mine(ctx context.Context, vm *VMResource, p Placeholder) error {
	if p.is(*vm) {
		return nil
	}
	foreign := fmt.Errorf("%w: VM %d on %s is %q in pool %q", ErrForeignVM, p.VMID, vm.Node, vm.Name, vm.Pool)
	if !p.inPool(vm.Pool) {
		return foreign
	}
	var cfg struct {
		Name string `json:"name"`
		Tags string `json:"tags"`
	}
	if err := c.Get(ctx, configPath(vm.Node, p.VMID), nil, &cfg); err != nil {
		return fmt.Errorf("reading VM %d: %w", p.VMID, err)
	}
	if cfg.Name == p.Name && cfg.Tags == "" {
		// Created, but tagging failed (createPlaceholder): only the
		// platform puts a VM in this pool.
		return c.tagPlaceholder(ctx, vm.Node, p)
	}
	listed := *vm
	listed.Name, listed.Tags = cfg.Name, strings.Split(cfg.Tags, ";")
	if !p.is(listed) {
		return foreign
	}
	return nil
}

// EnsurePlaceholder creates the placeholder, on the first of nodes that is
// online, unless it exists. A VM on its VMID that is not this placeholder
// is ErrForeignVM: kurnik never takes over a VM it did not make. Before it
// creates one, it looks for volumes the VMID owns on storages, the
// environment's: any is ErrOrphanVolumes, unless adopt says the cluster
// had a CSI controller before, so the volumes are its own (a cluster made
// before placeholders existed). Storages on a node that is offline are not
// looked at.
func (c *Client) EnsurePlaceholder(ctx context.Context, nodes, storages []string, p Placeholder, adopt bool) error {
	res, err := c.Resources(ctx)
	if err != nil {
		return err
	}
	if vm := vmOf(res, p.VMID); vm != nil {
		if err := c.mine(ctx, vm, p); err != nil {
			return err
		}
		if vm.Pool == p.Pool {
			return nil
		}
		// The emptied flat pool goes with the last placeholder's move, and
		// with the next cluster deletion if that failed.
		// Made before parent pools: into the placeholders' pool now.
		if err := c.ensurePool(ctx, p.Pool, volumeOwnerComment); err != nil {
			return err
		}
		if err := c.moveToPool(ctx, p.Pool, []int{p.VMID}); err != nil {
			return err
		}
		c.deletePoolIfEmpty(ctx, legacyVolumeOwnerPool(p.Tag))
		return nil
	}
	if adopt {
		return c.createPlaceholder(ctx, res, nodes, p)
	}
	vols, err := c.ownedVolumes(ctx, res, nodes, storages, p.VMID, false)
	if err != nil {
		return err
	}
	if len(vols) > 0 {
		names := make([]string, 0, len(vols))
		for _, v := range vols {
			names = append(names, v.VolID)
		}
		return fmt.Errorf("%w: VMID %d owns %v", ErrOrphanVolumes, p.VMID, names)
	}
	return c.createPlaceholder(ctx, res, nodes, p)
}

const volumeOwnerComment = "kurnik: placeholder VMs, the owners of clusters' volumes. No tenant has a grant here."

func (c *Client) createPlaceholder(ctx context.Context, res *ClusterResources, nodes []string, p Placeholder) error {
	i := slices.IndexFunc(nodes, func(n string) bool { return online(res, n) })
	if i < 0 {
		return fmt.Errorf("no node of %v is online to create placeholder VM %d on", nodes, p.VMID)
	}
	if err := c.ensurePool(ctx, p.Pool, volumeOwnerComment); err != nil {
		return fmt.Errorf("creating pool %s: %w", p.Pool, err)
	}
	params := url.Values{
		"vmid": {strconv.Itoa(p.VMID)}, "name": {p.Name}, "pool": {p.Pool},
		"memory": {"16"}, "cores": {"1"}, "onboot": {"0"},
		"description": {"kurnik: owner of the volumes of a cluster. Never started; kurnik deletes it with the last of them."},
	}
	var upid string
	if err := c.Post(ctx, "/nodes/"+url.PathEscape(nodes[i])+"/qemu", params, &upid); err != nil {
		return fmt.Errorf("creating placeholder VM %d: %w", p.VMID, err)
	}
	if upid != "" {
		if err := c.WaitTask(ctx, upid); err != nil {
			return fmt.Errorf("creating placeholder VM %d: %w", p.VMID, err)
		}
	}
	return c.tagPlaceholder(ctx, nodes[i], p)
}

// tagPlaceholder sets the placeholder's tags. They are not given at
// creation: Proxmox checks a new VM's tags against /vms/<id> only, not
// against the pool the VM goes into, where the narrow platform role is (lab
// run of decision 0030). Once the VM is in the pool, its rights there apply.
func (c *Client) tagPlaceholder(ctx context.Context, node string, p Placeholder) error {
	if err := c.Put(ctx, configPath(node, p.VMID), url.Values{"tags": {p.Tag + ";" + TagPlaceholder}}, nil); err != nil {
		return fmt.Errorf("tagging placeholder VM %d: %w", p.VMID, err)
	}
	return nil
}

func configPath(node string, vmid int) string {
	return "/nodes/" + url.PathEscape(node) + "/qemu/" + strconv.Itoa(vmid) + "/config"
}

// unusedDisks returns the unusedN entries of a VM configuration.
func unusedDisks(cfg map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range cfg {
		if s, ok := v.(string); ok && strings.HasPrefix(k, "unused") {
			out[k] = s
		}
	}
	return out
}

// placeholderOn returns the node of the placeholder of vmid, moving it
// first to node when that is given and differs: a volume on a node-local
// storage is reachable only from its own node. A placeholder that still
// holds an unused disk is not moved, since Proxmox would carry that volume
// along; nor is one on, or to, a node that is offline.
func (c *Client) placeholderOn(ctx context.Context, vmid int, tag, node string) (string, error) {
	res, err := c.Resources(ctx)
	if err != nil {
		return "", err
	}
	vm := vmOf(res, vmid)
	if vm == nil || !IsPlaceholder(*vm, tag) || (vm.Pool != VolumeOwnerPool(tag+"-") && vm.Pool != legacyVolumeOwnerPool(tag)) {
		return "", fmt.Errorf("no placeholder VM on VMID %d in pool %s", vmid, VolumeOwnerPool(tag+"-"))
	}
	if node == "" || vm.Node == node {
		return vm.Node, nil
	}
	for _, n := range []string{vm.Node, node} {
		if !online(res, n) {
			return "", fmt.Errorf("placeholder VM %d cannot move from %s to %s while %s is offline", vmid, vm.Node, node, n)
		}
	}
	var cfg map[string]any
	if err := c.Get(ctx, configPath(vm.Node, vmid), nil, &cfg); err != nil {
		return "", err
	}
	if u := unusedDisks(cfg); len(u) > 0 {
		return "", fmt.Errorf("placeholder VM %d on %s still holds unused disks %v; kurnik moves it to %s once "+
			"their deletion has finished", vmid, vm.Node, u, node)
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

// volumeGone tells whether storage content, listed from node, lacks volid.
// A listing that fails is not gone.
func (c *Client) volumeGone(ctx context.Context, node string, vmid int, volid string) bool {
	storage, _, _ := strings.Cut(volid, ":")
	vols, err := c.ownedOn(ctx, node, storage, vmid)
	return err == nil && !slices.ContainsFunc(vols, func(v listedVolume) bool { return v.VolID == volid })
}

// DeleteThroughPlaceholder deletes volume volid by adding it to the
// placeholder of vmid as an unused disk and removing that disk, which
// Proxmox does by freeing the volume. node is the volume's node for a
// node-local storage, empty for a shared one. A volume that is gone already
// is no error.
func (c *Client) DeleteThroughPlaceholder(ctx context.Context, vmid int, tag, node, volid string) error {
	if owner, ok := VolumeOwner(volid); !ok || owner != vmid {
		return fmt.Errorf("volume %q is not owned by VMID %d", volid, vmid)
	}
	defer lockPlaceholder(vmid)()
	return c.deleteThrough(ctx, vmid, tag, node, volid)
}

func (c *Client) deleteThrough(ctx context.Context, vmid int, tag, node, volid string) error {
	at, err := c.placeholderOn(ctx, vmid, tag, node)
	if err != nil {
		return err
	}
	cfgPath := configPath(at, vmid)
	var cfg map[string]any
	if err := c.Get(ctx, cfgPath, nil, &cfg); err != nil {
		return err
	}
	unused := unusedDisks(cfg)
	key := ""
	for k, v := range unused {
		if v == volid { // there from an earlier pass that stopped half way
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
			if c.volumeGone(ctx, at, vmid, volid) {
				return nil
			}
			return fmt.Errorf("adding %s to placeholder VM %d: %w", volid, vmid, err)
		}
		// Delete only what this pass put there.
		cfg = nil
		if err := c.Get(ctx, cfgPath, nil, &cfg); err != nil {
			return err
		}
		if got, _ := cfg[key].(string); got != volid {
			return fmt.Errorf("placeholder VM %d: %s holds %q, not %s; not deleting it", vmid, key, got, volid)
		}
	}
	if err := c.Put(ctx, cfgPath, url.Values{paramDelete: {key}}, nil); err != nil {
		return fmt.Errorf("deleting %s through placeholder VM %d: %w", volid, vmid, err)
	}
	return nil
}

type listedVolume struct {
	VolID string `json:"volid"`
	VMID  int    `json:"vmid"`
	Size  int64  `json:"size"`
}

// ownedOn lists the volumes of owner VMID vmid on storage, as seen from node.
func (c *Client) ownedOn(ctx context.Context, node, storage string, vmid int) ([]listedVolume, error) {
	var content []listedVolume
	q := url.Values{"vmid": {strconv.Itoa(vmid)}}
	if err := c.Get(ctx, "/nodes/"+url.PathEscape(node)+"/storage/"+url.PathEscape(storage)+"/content", q, &content); err != nil {
		return nil, fmt.Errorf("listing storage %s on node %s: %w", storage, node, err)
	}
	var out []listedVolume
	for _, v := range content {
		if owner, ok := VolumeOwner(v.VolID); ok && owner == vmid && v.VMID == vmid {
			out = append(out, v)
		}
	}
	return out, nil
}

// OwnedVolume is a volume and, on a node-local storage, its node.
type OwnedVolume struct {
	Node  string
	VolID string // storage:disk
	Size  int64  // bytes
}

// ownedVolumes lists the volumes of vmid on the given storages: a shared
// storage from the first of nodes that is online, any other from each of
// nodes it is configured on. When strict, such a node that is offline, or
// a storage no node lists (disabled, say), is an error, so nothing is left
// behind unseen; otherwise they are skipped.
func (c *Client) ownedVolumes(ctx context.Context, res *ClusterResources, nodes, storages []string, vmid int,
	strict bool) ([]OwnedVolume, error) {
	var out []OwnedVolume
	for _, s := range storages {
		if strict && !slices.ContainsFunc(nodes, func(n string) bool { return slices.Contains(res.StorageNodes[s], n) }) {
			return nil, fmt.Errorf("storage %s is on none of the nodes %v, or is disabled", s, nodes)
		}
		if res.Shared[s] {
			i := slices.IndexFunc(nodes, func(n string) bool { return online(res, n) && slices.Contains(res.StorageNodes[s], n) })
			if i < 0 {
				if !strict {
					continue
				}
				return nil, fmt.Errorf("no online node of %v reaches storage %s", nodes, s)
			}
			vols, err := c.ownedOn(ctx, nodes[i], s, vmid)
			if err != nil {
				return nil, err
			}
			for _, v := range vols {
				out = append(out, OwnedVolume{"", v.VolID, v.Size})
			}
			continue
		}
		for _, n := range nodes {
			if !slices.Contains(res.StorageNodes[s], n) {
				continue
			}
			if !online(res, n) {
				if !strict {
					continue
				}
				return nil, fmt.Errorf("node %s, which holds storage %s, is offline", n, s)
			}
			vols, err := c.ownedOn(ctx, n, s, vmid)
			if err != nil {
				return nil, err
			}
			for _, v := range vols {
				out = append(out, OwnedVolume{n, v.VolID, v.Size})
			}
		}
	}
	return out, nil
}

// DeletePlaceholder deletes those volumes of the placeholder's VMID on the
// given storages that remove names, one by one through the placeholder. Two
// volumes of one name on different nodes both stay: nothing tells which of
// them the name means. Then it deletes the placeholder, unless a volume is left that it owns. nodes are
// the environment's nodes. A missing placeholder is made again first if the
// VMID has volumes; a VM on the VMID that is not this placeholder is
// ErrForeignVM. It returns the volumes it deleted and those that stay.
func (c *Client) DeletePlaceholder(ctx context.Context, p Placeholder, nodes, storages []string,
	remove func(volid string) bool) (deleted []string, stay []OwnedVolume, err error) {
	defer lockPlaceholder(p.VMID)()
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, nil, err
	}
	vm := vmOf(res, p.VMID)
	if vm != nil {
		if err := c.mine(ctx, vm, p); err != nil {
			return nil, nil, err
		}
	}
	vols, err := c.ownedVolumes(ctx, res, nodes, storages, p.VMID, true)
	if err != nil {
		return nil, nil, err
	}
	// Those the placeholder reaches where it is first: an unused disk left
	// there by a pass that stopped keeps it from moving until it is gone.
	if vm != nil {
		slices.SortStableFunc(vols, func(a, b OwnedVolume) int {
			return boolRank(a.Node == "" || a.Node == vm.Node) - boolRank(b.Node == "" || b.Node == vm.Node)
		})
	}
	if vm == nil {
		if len(vols) == 0 {
			return nil, nil, nil
		}
		// Volumes without their owner, from a placeholder deleted by hand:
		// make it again to delete them, and to own those that stay.
		if err := c.createPlaceholder(ctx, res, nodes, p); err != nil {
			return nil, nil, err
		}
	}
	count := map[string]int{}
	for _, v := range vols {
		count[v.VolID]++
	}
	for _, v := range vols {
		if count[v.VolID] > 1 || !remove(v.VolID) {
			stay = append(stay, v)
			continue
		}
		if err := c.deleteThrough(ctx, p.VMID, p.Tag, v.Node, v.VolID); err != nil {
			return deleted, nil, err
		}
		deleted = append(deleted, v.VolID)
	}
	if len(stay) > 0 {
		return deleted, stay, nil
	}
	// Proxmox destroys a deleted VM's unused disks too: only those on the
	// given storages, and any is left over only by a pass that stopped.
	at, err := c.placeholderOn(ctx, p.VMID, p.Tag, "")
	if err != nil {
		return deleted, nil, err
	}
	var cfg map[string]any
	if err := c.Get(ctx, configPath(at, p.VMID), nil, &cfg); err != nil {
		return deleted, nil, err
	}
	for k, v := range unusedDisks(cfg) {
		s, _, _ := strings.Cut(v, ":")
		if owner, ok := VolumeOwner(v); !ok || owner != p.VMID || !slices.Contains(storages, s) {
			return deleted, nil, fmt.Errorf("placeholder VM %d holds %s=%s, which is not one of its volumes on %v; "+
				"not deleting it", p.VMID, k, v, storages)
		}
	}
	var upid string
	if err := c.Delete(ctx, "/nodes/"+url.PathEscape(at)+"/qemu/"+strconv.Itoa(p.VMID),
		url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"0"}}, &upid); err != nil {
		if IsNotFound(err) {
			return deleted, nil, nil
		}
		return deleted, nil, fmt.Errorf("deleting placeholder VM %d: %w", p.VMID, err)
	}
	if upid != "" {
		if err := c.WaitTask(ctx, upid); err != nil {
			return deleted, nil, fmt.Errorf("deleting placeholder VM %d: %w", p.VMID, err)
		}
	}
	c.deletePoolIfEmpty(ctx, p.Pool)
	c.deletePoolIfEmpty(ctx, legacyVolumeOwnerPool(p.Tag))
	return deleted, nil, nil
}

// deletePoolIfEmpty removes the placeholders' pool with its last VM. A
// placeholder made meanwhile finds it gone and makes it again, so a failure
// here is left for the next deletion.
func (c *Client) deletePoolIfEmpty(ctx context.Context, pool string) {
	if vms, err := c.PoolVMs(ctx, pool); err == nil && len(vms) == 0 {
		_ = c.deletePool(ctx, pool)
	}
}

func boolRank(b bool) int {
	if b {
		return 0
	}
	return 1
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// OwnedVolumes lists the volumes of vmid on the given storages as the CSI
// plugin names them after the region: "<node, empty when shared>/<storage>/<disk>".
func (c *Client) OwnedVolumes(ctx context.Context, nodes, storages []string, vmid int) ([]string, error) {
	owned, err := c.VolumesOf(ctx, nodes, storages, vmid)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(owned))
	for _, v := range owned {
		storage, disk, _ := strings.Cut(v.VolID, ":")
		out = append(out, v.Node+"/"+storage+"/"+disk)
	}
	return out, nil
}

// VolumesOf lists the volumes of vmid on the given storages. A storage or
// node that cannot be read is an error.
func (c *Client) VolumesOf(ctx context.Context, nodes, storages []string, vmid int) ([]OwnedVolume, error) {
	res, err := c.Resources(ctx)
	if err != nil {
		return nil, err
	}
	return c.ownedVolumes(ctx, res, nodes, storages, vmid, true)
}
