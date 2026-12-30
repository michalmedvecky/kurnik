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
  Until they have run, the user docs say that these functions are untested. Everything else is still tested on
  hardware for a release.
- **The upgrade test from release N-1 to N and Flatcar as the default node OS move to 0.4.** There is no
  earlier release to upgrade from before 0.1 is out. In 0.1 Ubuntu LTS is the default and Flatcar a choice.
- **No release for now,** not a release candidate either.
  Replaced on 2026-12-27: the product owner asked for `v0.1.0-rc.1`. The release `v0.1.0` stays a later decision.
  Replaced on 2026-12-29: the product owner asked for `v0.1.0`, made from `main` with the work of 0.2 in it.
- **No code of conduct for now.** It comes back before the first public release, because it needs a contact.
  Replaced on 2026-12-26: the product owner gave the contact, and `CODE_OF_CONDUCT.md` is the Contributor Covenant 2.1.
- **kurnik does not hand out node images for now,** because they contain a modified Ubuntu. Everyone builds
  them from the guide.

## Consequences

- Losing the management machine means a restore from the backup ([decision 0034](0034-management-cluster-backup.md)).
  Until it is done, workloads run, but nothing changes, scales or is repaired, and hosted clusters have no
  API server.
- Decision [0012](0012-management-cluster-grows-in-steps.md) keeps its design for the management cluster on
  Proxmox; only its phases no longer apply.
- The product owner did not choose the release for the management cluster on Proxmox and `standard-ha`; the
  roadmap lists them as such. That HA registration, anti-affinity and shared LVM as a supported storage wait
  with them is this record's reading: without several Proxmox nodes they cannot be proven.
- The gate of 0.1 stays: an outsider installs kurnik from the docs on their own Proxmox.
- The appliance VM is built from an Ubuntu image too. Whether kurnik may publish it is open and has to be
  settled before the first release.
  Settled on 2026-12-28: the product owner chose to publish it with `v0.1.0-rc.1`. Node images stay unpublished.
  On 2026-12-29 the product owner chose the same for `v0.1.0`.
- Decision [0014](0014-ubuntu-first-flatcar-track.md) wanted Flatcar as the default before 0.1; 0.4 replaces that
  ([#246](https://github.com/michalmedvecky/kurnik/issues/246), [#119](https://github.com/michalmedvecky/kurnik/issues/119)).
- Phase P5 (releases) has no exit criterion of its own now, because the upgrade test was the only one.
- Offline use in 0.3 still needs node images: the user builds them on a machine with internet access.
