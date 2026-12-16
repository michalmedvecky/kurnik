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
	"testing"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

func TestNodeResourcesAndPoolUsage(t *testing.T) {
	nodes := []proxmox.NodeResource{
		{Name: "pve1", Online: true, CPUs: 64, MemoryBytes: 256*gib + 100},
		{Name: "pve2", Online: true, CPUs: 32, MemoryBytes: 128 * gib},
	}
	vms := []proxmox.VMResource{
		{VMID: 7300, Node: "pve1", Pool: "kurnik-abcde-a", CPUs: 2, MemoryBytes: 4 * gib, Tags: []string{"kurnik-abcde"}},
		{VMID: 7301, Node: "pve1", Pool: "kurnik-abcde-a", CPUs: 4, MemoryBytes: 8*gib + 1, Tags: []string{"kurnik-abcde"}},
		{VMID: 7001, Node: "pve1", Pool: "kurnik-images", CPUs: 2, MemoryBytes: 2 * gib, Template: true, Tags: []string{"kurnik-abcde"}},
		{VMID: 2001, Node: "pve1", Pool: "dev", CPUs: 16, MemoryBytes: 64 * gib},
		{VMID: 7400, Node: "pve1", Pool: "kurnik-zzzzz-b", CPUs: 8, MemoryBytes: 8 * gib, Tags: []string{"kurnik-zzzzz"}},
	}
	got := nodeResources(nodes, vms, installationTag("abcde"), []string{"pve1"})
	if len(got) != 1 || got[0].Name != "pve1" || got[0].MemoryGiB != 256 || got[0].AllocatedVCPUs != 6 || got[0].AllocatedMemoryGiB != 13 {
		t.Fatalf("node resources = %+v, want pve1 only, 6 vCPUs and 13 GiB of this installation's VMs", got)
	}
	if all := nodeResources(nodes, vms, installationTag("abcde"), nil); len(all) != 2 || all[1].AllocatedVCPUs != 0 {
		t.Fatalf("all nodes = %+v", all)
	}
	cpus, mem := poolUsage(vms, "kurnik-abcde-a")
	if cpus != 6 || mem != 12*gib+1 {
		t.Fatalf("pool usage = %d vCPUs, %d bytes", cpus, mem)
	}
}
