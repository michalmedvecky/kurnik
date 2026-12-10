# 0011 A volume guard enforces disk quota and volume ownership

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

Proxmox has no storage quota. The `ResourceQuota` on claims sat inside the tenant's own cluster, where the tenant can change it. The CSI plugin states that its controller does not enforce tenant ownership, so a hand-written `PersistentVolume` can name any volume the token reaches ([proposal 0001](../proposals/0001-spec-gaps.md), gap 3 and N2).

## Decision

kurnik writes a small CSI proxy, the volume guard, that sits in front of each CSI controller in the management cluster. It refuses to create or expand a volume beyond the tenant's remaining `diskGiB`, and refuses to publish or delete a volume that does not carry the tenant's `controllerVmID`. The operator also measures real usage per tenant on Proxmox.

## Consequences

- A fifth component written by this project; about 0.5 to 1 person-month, work package W23 in P2.
- It is in the provisioning path only, never in the I/O path.
- The ownership check is offered to the CSI plugin upstream first (decision 0007); the quota check stays ours.
- The in-cluster `ResourceQuota` stays as an early, readable error, not as the enforcement.
- A storage entry per tenant is documented as stronger isolation where the site can provide it.
