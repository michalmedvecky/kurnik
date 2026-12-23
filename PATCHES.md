# Carried patches

Patches kurnik carries against other projects, owned by team 3. Rules:
[decision 0007](dev-docs/decisions/0007-upstream-first-patches.md). The patch files
are in [patches/](patches/), one folder per project and release.

| Project | Patch | Upstream pull request | First kurnik release | Decide by |
| --- | --- | --- | --- | --- |
| CAPMOX v0.9.2 | Bump go-proxmox to v0.12.0. Proxmox VE 9.2.31 and later word the "VMID in use" reply differently, so go-proxmox v0.8 treats a taken VMID as free: two clusters that share a `vmIDRange` collide on the same VMID, and deleting a VM fails. | [ionos-cloud/cluster-api-provider-proxmox#978](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/978), carried as [patches/capmox-v0.9.2](patches/capmox-v0.9.2/) | PoC | Drop when a CAPMOX release contains it. |
| CAPMOX v0.9.2 | Add a `firewall` option to network devices. CAPMOX writes the VM's NIC without the firewall flag, so VM firewall rules never apply; kurnik's tenant isolation ([decision 0023](dev-docs/decisions/0023-tenant-isolation-after-poc.md)) needs `firewall=1`. Since [decision 0032](dev-docs/decisions/0032-platform-writes-vm-network-devices.md) the tenant operator writes the device with the flag and CAPMOX's token may not write devices at all, so isolation no longer depends on the patch; it keeps CAPMOX's comparison aware of the flag. kurnik init adds the field to the provider's CRDs, which come from the upstream release. | [ionos-cloud/cluster-api-provider-proxmox#1002](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/1002). Carried as [patches/capmox-v0.9.2](patches/capmox-v0.9.2/) | 0.2 | Drop when a CAPMOX release contains it. |
| CAPMOX v0.9.2 | Give `cloud-init status` in the guest 30 seconds instead of 2. It starts a Python interpreter, which takes longer on a busy node; the check then fails every time, and a node that joined its cluster long ago is deleted after the class's 15 minutes for startup. Seen twice in CI on 2026-12-22 and 23. | Not open yet: this row and the patch stay in a draft pull request until it is. | 0.3 | Drop when a CAPMOX release contains it. |
