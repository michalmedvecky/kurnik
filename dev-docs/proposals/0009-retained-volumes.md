# Proposal 0009: volumes that outlive their cluster

Status: **draft**, waits for the product owner. Nothing is built yet.

Date: 2026-12-23. Issue #235. The product owner decided on 2026-12-23 that 0.1 waits for this.

## 1. Summary

The [specification](../spec/spec.md) says that a volume with reclaim policy `Retain` stays when its
cluster is deleted. Today kurnik refuses such a deletion until the owner agrees, and then deletes
the volumes with the cluster. This proposal makes them stay.

**Recommendation:**

- The disk stays on Proxmox where it is, under the name it has.
- Each such disk gets an object, `RetainedVolume`, in the tenant's namespace. Owners see there what
  they still have.
- To use the data again, the owner writes the name of another cluster of the same tenant into the
  object. kurnik lets that cluster use the disk and prepares a `PersistentVolume` in it, reserved
  for the same claim as before.
- To get rid of the data, the owner deletes the object. That deletes the disk.
- A retained volume counts against the tenant's disk quota until it is deleted.

It needs no wider right on Proxmox. It adds one kind to the public API and changes what the
annotation `kurnik.run/allow-delete-with-retained-volumes` does: from "delete them too" to "go
ahead, they stay".

Section 8 lists what the product owner decides.

## 2. What happens today

- A volume is a Proxmox disk named `vm-<controller VMID>-pvc-…`. The controller VMID belongs to one
  cluster. On it sits a stopped VM without disks, the placeholder, which owns the disks on Proxmox
  (decision [0030](../decisions/0030-delegated-platform-role.md)).
- The volume guard lets a cluster use only disks with its own VMID in the name (decision
  [0011](../decisions/0011-volume-guard.md)).
- Deleting a cluster deletes its machines, then every disk of its VMID on the tenant's storages,
  then the placeholder. Reclaim policies play no part in that.
- The webhook reads the `PersistentVolume`s of the cluster and refuses the deletion with
  `[RetainedVolumes]` when one says `Retain`, or with `[VolumesUnknown]` when the cluster's API does
  not answer. The annotation overrides both.

## 3. What an owner sees

```console
$ kubectl -n tenant-team-a annotate cluster prod kurnik.run/allow-delete-with-retained-volumes=true
$ kubectl -n tenant-team-a delete cluster prod
$ kubectl -n tenant-team-a get retainedvolumes
NAME              FROM   CLAIM            SIZE   CLUSTER   READY
vm-7190-pvc-3f…   prod   shop/data-db-0   20Gi             True
```

To use it in another cluster:

```console
$ kubectl -n tenant-team-a patch retainedvolume vm-7190-pvc-3f… --type merge -p '{"spec":{"cluster":"prod2"}}'
```

A `PersistentVolume` for the claim `shop/data-db-0` appears in `prod2`. The same `StatefulSet`
applied there takes it, because a claim of that name binds to it. A claim with another name works
after the owner edits `claimRef`, as with any `PersistentVolume`.

To delete the data for good: `kubectl -n tenant-team-a delete retainedvolume vm-7190-pvc-3f…`.

## 4. Design

### 4.1 The object

`RetainedVolume`, group `kurnik.run/v1alpha1`, namespaced, named like the disk. The operator alone
creates it.

| Part | Writer | Contents |
| --- | --- | --- |
| `spec.cluster` | owner | the cluster that may use the disk; empty by default |
| `status` | operator | the cluster it came from; claim, storage class, file system, access modes, volume mode; storage and Proxmox node; size; the cluster that may use it now; conditions |

Owners may read, patch and delete it, not create it. What the operator deletes or hands over is
decided by the object's name and the `Tenant`, checked against Proxmox as for a released volume
today (decision [0027](../decisions/0027-operator-deletes-released-volumes.md)), and never by text that came
from a workload cluster.

Only disks that lost their cluster get an object. An object for every volume, as in the closed
draft of the guard contract (PR #17), is not needed: the guard measures usage on Proxmox.

### 4.2 Which disks stay

When the disks are to be deleted, the cluster's API is gone already. So the policies are written
down before:

- The operator reads the cluster's `PersistentVolume`s regularly and keeps what it needs of them in
  a record in the tenant's namespace: disk, policy, and the fields of 4.1.
- The webhook that admits the deletion reads them anyway. It updates the record, so the usual
  deletion works with the state of that moment. If the deletion is then refused, the record is just
  newer.

Then, for each disk of the cluster's VMID:

| Last policy seen | The disk |
| --- | --- |
| `Delete` | is deleted, as today |
| `Retain`, also when the `PersistentVolume` is gone by now | stays |
| never seen | stays: a disk too many can be deleted later, a deleted one cannot come back |

A cluster that never got an API has no record and no disks. A cluster whose API is broken for good
can still be deleted with the annotation, and its last record decides.

The refusal without the annotation stays, as the specification says: retained volumes take quota,
and the owner should know.

### 4.3 Disk, placeholder and VMID

The disk and the placeholder stay as they are. The VMID is not given to a new cluster while a
`RetainedVolume` carries it. When the last one is gone, the operator deletes the placeholder and
the VMID is free.

A tenant has 10 controller VMIDs. Each deleted cluster with retained volumes keeps one, also while
another cluster uses them. A tenant that runs out gets a refusal which names the retained volumes
that hold VMIDs. Section 6 says how this could be lifted later.

### 4.4 Use in another cluster

When `spec.cluster` is set, the operator:

1. checks that the cluster is one of the tenant's, is granted and is not being deleted;
2. checks that no VM holds the disk in its configuration;
3. writes the cluster into `status`, which is what the guard goes by;
4. creates the `PersistentVolume` in that cluster, with policy `Retain`, built from the named fields
   of `status` and not copied. An object of that name which is already there is left alone and
   reported.

The volume guard then accepts a disk if its name carries the cluster's own VMID, as today, or if the
disk's `RetainedVolume` names the cluster in `status`. The guard reads the object at each call, so
nothing restarts. If it cannot read it, it refuses and the call is retried.

- One disk belongs to one cluster at a time. Changing or emptying `spec.cluster` first takes the
  cluster out of `status`, waits longer than a CSI call may run, and goes on only when no VM holds
  the disk. The old `PersistentVolume` stays in the old cluster, where the guard refuses it.
- When the cluster that uses it is deleted, its last policy decides again: with `Retain` the object
  stays and `spec.cluster` is emptied, with `Delete` the disk goes.
- A volume on node-local storage still works only on its Proxmox node; the `PersistentVolume` says
  so, and pods wait if the cluster has no node there.
- The volume context of a `PersistentVolume` is written by the tenant. With `replicate` in it, the
  CSI plugin (v0.23.0) would try to migrate the VM that owns the disk when that VMID is not the
  cluster's own. This cannot happen today. The guard must refuse `replicate` when it attaches a
  volume.

### 4.5 Deletion

Deleting the object deletes the disk through the placeholder, by the way of decision 0027. A
finalizer holds the object until the disk is gone. While a VM holds the disk, the deletion waits and
a condition names the cluster.

### 4.6 Quota, tenant, uninstall, backup

- **Quota.** The guard already sums all disks of the tenant's VMIDs, so retained volumes count
  without a change. Tenant status and the console show their share.
- **Deleting a tenant** waits while it has retained volumes, with a condition that names them, as it
  does for clusters today. The specification asks for this.
- **`kurnik uninstall`** lists the retained volumes before it asks for `--yes`, and then deletes
  them: with the installation gone, nothing could give them back.
- **Backup of the management cluster.** After a restore from an older backup, an object may be
  missing for a disk on Proxmox. The operator makes one for each disk whose placeholder has neither
  a cluster nor an object. The claim is unknown then, so the `PersistentVolume` is reserved for
  nobody.

### 4.7 Rights

- **Proxmox: no new right.** The platform token already manages placeholders and deletes through
  them. The tenant's CSI token already has `VM.Config.Disk` on the tenant's controller VMIDs that
  hold a placeholder.
- **Between tenants: no change.** Everything stays in one tenant's namespace, VMIDs and storages.
- **Inside a tenant:** a cluster can reach a disk of another, deleted cluster of the same tenant,
  after an owner says so. The specification allows it: it asks for the tenant's VMID in the name;
  the guard is stricter today.
- **Management cluster:** the guard's service account may read `RetainedVolume`s in its namespace.

## 5. What changes for existing users

The annotation keeps its name. Someone who sets it today to lose the volumes will find them
retained and counted, which is the safe direction. To delete everything at once: set the policy to
`Delete` on the `PersistentVolume`s before, or delete the objects after.

The console dialog says that the volumes stay instead of that they are lost. A list of retained
volumes with its actions is part of the work.

## 6. Alternatives

| Option | Why not now |
| --- | --- |
| **Move the disk to the new cluster's VMID** (Proxmox can reassign a disk to another VM) | Frees the VMID, and the name alone would still tell whose the disk is. But it renames the disk, so a failure halfway must be repaired, and it has to be proven on each kind of storage. It can come later if the 10 VMIDs turn out to be too few |
| **Keep the disks, without a way to use them again** | Smaller, but an owner would need the Proxmox administrator to get at the data |
| **Copy the data through a workload** | Works today, but only while the old cluster lives |
| **Backups instead (Velero)** | Useful as well, but no answer to "do not delete my disk" |

## 7. Work and proof

Four pull requests, in this order; the first two alone already keep the data.

1. The kind, its documentation in the API contract, the record of policies.
2. Deletion keeps disks; VMIDs; deleting a `RetainedVolume`, a tenant, an installation.
3. Use in another cluster: guard, `PersistentVolume`.
4. Console, user docs.

The end-to-end suite on the nested Proxmox proves it: write data to a `Retain` and a `Delete` volume,
delete the cluster, find one disk left; attach it to a second cluster and read the data; delete that
cluster and the object, and find nothing left on Proxmox. Refusals are tested too: a third cluster
and another tenant cannot attach the disk, and a new cluster does not get the VMID.

The nested Proxmox has one node and local storage. Shared LVM comes with the hardware tests (#234).

In the specification, section 4 loses the sentence that keeping volumes is not built, and section 6
gets the guard's second rule.

## 8. What the product owner decides

| # | Question | Recommended |
| --- | --- | --- |
| 1 | Is the new kind `RetainedVolume` with `spec.cluster` accepted as public API? | yes |
| 2 | Is use in another cluster part of 0.1, or only keeping and deleting? | part of 0.1 |
| 3 | Do retained volumes count against `diskGiB`? | yes; otherwise deleting clusters would be a way around the quota |
| 4 | May the tenant's owner delete a retained volume for good without an administrator? | yes, as with every other volume of theirs |
| 5 | May the annotation change from "delete them too" to "they stay"? | yes; the specification describes it so |
