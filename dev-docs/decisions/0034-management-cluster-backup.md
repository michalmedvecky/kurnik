# 0034 Backup and restore of the management cluster: etcd snapshot and CA, encrypted, off the host

Status: proposed (issue #135, release 0.2; the same mechanism is `kurnik backup`/`restore` of
issue #116, release 0.3). To be approved by the leads of teams 4 and 5.

## Context

The appliance (proposal 0002) runs the management cluster as kind inside one VM, with Docker and
containerd on its data disk. Spec section 11 asks for etcd snapshots off the cluster: losing it
stops changes, autoscaling, repair and every hosted API server. A vzdump or PBS image of the VM is
only crash-consistent. The management cluster holds every tenant's Proxmox token, the platform
token and the cluster CAs of every workload cluster, so a backup of it is as sensitive as the VM.

Two ways to bring a cluster back were weighed:

- **Objects.** Export the kurnik and Cluster API objects (`clusterctl move --to-directory`) and
  import them into a new management cluster made by `kurnik init`. Objects get new UIDs; every
  controller sees "new" tenants and clusters, so the result depends on each controller adopting
  what already exists on Proxmox; secrets outside the Cluster API object graph need extra labels.
- **etcd.** Take an etcd snapshot, plus the cluster's CA and service account keys, and restore it
  into a new cluster that is made with the same CA. The cluster comes back exactly as it was:
  same UIDs, same secrets, same service account tokens, same webhook certificates. Nothing is
  re-created on Proxmox.

## Decision

1. `kurnik backup` writes one archive: the etcd snapshot (`etcdctl snapshot save` in the etcd
   container), the CA material of the cluster (`ca`, `front-proxy-ca`, `etcd/ca`, the service
   account key pair, never the leaf certificates), an inventory of the kurnik and Cluster API
   objects (kind, namespace, name, UID; no secret data) and a manifest (format version, kurnik
   version, cluster and node name, Kubernetes version, installation ID, time, checksums).
2. The archive is always encrypted with [age](https://age-encryption.org) to one or more
   recipients (`--recipient`, `--recipients-file`), post-quantum keys only (`age1pq1...`, the
   default of `age-keygen` since age 1.3): an archive may be kept for years. The private key is
   not on the appliance; the administrator keeps it. There is no unencrypted mode.
3. It goes off the host: to an S3 bucket (`--to s3://bucket/prefix`, the same endpoint and
   credentials options as the monitoring object store) or to a directory (`--to /path`, for an NFS
   mount or a copy by the administrator). `--keep N` deletes the oldest archives of the same
   installation beyond N. The command is one-shot; the appliance runs it from a systemd timer.
4. `kurnik restore --from ARCHIVE --identity KEY` needs no kind cluster of that name to exist
   (it never deletes one). It decrypts and checks the archive, refuses another kurnik version,
   creates the kind cluster with the same name, node and port mappings as `kurnik init`, with the
   saved CA mounted at `/etc/kubernetes/pki` so that kubeadm uses it, stops the API server and etcd,
   restores the snapshot with `etcdutl` from the node's own etcd image (works offline), starts them
   again, waits for the controllers and checks every object of the inventory by UID.
5. Restore asks the administrator to confirm (`--yes`) that the old management cluster is off:
   two management clusters reconciling the same Proxmox objects would fight over them.
6. The restore test runs twice: on kind in CI on every pull request (objects, UIDs, a service
   account token issued before the backup, a workload running again) and in the nested-Proxmox
   suite (a tenant's cluster is reachable and can be scaled after the management cluster was
   destroyed and restored).

## Consequences

- One archive format and one CLI for #135 and #116. For a management cluster on Proxmox (spec
  section 11, not built yet) only the way to reach etcd and the restore target change: the plan
  is to restore into a kind seed, as here, and move onto Proxmox with the same pivot as
  `kurnik init`. That is designed with #116.
- Restoring an older state than Proxmox has: VMs created after the backup are not known to
  Cluster API, and a tenant token rotated after the backup was already deleted on Proxmox. Restore
  prints the archive's age; frequent backups (hourly on the appliance) keep the window small. The
  operator re-making a token that Proxmox no longer knows is a follow-up issue.
- Not in the archive: volumes inside the management cluster (Mimir's working volume and the
  bundled object store of managed monitoring). After a restore, metrics history kept in the bundled
  store is gone; a site's own S3 store keeps all but the last hours, not uploaded yet. Hosted control-plane datastores (class `hosted`,
  phase P4) get their own backup with that class.
- A new Go dependency, `filippo.io/age` (BSD-3-Clause).
- The archive holds every tenant's token: whoever has the age private key and the archive has the
  installation. The docs say where to keep the key.
