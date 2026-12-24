# Proposal 0009: volumes that outlive their cluster

Status: **accepted** by the product owner on 2026-12-24, all points of section 8 as recommended
([decision 0045](../decisions/0045-retained-volumes.md)). Nothing is built yet.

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

**The main limit:** a tenant has 10 cluster slots (controller VMIDs). Each deleted cluster with at
least one retained volume keeps its slot until its last retained volume is deleted, also while
another cluster uses it.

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
$ kubectl -n tenant-team-a patch retainedvolume vm-7190-pvc-3f… --type merge -p '{"spec":{"clusterName":"prod2"}}'
```

A `PersistentVolume` for the claim `shop/data-db-0` appears in `prod2`. The same `StatefulSet`
applied there takes it, because a claim of that name binds to it. A claim with another name works
after the owner edits `claimRef`, as with any `PersistentVolume`.

To delete the data for good: `kubectl -n tenant-team-a delete retainedvolume vm-7190-pvc-3f…`.

## 4. Design

### 4.1 The object

`RetainedVolume`, group `kurnik.run/v1alpha1`, namespaced. The operator alone creates it. Its name is
the disk's name without directory and extension.

| Part | Writer | Contents |
| --- | --- | --- |
| `spec.clusterName` | owner, never the operator | the cluster that may use the disk; empty at first |
| `status` | operator | the cluster it came from; storage, Proxmox node and size, as listed by Proxmox; what a `PersistentVolume` needs: claim, storage class, file system, access modes, volume mode, mount options, names of the encryption secrets, allowed attributes; name and UID of the cluster that has it now; conditions |

Owners may read, patch and delete it, not create it. Which disk is deleted or handed over comes from
Proxmox's own listing and the `Tenant`, as for a released volume today (decision
[0027](../decisions/0027-operator-deletes-released-volumes.md)), never from text of a workload
cluster. If two disks have the same name, kurnik touches neither and reports it.

The [conventions](../conventions.md) plan a kind `Volume`, one object for every disk. This kind
replaces it: the guard measures usage on Proxmox and needs no object per disk. A volume whose claim
is gone but whose cluster lives gets no object; its owner sees the `PersistentVolume`.

### 4.2 Which disks stay

kurnik deletes a disk only when it has read, **after the deletion was requested**, that the disk's
`PersistentVolume` says `Delete`. Every other disk stays:

| What kurnik read | The disk |
| --- | --- |
| `Delete` | is deleted, as today |
| `Retain` | stays |
| no `PersistentVolume` names the disk, or several do and not all say `Delete` | stays |
| the cluster's API did not answer | all disks of the cluster stay |

A disk too many can be deleted later; a deleted one cannot come back. An older reading is not used:
the owner may have changed the policy since.

The operator reads as soon as the `Cluster` is marked for deletion, retries for up to five minutes,
and stores the result. From that mark on, it carries out no request of this cluster to delete a
single volume, old or new: only the stored reading decides. It checks for the mark again right before
it deletes on Proxmox.

Cluster API takes the machines down at the same time, workers before the control plane, so the API
should normally still answer. Clusters without workers and hosted ones are the doubtful cases. The
first pull request measures them and, if the API is often gone too soon, holds the control plane
back for those five minutes at most.

The refusal without the annotation stays, as the specification says: retained volumes take quota and
a slot, and the owner should know. It also names retained volumes that the cluster took over from an
earlier one.

### 4.3 Disk, placeholder and VMID

- The disk and the placeholder stay as they are. The objects are made after the machines and the CSI
  controller of the old cluster are gone and before kurnik lets the `Cluster` go. So the old cluster
  can no longer attach the disk when an owner hands it over.
- A new cluster never gets a VMID that a `RetainedVolume` carries or on which Proxmox has a
  placeholder. A new tenant never gets a VMID range in which Proxmox has a placeholder or such disks.
- The placeholder carries the tenant's and the cluster's name and UID in its description. kurnik
  adds them to existing placeholders while their cluster lives.
- After a restore of the management cluster from an older backup, a disk may have no object. The
  operator makes one only if the placeholder names this very tenant. Otherwise it touches nothing
  and tells the administrator. The claim may be unknown then; the `PersistentVolume` is reserved for
  nobody.
- The placeholder is deleted only when Proxmox lists no disk on its VMID; a storage that cannot be
  read counts as not empty. Today's function deletes the disks with it and must not be used here.
  A placeholder that someone deleted by hand is made again while a `RetainedVolume` needs it. An empty
  one with neither cluster nor object is removed by the tenant's reconciliation.
- "Lists no disk" and the quota cover more than the storages and Proxmox nodes in the specs of today.
  The operator records in the tenant's status each storage and node it has used and keeps looking
  there until it has read them as empty. Otherwise removing a storage from the tenant or the
  environment would hide disks, free their VMIDs and one day give them to another tenant.
- For a storage that is lost for good, an administrator names it in an annotation on the `Tenant`.
  kurnik then drops the objects of its disks and stops waiting for it, but does not give their
  VMIDs to anyone.

### 4.4 Taking and releasing a volume

**Taking.** When `spec.clusterName` is set, the operator:

1. checks that the cluster is one of the tenant's, granted and not being deleted, and that no VM
   holds the disk;
2. looks for `PersistentVolume`s in that cluster that name the disk, under any name. One that does
   not say `Retain`, or is being deleted, stops the handover, and a condition says what to remove:
   it could delete the data at once. If the cluster's API does not answer, the operator waits;
3. creates the `PersistentVolume` with policy `Retain` if there is none;
4. last, writes the cluster's name and UID into `status`, which opens the guard.

Once a disk has an object, `status` alone decides which cluster may use it. A disk without an object
belongs to the cluster whose VMID it carries, as today. The guard reads the object at each call.

**Releasing.** The same steps run when `spec.clusterName` changes or is emptied, when the object is
deleted, and when the cluster that has the disk is deleted:

1. `status` says "releasing". The guard refuses to attach, expand or delete, but still detaches,
   whatever storages the tenant has by then. The operator removes open requests to delete the disk.
2. The operator waits longer than a CSI call may run, then until no VM holds the disk. A condition
   names the cluster and the VM meanwhile.
3. The cluster goes out of `status`. Then the next cluster gets the disk, or it is deleted, or it
   waits for the owner.

Rules that keep the data safe:

- Today the guard answers "detached" for a disk that is not the cluster's. If it cannot read the
  object, it must say "try again" instead, or a disk could end up attached to two VMs.
- A request to delete a disk carries the cluster's UID and counts only while that cluster has the
  disk. Right before deleting, the operator reads the policy in the cluster again. It removes void
  requests, so that they do not stand in the way of a later one.
- After a restore of the management cluster, `status` may be older than the truth. So before it
  attaches a disk that has an object, the guard checks that no other VM of the tenant holds it, and
  says "try again" if one does. It passes a detach on whenever the named VM holds the disk, whoever
  `status` names.
- When the cluster that has the disk is deleted, or deletes the volume, the policy decides as in 4.2.
  If the disk goes, its object goes too.
- The object remembers the cluster's UID. A new cluster with the same name does not get the disk by
  itself: a condition asks the owner to empty the field and set it again.
- The guard refuses `replicate` among the attributes when it attaches a volume: with it the CSI
  plugin would try to move the placeholder.

Limits: a volume on node-local storage works only on its Proxmox node, and pods wait if the cluster
has no node there. For an encrypted volume kurnik keeps the name of the secret, not the passphrase:
the owner must have it. The refusal and the docs say so.

### 4.5 Quota, tenant, uninstall

- **Quota.** The guard already sums all disks of the tenant's VMIDs, so retained volumes leave less
  room for other volumes. As with all volumes today, they do not count when a new cluster is
  granted. Tenant status and the console show their share.
- **Deleting a tenant** waits while it has retained volumes, with a condition that names them, as it
  does for clusters today. It asks Proxmox too, so a disk without an object is not forgotten. The
  specification asks for this.
- **`kurnik uninstall`** deletes the retained volumes, after the clusters and before the tenants: with
  the installation gone, nothing could give them back. Its preview lists them, and the clusters with
  `Retain` volumes, or says which clusters did not answer.

### 4.6 Rights

- **Proxmox: no new right.** The platform token already manages placeholders and deletes through
  them. The tenant's CSI token has `VM.Config.Disk` on each of the tenant's controller VMIDs that
  holds a placeholder, whether or not the cluster lives.
- **Between tenants: no change.** Everything stays in one tenant's namespace, VMIDs and storages.
  The rules on VMID ranges and placeholders in 4.3 keep it so after a restore.
- **Inside a tenant:** a cluster can reach a disk of a deleted cluster of the same tenant, after an
  owner says so. The specification asks for the tenant's VMID in the name; the guard is stricter
  today.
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

Four pull requests, in this order; the first two alone already keep the data. The third carries most
of the risk.

1. The kind, its documentation in the API contract and conventions, the reading of policies.
2. Deletion keeps disks; VMIDs; deleting a `RetainedVolume`, a tenant, an installation.
3. Use in another cluster: guard, `PersistentVolume`, releasing.
4. Console, user docs.

The end-to-end suite on the nested Proxmox proves it: write data to a `Retain` and a `Delete` volume,
delete the cluster, find one disk left; use it in a second cluster and read the data; delete that
cluster and the object, and find nothing left on Proxmox. Also tested:

- a third cluster and another tenant cannot attach the disk, and a new cluster does not get the VMID;
- the disk is released while a pod uses it, and while the management API is away;
- the policy changes just before the deletion, also with an older request to delete still open, and
  the cluster's API is dead during it;
- the disk goes to a second cluster and back, where a `PersistentVolume` with `Delete` waits;
- the management cluster is restored without the old tenant, and a new tenant gets none of its disks;
- it is restored to a state in which another cluster had the disk: no second VM gets it, and the
  first one can still give it back;
- a storage is removed from the tenant and from the environment while a retained volume is on it.

The nested Proxmox has one node and local storage. Shared LVM comes with the hardware tests (#234).

In the specification, section 4 loses the sentence that keeping volumes is not built, and section 6
gets the guard's second rule.

## 8. What the product owner decides

| # | Question | Recommended |
| --- | --- | --- |
| 1 | Is the new kind `RetainedVolume` with `spec.clusterName` accepted as public API? | yes |
| 2 | Is use in another cluster part of 0.1, or only keeping and deleting? | part of 0.1, although it is the riskiest part: without it only a Proxmox administrator gets at the data |
| 3 | Is it acceptable for 0.1 that a deleted cluster with retained volumes keeps one of the tenant's 10 slots? | yes; the way out is in section 6 |
| 4 | Do retained volumes count against `diskGiB`? | yes; otherwise deleting clusters would be a way around the quota |
| 5 | May the tenant's owner delete a retained volume for good without an administrator? | yes, as with every other volume of theirs |
| 6 | May the annotation change from "delete them too" to "they stay"? | yes; the specification describes it so |
| 7 | When the cluster's API does not answer, do all its disks stay? | yes; the owner deletes what is not needed |
