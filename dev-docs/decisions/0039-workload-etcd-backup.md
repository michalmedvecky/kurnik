# 0039 Backup and restore of workload clusters' etcd

Status: accepted. Decided by the product owner on 2026-12-22 (all points of the decision).

## Context

A workload cluster whose control plane is lost, or whose objects were deleted by mistake, cannot be
brought back (issue 115). Decision [0034](0034-management-cluster-backup.md) covers the management cluster
only. [Proposal 0005](../proposals/0005-workload-etcd-backup.md) has the facts, the design and the trial in
CI.

## Decision

- **Backup and restore as proposed,** in 0.3: backup from the management cluster, restore in place. All
  clusters are backed up; only clusters on the new class release can be restored.
- **On from the start:** every 6 hours, kept for a week; the cluster's owner can change both. Snapshots go
  where the metrics go: the site's own S3 if the installation uses one, else the bundled store. That one
  survives the loss of a tenant's cluster but not of the management host, so kurnik warns that production
  needs a store of its own.
- **Two additions to the public API:** `Tenant.spec.quota.etcdBackups` (10 GiB for each tenant by default)
  and the read-only kind `EtcdSnapshot`. When a new snapshot does not fit in the quota, kurnik deletes
  nothing: it skips the snapshot and says so.
- **The cluster's owner may restore, and so may an administrator.** Only a snapshot of the same cluster.
  The command first shows what will be lost and asks for a confirmation.

## Consequences

- A restored cluster keeps its API address, certificates, kubeconfigs, workers and volumes.
- Two kinds of cluster have no backup yet: those of class `hosted`, whose data is in the management
  cluster and which get their own design ([proposal 0003](../proposals/0003-class-hosted.md)), and all
  clusters of an installation with neither managed monitoring nor an S3 store. kurnik says so on them.
- The owner changes the schedule with annotations on the `Cluster`, not with a class variable, so it works
  for clusters of every class.
- The confirmation holds without the command too: the webhook refuses a restore that does not carry it,
  and says what would be lost.
- During a restore, the monitoring gateway serves that one snapshot to that one cluster's new node. This
  adds one path to what decision [0031](0031-managed-monitoring-backend.md) lets a tenant network reach,
  at the same address and port, for the time of the restore.
- A restore takes the whole cluster back in time: newer objects are gone, and rights and Secrets removed
  since the snapshot return.
- Volumes are not in the backup. They keep their present data.
- The restore hook goes into a new class release, so existing clusters move there first (decision 0038,
  proposal 0004).
