# Proposal 0005: backup and restore of workload clusters' etcd

Status: **accepted** by the product owner on 2026-12-22, all points of section 9
as recommended ([decision 0039](../decisions/0039-workload-etcd-backup.md)).
Nothing is built yet.

Date: 2026-12-22. Issue #115, release 0.3.

## 1. Summary

A workload cluster whose control plane is lost, or whose objects were deleted
by mistake, cannot be brought back today. [Decision
0034](../decisions/0034-management-cluster-backup.md) covers the management
cluster only.

**Recommendation:**

- **Backup from the management cluster.** The tenant operator takes a
  snapshot of each cluster's etcd through the cluster's API server, encrypts
  it and writes it to an S3 store. Nothing is installed in the tenant's
  cluster, and it never sees the store's credentials.
- **Restore in place.** The same `Cluster` object gets a new first
  control-plane node that starts from the snapshot. The API address, the
  certificates, the kubeconfigs, the workers and the volumes stay.
- **Reuse** the encryption, the S3 client, the retention code and the etcd
  restore step of `kurnik backup`.

Backup works for every cluster. Restore needs a small hook in the cluster
class, so only clusters on the next class release have it. Older clusters get
it by moving there ([proposal 0004](0004-class-moves.md)).

**It works.** In a throwaway run on a nested Proxmox, the only control-plane
VM of a cluster was destroyed and the cluster was restored from a snapshot.
Its API answered again about five minutes after the restore began. The worker
and the volume were kept, and an object made after the snapshot was gone, as
it should be (section 10). A control plane of three nodes was not tested.

## 2. What it protects against, and what it does not

| Event | With this |
| --- | --- |
| All control-plane nodes lost, or etcd lost its majority for good | Restore. Objects return to the last snapshot. |
| A namespace or many objects deleted by mistake, a bad operator upgrade | Restore, but the **whole cluster** goes back in time. For one namespace, a tool such as Velero is the right one (spec section 6). |
| Data in volumes | **Not covered.** Volumes are not touched. They keep today's data while the objects are older. |
| One of three control-plane nodes lost | Not needed. Cluster API replaces it. |
| The `Cluster` object deleted | Not in the first version. The archive holds what is needed (section 5), but the volumes are usually gone with the cluster. |
| The management cluster lost | `kurnik restore` (decision 0034). It brings back the keys that open these snapshots. The snapshots themselves are lost with it if they are in the bundled store. |

## 3. Facts (checked 2026-12-21 and 22, in the sources of the pinned versions)

| Question | Finding | How checked |
| --- | --- | --- |
| Can etcd be reached from outside without an agent? | Yes. Cluster API's control-plane provider already does it: a port-forward through the API server and a client certificate signed by the etcd CA, which is in the Secret `<cluster>-etcd` in the management cluster. | Source, Cluster API 1.15, and the run: a snapshot of 8 to 16 MB took under two seconds |
| Are the cluster's CAs lost with its control plane? | No. All four (cluster, etcd, front proxy, service accounts) are Secrets in the management cluster, and a new control-plane node uses them. | Source |
| Will Cluster API make a first node again? | Not on its own. With no machine left it waited, because it holds the control plane for initialised and never takes that back. The operator must reset the "initialised" fields in the status of the control plane object and of the `Cluster`. | Source and the run: no new machine for the minute (another run: three minutes) we waited; one in the second of the reset, with bootstrap data for a first node |
| Does kubeadm accept an etcd directory that already has data? | Yes, with `ignorePreflightErrors: [DirAvailable--var-lib-etcd]`. | The run |
| Can a dead control-plane machine be deleted? | Cluster API holds each deletion with a hook until it has removed the etcd member, which needs a working etcd. | Source and the run: held until the hook annotation was removed, then gone in 4 s |
| Can the restore step be switched on without replacing nodes? | Yes, if the class always carries it and reads its content from a Secret. Changing the Secret does not change the node template. | Source and the run |

## 4. Backup

**Path.** Operator, API server, etcd pod: the snapshot is streamed, encrypted
on the way and written to the store. The operator makes a client certificate
that is valid for minutes. No node, network rule or add-on changes. If the API
server is down there is no new snapshot, and an alert says so.

**Store.** The same choice as for metrics (decision 0031, item 2): the bundled
store by default, or the site's own S3. They are not equally safe. The bundled
store runs inside the management cluster, so it survives the loss of a
workload cluster but not of the management host. `kurnik init` and the docs
say that, and recommend the site's own store for production. An installation
without either (`--monitoring=false` and no S3 named) has no etcd backup, and
says so on each cluster.

**Isolation.** Objects live under
`etcd/<installation>/<tenant>_<tenant UID>/<cluster>_<cluster UID>/`. Only the
operator has the store's credentials. Each tenant has its own key, so a
snapshot restored to the wrong tenant cannot be opened by accident.

**Encryption.** Always, with age and post-quantum keys as in decision 0034. A
snapshot holds every Secret of the tenant's cluster. The tenant's key pair is
a Secret in the management cluster, so restore works without a person fetching
a key, and `kurnik backup` saves it. The administrator's offline recipients
are added to every archive, so it opens even if the management cluster is gone.

**Schedule and retention.** On by default: every 6 hours, 28 kept (a week),
and one before each Kubernetes upgrade and class move. An owner can change
both for a cluster within the tenant's quota:

```yaml
kind: Cluster
metadata:
  annotations:
    kurnik.run/etcd-backup-every-hours: "6"
    kurnik.run/etcd-backup-keep: "28"        # 0 turns it off
```

Annotations and not a class variable, so that it works for clusters of every
class. The extra snapshots before upgrades and moves do not count towards
the 28; the last 4 of them are kept. A move waits up to five minutes for its
snapshot; an upgrade does not wait, since the snapshot is done long before the
first new node. Snapshots of a deleted cluster stay for a week.

**Quota.** `Tenant.spec.quota.etcdBackups.storageGiB`, set by the
administrator, 10 by default. When a new snapshot does not fit, the operator
deletes nothing: it skips the snapshot, raises an alert and says why on the
cluster. A small cluster's
snapshot was 8 to 16 MB, 1.6 to 3.5 MB compressed, so 28 of them need about
0.1 GB. etcd's own default limit is 2 GiB per cluster.

**What an owner sees.** A read-only object per snapshot in the tenant's
namespace, `EtcdSnapshot` (cluster, time, size, Kubernetes version, state).
`kubectl get etcdsnapshots` lists them, and the console can show them. The
objects are remade from the store after a restore of the management cluster.

**Alerts:** last good snapshot older than twice the interval; quota used up.

## 5. The archive

Like that of `kurnik backup`, one age-encrypted tar with a manifest and
checksums, but of its own kind: the snapshot is in it in parts and the
manifest comes last, so it goes from the cluster to the archive without ever
being on a disk in the clear. Content: the etcd snapshot, the
cluster's four CAs, and a manifest with the installation, tenant, cluster,
Kubernetes and etcd version, class release and time. The CAs are in it so that
a cluster can be rebuilt even if its Secrets in the management cluster are
gone.

## 6. Restore

```bash
kurnik cluster restore web --tenant team-a --snapshot web-20261221-180005
```

The command shows what will be lost (the time since the snapshot, objects and
workers made since) and asks for the cluster's name or `--yes`. It then
writes two annotations on the `Cluster`, the snapshot and the confirmation, and
the operator does the rest, so it also survives a closed laptop. The webhook
refuses the first without the second and says what would be lost, so `kubectl`
and the console cannot skip the question.

| Step | What happens |
| --- | --- |
| 1. Check | The snapshot opens, its checksum fits, it is from this cluster (UID), its etcd minor version is the class's own, and the class has the hook. |
| 2. Safety copy | If etcd still answers, a snapshot of the present state first. |
| 3. Prepare | The restore script goes into the Secret that the class's hook reads, with the snapshot's checksum and a one-time download address. |
| 4. Remove | All control-plane machines are deleted without drain. Where Cluster API's hook waits for a dead etcd, the operator removes the hook. |
| 5. Start again | Only when every old control-plane machine is gone: the operator resets the "initialised" status. Cluster API makes one new machine with `kubeadm init`. Before kubeadm starts, the script downloads the snapshot and restores it with the node's own etcd image and a raised revision, so that watchers do not see old data as new. |
| 6. Clean up nodes | As soon as the API answers, the operator deletes the `Node` objects of the lost control plane, which came back with the snapshot. Without that, the pods bound to them (Cilium's operator, DNS, the certificate approver) are moved only after the usual five minutes. In the run the new node's network came up that late. |
| 7. Grow | Cluster API joins the other control-plane nodes as usual. |
| 8. Settle | The script Secret goes back to "do nothing", the download address stops working, and the operator reports what no longer fits (below). |

Applications on the workers keep running during all of this. Without an API
server nothing is rescheduled or scaled, and the address of a `LoadBalancer`
service can go silent: in the run it did for 66 s of the six minutes. The
announcement of these addresses depends on a lease in the API, which is the
likely cause, but we did not trace it.

**How the node gets the snapshot.** The new node sits in the tenant network,
which reaches nothing of the management cluster but the monitoring gateway
(decision 0031, item 3) and the ports of hosted API servers (decision 0037). The recommendation is to serve the one snapshot
there, at the same address and port, with a token that works only for this
restore. No new firewall opening is needed. Without managed monitoring there
is no gateway, so an installation with `--monitoring=false` would run it for
this purpose alone. A signed S3 address given to the node was considered, but
tenant networks would then need a way to the store.

**What does not fit after going back in time:**

| Made after the snapshot | What happens |
| --- | --- |
| Workers | They have a VM but no `Node` object. The cluster's health check replaces them. Seen in the run. |
| Volumes | The disk exists on Proxmox but no `PersistentVolume` knows it. The operator lists them on the cluster and never deletes them by itself. |
| Volumes *deleted* after the snapshot | The `PersistentVolume` is back but the disk is gone. Listed too; pods that use it stay pending. |
| Workers *deleted* after the snapshot | Their old `Node` objects come back. The operator removes them with those of step 6. |

**The class hook.** The next class release gets three lines for the control
plane: a file whose content comes from the Secret `<cluster>-etcd-restore`,
one last command before kubeadm that runs it, and the preflight exception of
section 3. The operator makes the Secret before it grants the cluster, because
a node cannot start without it. In normal life the script does nothing.
The preflight exception applies to every control-plane node, which starts from
a fresh image with an empty directory, so the check it turns off has nothing
to find there.

## 7. Security

- **Who may restore.** A restore rolls the whole cluster back, so it is as
  strong as deleting the cluster. An owner can already do that. The webhook
  accepts the annotations from the tenant's owners and administrators, and
  only for a snapshot of the same cluster.
- **Old rights come back.** Role bindings and Secrets removed since the
  snapshot return. The command and the docs say so. Service account tokens
  issued before stay valid, since the keys are the same.
- **The operator reads all etcd data of tenants.** This is not new power: the
  management cluster already holds each cluster's CA and admin kubeconfig.
  It is a new copy of the data, which is why it is always encrypted.
- **The download address** works for one machine's restore, for a limited time,
  and only while a restore runs. The snapshot is decrypted in the management
  cluster and travels over TLS with a pinned certificate.
- **The restore script** is written by the operator only. The webhook refuses
  a tenant's change to that Secret, because it runs as root on the tenant's
  own node. That is not a way out of the tenant, but it could break a restore.

## 8. Options not recommended, and the work

- **A CronJob in the tenant's cluster** (what most guides show). The store's
  credentials would be in the tenant's cluster, against the idea of decision
  0010, and a tenant could stop or change its backups unseen.
- **Restore into a new cluster.** Simpler for Cluster API, but a new address,
  new kubeconfigs, and the volumes belong to the old cluster.
- **Restore on the running node** through the Proxmox guest agent. It needs a
  living node, and "nobody logs in, nothing is patched in place" (spec
  section 4) would no longer be true.
- **Velero only.** It backs up objects and volume files, not a control plane.
  It stays the optional add-on for single namespaces and volume data.
- **Proxmox VM backups.** Only crash-consistent, and three etcd members taken
  at three moments do not make one cluster.

| Step | Team | Size |
| --- | --- | --- |
| Move the archive, S3 and retention code from `cmd/kurnik` to a package both use | 4 | 2 days |
| Operator: schedule, snapshot, keys, retention, quota, `EtcdSnapshot`, alerts | 2 | 2 weeks |
| Class release with the hook | 1 | 2 days |
| Operator: the restore sequence, safe to restart at every step | 2 | 1.5-2 weeks |
| Gateway: serve one snapshot to one restore | 2 | 3 days |
| `kurnik cluster restore`, `kurnik cluster snapshot` | 4 | 3 days |
| `kurnik init`: store for backups, warning for the bundled one | 4 | 2 days |
| e2e: destroy one and three control-plane nodes, restore, check objects, volumes, workers and the application; another tenant can neither list nor restore it | 5 | 1 week |
| Docs and console list | 4 | 3 days |

About seven to eight person-weeks (an estimate). Backup alone, without the
restore command, is not worth releasing: an untested backup is not a backup.

The control planes of the later class `hosted` have their data in the
management cluster. They need the same store, keys and quota but another way
to snapshot and restore, designed with that class (spec section 11).

**Done when** the roadmap's gate holds: CI destroys a workload cluster's
control plane and restores it from a snapshot.

## 9. Decisions for the product owner

Decided on 2026-12-22: yes to 1, 2 and 3, and the owner may restore as well as
an administrator.

1. **Backup from the management cluster and restore in place?** Recommended:
   yes, in 0.3, after or together with class moves (proposal 0004), because
   existing clusters need the new class for the restore hook.
2. **On by default, and on which store?** Recommended: on, every 6 hours, a
   week kept, in the store the installation already uses for metrics, with a
   warning when that is the bundled one. The alternative is off until an
   administrator names an S3 store outside the installation.
3. **Two additions to the public API:** `Tenant.spec.quota.etcdBackups` and
   the read-only kind `EtcdSnapshot`. Recommended: yes to both. Without the
   kind, snapshots could be seen only through the `kurnik` command, which
   needs access to the management cluster.
4. **May a tenant's owner restore, or only an administrator?** Recommended:
   the owner, since an owner can already delete the cluster.

## 10. Evidence

The code is on the throwaway branch `claude/spike-class-move-etcd-restore`,
which must not be merged. A shell script did what the operator would do.
Nested Proxmox VE 9 in CI, Kubernetes 1.36.7, one control-plane node and one
worker, [last run](https://github.com/michalmedvecky/kurnik/actions/runs/50950055512).

| Step | Result |
| --- | --- |
| Snapshot from the management side | 7.7 MB in under a second |
| Then | an object and a second worker were made, and the control-plane VM was destroyed on Proxmox |
| Delete the dead machine | held by Cluster API's etcd hook; gone 3 s after the hook was removed |
| New machine | not made until the status was reset, then at once; its bootstrap data was for `kubeadm init` |
| API back | 119 s after the new machine's bootstrap data, 347 s after the loss (that includes 60 s before we began and 150 s of deliberate waiting) |
| Objects | the one from before the snapshot was there, the later one was not |
| Workers | the old one stayed; the one made after the snapshot was replaced on its own |
| Volume | a pod restarted with its data |
| Add-ons | all charts still deployed, none installed again |
| Web application (two replicas) | silent for 66 s, once |
| Control plane reported available | not within ten minutes, but at the end of the run (12 minutes after the API was back) every condition of the cluster was good |

An earlier run ([4](https://github.com/michalmedvecky/kurnik/actions/runs/50942000820))
got as far as the new API server and stopped on a mistake in the script.

Not tested: three control-plane nodes, a restore over a living control plane,
encryption and an S3 store in this path, serving the snapshot through the
monitoring gateway (the script used a plain web server on the CI host), new
volumes after a restore, and volumes made or deleted after the snapshot.
