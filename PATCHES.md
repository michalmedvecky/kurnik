# Carried patches

Patches kurnik carries against other projects, owned by team 3. Rules:
[decision 0007](dev-docs/decisions/0007-upstream-first-patches.md).

| Project | Patch | Upstream pull request | First kurnik release | Decide by |
| --- | --- | --- | --- | --- |
| CAPMOX v0.9.2 | Bump go-proxmox to v0.12.0. Proxmox VE 9.2.31 and later word the "VMID in use" reply differently, so go-proxmox v0.8 treats a taken VMID as free: two clusters that share a `vmIDRange` collide on the same VMID, and deleting a VM fails. | [ionos-cloud/cluster-api-provider-proxmox#978](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/978) | PoC | Drop when a CAPMOX release contains it. |
