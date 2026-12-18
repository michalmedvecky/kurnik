# Managed monitoring: the object store kurnik bundles, 2026-12-18

Result: **SeaweedFS (Apache-2.0) is the bundled object store**; Mimir runs on it in the
monitoring prototype, and the isolation checks of the
[first spike](monitoring-2026-12-17.md) pass unchanged on it.
Run by: Claude, spike thread for spec section 13a, on a local machine; the same run on kind in CI
(`.github/workflows/monitoring-spike.yml`).
Versions: Grafana Mimir 3.2.7, SeaweedFS 4.58.

## The question

The product owner asked on 2026-12-18 (decision 0031, item 2) for both: Mimir's object store is
either one the site already runs, or one kurnik deploys; on the same day the owner made the
bundled one the default. Which
store kurnik deploys is a team choice, as long as its licence needs no new decision: kurnik is
Apache-2.0, and AGPL-3.0 was accepted for Mimir only.

What the bundled store needs:

1. an open source licence that fits next to Apache-2.0, with no core feature behind a paywall that
   a small installation needs;
2. maintained, with released images (for the offline bundle);
3. small: a few pods on the management cluster, data on Proxmox CSI volumes;
4. the S3 calls Mimir makes (put, get, list, delete, multipart), with an access key limited to
   one bucket.

## Candidates

| | Licence | State | Notes |
| --- | --- | --- | --- |
| MinIO (community edition) | AGPL-3.0 | repository archived in 2026, no images or binaries since late 2025; the maintained product is commercial | out |
| Garage | AGPL-3.0 | in production since 2020, small-cluster design with replication | would be a second AGPL decision for the product owner; no bucket policies or versioning, which Mimir does not need |
| RustFS | Apache-2.0 | 1.0 released September 2026 | close to MinIO in use; three months old |
| SeaweedFS | Apache-2.0 | maintained for over a decade (as weed-fs before), release 4.58 | one binary runs master, volume server, filer and S3 gateway; scoped access keys; an Enterprise edition exists for self-healing and erasure-coding repair |
| Ceph RGW | LGPL (Ceph) | mature | far too heavy to deploy just for this; it is the natural *site* store where Ceph already runs |

Sources: project repositories and licence files (SeaweedFS and RustFS `LICENSE`: Apache-2.0);
third-party summaries for MinIO's status and Garage's licence, not checked against Garage's own
site, which this spike's network could not reach.

## Choice: SeaweedFS

- Apache-2.0, maintained for over a decade, one image. The image is large (about 800 MB, several
  binaries) for the offline bundle, and carries no licence or notice file, so the bundle supplies
  the attribution.
- Replication across volume servers is in the open source edition, which is what a small
  installation needs. What its Enterprise edition adds (self-healing, erasure-coding repair) is
  for large stores; kurnik does not rely on it. The data are metrics: losing the bundled store
  loses history, not the platform.
- Access keys can be limited to one bucket, so Mimir's key reaches nothing else.
- RustFS is the alternative to watch: same licence, simpler to run, but too young today. Garage
  is the better fit technically if a second AGPL component is ever acceptable.

## Prototype

`test/monitoring-spike/` now runs Mimir on SeaweedFS: one SeaweedFS pod (all roles in one process,
as non-root, data on an emptyDir), an access key allowed only on bucket `mimir`, which `kind.sh`
creates before Mimir starts (Mimir does not create its bucket). Mimir keeps blocks, rules and
Alertmanager state in that one bucket under the prefixes `blocks/`, `rules/` and `alertmanager/`.

- All 41 isolation checks pass on it, locally and on kind.
- After a flush, each tenant's blocks are in the bucket under its own prefix (`blocks/tenant-a/…`,
  `blocks/tenant-b/…`); `kind.sh` checks that.
- The key is refused on any other bucket and anonymous requests are refused (tried locally).

Not tried: replication across several SeaweedFS volume servers, losing one of them, upgrades,
sizing. They belong to the work package that builds the bundled store, with the lab.

Findings:

- SeaweedFS's volume server listens on 8080 by default; on a shared host it collides with other
  services. In a pod it does not matter.
- Its S3 port opens before the filer behind it is ready; the first requests can fail, so the
  bucket creation retries.

## What this means for the work

- Team 4: `kurnik init` deploys the bundled SeaweedFS by default (with replication on at least
  three volume servers when the management cluster has three nodes), or takes the site's S3
  endpoint, bucket and key and checks them; `docs/` describes both.
- Because the bundled store is the default, its data protection (replication, what happens when a
  volume server is lost) and upgrades are tested on the lab before 0.2, not left for later.
- Team 5: the bundled store's upgrade is in the release tests; its image goes into the offline
  bundle.
- Sizing (from the first spike) includes the bundled store.
