# 0041 What 0.1 waits for, and what comes later

Status: accepted. Decided by the product owner on 2026-12-23.

## Context

Most of 0.1 is built and tested on every change, but on a nested Proxmox with one node and with the
management cluster in kind. Four parts of the specification's phases P1 to P5 do not exist or cannot be
tested there: installing without internet, a management cluster on Proxmox, the class `standard-ha` with
HA registration and anti-affinity, and shared LVM. Waiting for them would hold back a release that is
useful without them.

## Decision

- **The offline bundle moves to 0.3.** Until then an installation needs internet access.
- **The management cluster on Proxmox and the class `standard-ha` move to a later release.** 0.1 ships with
  the management cluster in kind on one Linux machine or in the appliance VM, and with its backups. With
  the management cluster on Proxmox go the move into it, the system tenant and an address per hosted cluster;
  with `standard-ha` go HA registration and anti-affinity.
- **Tests on a Proxmox cluster of several nodes with shared LVM come before 1.0.** 0.1 does not wait for them.
  Until they have run, the user docs say that these functions are untested.
- **No release for now,** not a release candidate either.
- **No code of conduct for now.** It comes back before the first public release, because it needs a contact.
- **kurnik does not hand out node images for now,** because they contain a modified Ubuntu. Everyone builds
  them from the guide.

## Consequences

- Losing the management machine means a restore from the backup ([decision 0034](0034-management-cluster-backup.md)).
  Until it is done, workloads run, but nothing changes, scales or is repaired, and hosted clusters have no
  API server.
- Decision [0012](0012-management-cluster-grows-in-steps.md) keeps its design for the management cluster on
  Proxmox; only its phases no longer apply.
- The roadmap lists the later work without its own release under 1.0. It may move to an earlier release
  once hardware with several Proxmox nodes is there.
- The gate of 0.1 stays: an outsider installs kurnik from the docs on their own Proxmox.
- Offline use in 0.3 still needs node images: the user builds them on a machine with internet access.
