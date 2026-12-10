# 0016 Volume snapshots are not part of 0.1

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

The spec listed snapshots as supported. In the CSI plugin they are experimental, need `root@pam`, make a full copy and do not work on shared storage, so they cannot run with a tenant-scoped token ([proposal 0001](../proposals/0001-spec-gaps.md), N1).

## Decision

0.1 does not promise `VolumeSnapshot`. The spike S2 records what it observes and has no snapshot exit criterion.

## Consequences

- Snapshots without `root@pam`, using Proxmox volume-chain snapshots, are a candidate upstream contribution after 0.1 ("Later").
- The optional volume backup add-on uses file-system backup in 0.1.
