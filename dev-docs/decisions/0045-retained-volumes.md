# 0045 Volumes with reclaim policy Retain outlive their cluster

Status: accepted. Decided by the product owner on 2026-12-24, as recommended in
[proposal 0009](../proposals/0009-retained-volumes.md). Issue #235.

## Context

The specification says that a volume with reclaim policy `Retain` stays when its cluster is deleted.
kurnik refused such a deletion until the owner agreed, and then deleted the volumes too. The product
owner decided on 2026-12-23 that 0.1 waits for volumes that stay.

## Decision

- A new kind `RetainedVolume` in the tenant's namespace stands for each disk that outlived its cluster.
  An owner hands it to another cluster of the tenant with `spec.clusterName`, and deletes the disk by
  deleting the object. It replaces the planned kind `Volume`.
- Use in another cluster is part of 0.1.
- The disk keeps its name and its owner VMID. A deleted cluster with retained volumes keeps one of
  the tenant's 10 controller VMIDs until its last retained volume is deleted.
- Retained volumes count against `diskGiB`.
- An owner may delete a retained volume for good without an administrator.
- The annotation `kurnik.run/allow-delete-with-retained-volumes` means "go ahead, they stay", no longer
  "delete them too".
- A disk is deleted with its cluster only when its policy was read as `Delete` after the deletion was
  requested. When the cluster's API does not answer, all its disks stay.

## Consequences

- No wider right on Proxmox.
- The volume guard goes by the object once a disk has one, not by the VMID in the disk's name alone.
- The specification changes with the pull requests that build this.
