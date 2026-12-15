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
	"strconv"
	"strings"
)

// DeleteOwnedVolumes deletes every volume of owner VMID vmid ("vm-<vmid>-...")
// on the given storages, as seen from node. It is how a cluster's CSI volumes
// are removed once the cluster is gone: the CSI token may create and attach
// volumes, but deleting one needs Datastore.Allocate on the whole storage,
// which on a shared storage would reach every tenant's disks. It returns the
// volumes it deleted.
func (c *Client) DeleteOwnedVolumes(ctx context.Context, node string, storages []string, vmid int) ([]string, error) {
	var deleted []string
	prefix := fmt.Sprintf("vm-%d-", vmid)
	for _, s := range storages {
		var content []struct {
			VolID string `json:"volid"`
			VMID  int    `json:"vmid"`
		}
		q := url.Values{"vmid": {strconv.Itoa(vmid)}}
		if err := c.Get(ctx, "/nodes/"+node+"/storage/"+s+"/content", q, &content); err != nil {
			if IsNotFound(err) {
				continue
			}
			return deleted, err
		}
		for _, v := range content {
			_, name, _ := strings.Cut(v.VolID, ":")
			if v.VMID != vmid || !strings.HasPrefix(name, prefix) {
				continue
			}
			if err := c.deleteIfExists(ctx, "/nodes/"+node+"/storage/"+s+"/content/"+url.PathEscape(v.VolID)); err != nil {
				return deleted, fmt.Errorf("deleting %s: %w", v.VolID, err)
			}
			deleted = append(deleted, v.VolID)
		}
	}
	return deleted, nil
}
