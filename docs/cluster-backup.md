# Backups of your clusters

kurnik backs up the etcd of every tenant cluster: all Kubernetes objects,
Secrets included. It starts by itself when the cluster's control plane runs.
You need not install or configure anything in the cluster.

Not in these backups: the data on persistent volumes, and clusters with a
hosted control plane, whose data is in the
[backup of the management cluster](backup.md).

Restoring a cluster from a backup is being built and comes in the same
release. Until then an administrator can take the files out of an archive, see
[below](#open-an-archive-by-hand).

## See the backups

```console
$ kubectl get etcdsnapshots -n tenant-team-a
NAME                  CLUSTER   TIME                   REASON            KUBERNETES   CLASS             BYTES
web-20261221-180005   web       2026-12-21T18:00:05Z   scheduled         v1.36.7      standard-v0.4.0   2811904
web-20261222-000011   web       2026-12-22T00:00:11Z   scheduled         v1.36.7      standard-v0.4.0   2830336
web-20261222-071530   web       2026-12-22T07:15:30Z   before-v1.36.8    v1.36.7      standard-v0.4.0   2830912
```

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
cluster's owner can change both with annotations on the `Cluster`:

```yaml
metadata:
  annotations:
    kurnik.run/etcd-backup-every-hours: "12"   # 1 to 168
    kurnik.run/etcd-backup-keep: "14"          # 0 to 1000; 0 turns backups off
```

Turning backups off keeps the snapshots there are. kurnik also takes a
snapshot before each upgrade of Kubernetes and each move to a newer class
release, and keeps the last four of these besides the others. Snapshots of a
deleted cluster are deleted a week after they were taken.

## For the administrator

**Where backups go.** To the object store that managed monitoring uses. With
your own S3 store (`kurnik init --monitoring-s3-endpoint` and the options with
it) they are in the same bucket, under `etcd/`. Otherwise they are in the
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
saves it with the rest. The key goes when the tenant is deleted.

To open archives also when the management cluster and its backups are gone,
give public keys of your own, made as for
[`kurnik backup`](backup.md#before-the-first-backup):

```shell
kurnik init ... --backup-recipients-file kurnik-backup.pub
```

This counts for snapshots taken from then on.

### Open an archive by hand

With the private key and [age](https://age-encryption.org) 1.4 or newer:

```shell
mkdir web && age -d -i kurnik-backup.key 20261221T180005Z_scheduled_*.tar.gz.age | tar -xz -C web
cat web/etcd/snapshot.db.* > snapshot.db
sha256sum snapshot.db    # snapshotSHA256 in web/manifest.json
```

`snapshot.db` is a plain etcd snapshot for `etcdutl`, and `web/pki` holds the
cluster's certificate authorities. Both are as sensitive as the cluster
itself.
