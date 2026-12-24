# Backups of your clusters

kurnik backs up the etcd of every tenant cluster: all Kubernetes objects,
Secrets included. It starts by itself when the cluster's control plane runs.
You need not install or configure anything in the cluster.

Not in these backups: the data on persistent volumes, and clusters with a
hosted control plane, whose data is in the
[backup of the management cluster](backup.md).

From a backup you can [take the same cluster back](#restore-a-cluster) to an
earlier state. An administrator can also take the files out of an archive, see
[below](#open-an-archive-by-hand).

## See the backups

```console
$ kubectl get etcdsnapshots -n tenant-team-a
NAME                  CLUSTER   TIME                   REASON            KUBERNETES   CLASS             BYTES
web-20261221-180005   web       2026-12-21T18:00:05Z   scheduled         v1.36.7      standard-v0.5.0   2811904
web-20261222-000011   web       2026-12-22T00:00:11Z   scheduled         v1.36.7      standard-v0.5.0   2830336
web-20261222-071530   web       2026-12-22T07:15:30Z   before-v1.36.8    v1.36.7      standard-v0.5.0   2830912
```

The [web console](poc-quickstart.md#web-console) shows the same list on the
cluster's page, and on the tenant's page how much of the quota is used.

Owners can read the list and change nothing in it. The cluster itself says
how its backup is doing:

```shell
kubectl get cluster web -n tenant-team-a \
  -o jsonpath='{.status.conditions[?(@.type=="EtcdBackup")].message}'
```

| Reason of `EtcdBackup` | Meaning |
| --- | --- |
| `Stored` | All is well. The message has the time of the last snapshot. |
| `Pending` | The control plane does not run yet. |
| `Failed` | The last try failed; the message says why. kurnik tries again within half an hour. |
| `QuotaUsedUp` | The new snapshot does not fit in the tenant's quota. kurnik deletes nothing to make room. |
| `TurnedOff` | The owner or the administrator turned backups off. |
| `NoStore` | The installation has no store for backups. |
| `Unsupported` | The cluster has a hosted control plane. |

With managed monitoring, the alert `KurnikEtcdBackupOverdue` tells you when
the last scheduled snapshot is older than twice the interval, and
`KurnikEtcdBackupQuotaNearlyUsed` when the quota is 90% full.

## Change the schedule

A snapshot is taken every 6 hours and 28 are kept, which is a week. The
cluster's owner can change both, in the [web
console](poc-quickstart.md#web-console) with **Change the schedule** on the
cluster's page, or with annotations on the `Cluster`:

```yaml
metadata:
  annotations:
    kurnik.run/etcd-backup-every-hours: "12"   # 1 to 168
    kurnik.run/etcd-backup-keep: "14"          # 0 to 1000; 0 turns backups off
```

Turning backups off keeps the snapshots there are. kurnik also takes a
snapshot before each upgrade of Kubernetes and each move to a newer class
release, and keeps the last four of these besides the others. Snapshots of a
deleted cluster stay for a week after its deletion and count in the tenant's
quota until then; the list shows when they go (`spec.expires`).

## Restore a cluster

Do this when the control plane is lost, or when something was deleted that you
cannot make again. The cluster goes back in place: its name, address,
certificates and kubeconfigs stay. The owner can do it, and so can the
platform's administrator.

It needs:

- a cluster on class `standard-v0.5.0` or newer. Backups of older clusters are
  taken too, but their nodes cannot start from one: [move the
  cluster](class-moves.md) before you need it;
- a snapshot of the same cluster, at the same minor version of Kubernetes or
  the one before;
- managed monitoring in the installation. The new node fetches the snapshot
  through its gateway.

```shell
kurnik cluster restore web --tenant team-a --snapshot web-20261222-000011
```

In the [web console](poc-quickstart.md#web-console), the cluster's page lists
the backups, each with **Restore**. Both ways ask the same question.

The command says what is lost, asks you to type the cluster's name and then
follows the restore. Stopping the command does not stop the restore.

What it means:

- **All that was made or changed since the snapshot is lost.** What was deleted
  since then comes back, also rights and Secrets that you took away.
- **Volumes keep their present data.** Only the Kubernetes objects go back. A
  volume made since the snapshot stays on Proxmox but the cluster no longer
  knows it; one deleted since then is back in the list but has no disk. The
  message at the end names both.
- **The API does not answer for some minutes**, and nothing is rescheduled
  meanwhile. Applications on the workers keep running; a pod that was replaced
  since the snapshot starts once more when the API is back. All control-plane nodes
  are replaced, and so are workers made since the snapshot.
- **`LoadBalancer` addresses keep answering** in a cluster of class
  `standard-v0.8.0` or newer. In an older class they may go silent until the API
  is back: without it no node may announce them, and they answer only as long as
  the router remembers the node. In our tests that was enough for some restores; in others
  the addresses were away for one to two minutes, and for up to four when the
  control plane had been dead before. See
  [troubleshooting](troubleshooting.md#load-balancer-without-api).
- **kurnik first takes a snapshot of the present state** (reason
  `before-restore`), with which you can go back again. If etcd no longer
  answers, the restore goes on without it. If etcd answers but the snapshot
  cannot be stored, the restore is called off. The snapshot of a cluster that
  sends its etcd slowly may have to wait for others; after 34 minutes the
  restore is called off too. Only when backups are off or the tenant's quota is
  full is none taken, and the question before the restore says so.
- **What kurnik gives the cluster is applied again** after the restore: the
  owners' rights as they are now, not as they were, the credential for metrics
  and the add-ons' present versions.

### Without the command

A restore is two annotations on the `Cluster`, both with the snapshot's name.
Set the first alone and the refusal says what would be lost:

```shell
kubectl annotate cluster web -n tenant-team-a --overwrite \
  kurnik.run/etcd-restore-snapshot=web-20261222-000011
```

Then set both in one edit to start it:

```shell
kubectl annotate cluster web -n tenant-team-a --overwrite \
  kurnik.run/etcd-restore-snapshot=web-20261222-000011 \
  kurnik.run/etcd-restore-confirm=web-20261222-000011
```

The first annotation may stay afterwards; it starts nothing again by itself.
To restore the same snapshot once more, remove it first. The second is good
for one edit, and kurnik takes it off at once. **Do not keep the two in a file
that a GitOps tool applies**: whenever the first is removed, the tool would
start the restore again.

### Follow and cancel

The condition `EtcdRestore` of the `Cluster` says how far it is:

| Status and reason | Meaning |
| --- | --- |
| Unknown, `SavingPresentState` | A snapshot of the present state is taken. |
| Unknown, `PreparingSnapshot` | The snapshot is made ready for the new node. Errors are tried again for 15 minutes. |
| Unknown, `RemovingControlPlane` | The old control-plane nodes are deleted. |
| Unknown, `StartingControlPlane` | The first new node starts from the snapshot. |
| Unknown, `CompletingControlPlane` | The other nodes join. |
| True, `Restored` | Done. The message names volumes to look at. |
| False, `NotRestored` | Cancelled or called off before anything changed. The message says why. |

During the first two you can cancel; nothing has changed yet:

```shell
kubectl annotate cluster web -n tenant-team-a kurnik.run/etcd-restore-snapshot-
```

Later there is nothing to go back to, and the restore goes on until it is
done. If it waits, the message says what for:

- **An old node is not removed.** Its VM must be gone before the new control
  plane starts, or two would run with one address. If its Proxmox host is
  down, the administrator brings it back, or makes sure that it stays off and
  deletes the VM.
- **A new node does not start.** The usual reasons are those of any node, see
  [troubleshooting](troubleshooting.md). A node has 15 minutes, in which it
  also downloads and unpacks the snapshot, before it is replaced.
- **A new node is lost before the restore is done, or the snapshot was the
  wrong one.** Start a restore again, of the same snapshot or another. It
  takes the place of the one under way; if its snapshot cannot be read, the
  one before goes on. For the same one, remove the annotation
  `kurnik.run/etcd-restore-snapshot` first; the command does that for you.

## For the administrator

**Where backups go.** To the object store that managed monitoring uses. With
your own S3 store (`kurnik init --monitoring-s3-endpoint` and the options with
it) they are in the same bucket, under `etcd/`; during a restore, a copy for the
new node is under `etcd-restore/`. The key of the store must allow both.
Otherwise they are in the
bundled store. That one runs on the management host and is lost with it, so
**use your own store in production**. An installation with
`--monitoring=false` has backups only when you name your own store. If you
change the store, the backups in the old one are no longer listed.

The bundled store has one volume for metrics and backups, 20 GiB unless
`--monitoring-storage-size` says otherwise. If the tenants' quotas for backups
add up to more than it holds, backups can take the room that metrics need.

**How much a tenant may store.** 10 GiB for all its clusters together, unless
you set another value; 0 turns its backups off. A small cluster's snapshot
takes a few megabytes.

```yaml
kind: Tenant
spec:
  quota:
    etcdBackups: { storageGiB: 50 }
```

**Who can open them.** Every archive is encrypted with a key of the tenant,
which kurnik makes and keeps in the management cluster (Secret
`etcd-backup-key-<UID of the Tenant>` in `kurnik-system`). `kurnik backup`
saves it with the rest. The key goes when the tenant is deleted, and
the tenant's snapshots go a week after they were taken.

To open archives also when the management cluster and its backups are gone,
give public keys of your own, made as for
[`kurnik backup`](backup.md#before-the-first-backup):

```shell
kurnik init ... --backup-recipients-file kurnik-backup.pub
```

This counts for snapshots taken from then on.

### Open an archive by hand

First get the archive. From your own S3 store, download it with any S3 client;
its path is `etcd/<installation>/<tenant>_<UID>/<cluster>_<UID>/`. From the
bundled store, with the AWS CLI:

```shell
kubectl -n kurnik-monitoring port-forward svc/seaweedfs 8333 &
export AWS_ACCESS_KEY_ID=kurnik-etcd AWS_DEFAULT_REGION=us-east-1
export AWS_SECRET_ACCESS_KEY=$(kubectl -n kurnik-system get secret kurnik-etcd-store \
  -o jsonpath='{.data.secretAccessKey}' | base64 -d)
aws --endpoint-url http://127.0.0.1:8333 s3 ls --recursive s3://kurnik-etcd/etcd/
aws --endpoint-url http://127.0.0.1:8333 s3 cp s3://kurnik-etcd/<path from the list> .
```

Then the private key: your offline one, if you gave `--backup-recipients-file`,
or the tenant's own from the management cluster:

```shell
uid=$(kubectl get tenant team-a -o jsonpath='{.metadata.uid}')
(umask 077; kubectl -n kurnik-system get secret "etcd-backup-key-$uid" \
  -o jsonpath='{.data.identity}' | base64 -d > team-a.key)
```

With the key and [age](https://github.com/FiloSottile/age/releases) 1.4 or
newer (`age --version`). Distribution packages are often older, such as 1.2.1 on
Ubuntu 26.04; they fail with `unknown identity type`:

```shell
mkdir web && age -d -i team-a.key 20261221T180005Z_scheduled_*.tar.gz.age | tar -xz -C web
cat web/etcd/snapshot.db.* > snapshot.db
sha256sum snapshot.db    # snapshotSHA256 in web/manifest.json
```

`snapshot.db` is a plain etcd snapshot for `etcdutl`, and `web/pki` holds the
cluster's certificate authorities. Both are as sensitive as the cluster
itself.

### When the key is missing

After a restore of the management cluster from a backup older than a tenant's
first snapshot, the key of that tenant is gone while its snapshots are still
in the store. kurnik then makes no new key and takes no snapshots, and the
clusters' condition `EtcdBackup` says that the key is missing. Either:

- restore a newer backup of the management cluster, which has the key; or
- when the old snapshots are not needed, or your offline key opens them, copy
  those you want elsewhere and delete the tenant's folder,
  `etcd/<installation>/<tenant>_<UID>/`, from the store. kurnik then makes a
  new key and starts again.
