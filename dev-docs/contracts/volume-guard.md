# Contract: the volume guard and the tenant operator

Status: **draft**. Not approved, and not to be approved as binding before the
spikes S2 and S3 have reported. Owner: team 3. Consumer and co-author:
team 2. Needed before work package W23 starts ([plan](../plan.md)).

The volume guard is the small CSI proxy of decision
[0011](../decisions/0011-volume-guard.md). This contract fixes what it does
with each CSI call, how it and the tenant operator share the disk reservation
through `Volume` objects, and who cleans up. It completes sections 6 and 8 of
the kurnik.run API contract (`kurnik-api.md`, a draft in its own pull
request) and changes it in the places listed in section 11. It does not
describe how either component is built.

Open points are in section 10 and marked **(open)** where they appear.

## 1. Where the guard sits

One CSI controller pod per workload cluster, in the tenant's namespace of the
management cluster, created by the tenant operator:

```
provisioner, attacher, resizer sidecars ──► volume guard ──► proxmox-csi-plugin controller ──► Proxmox API
        (talk to the workload API)            (this contract)       (tenant's CSI token)
```

- The sidecars are given only the guard's socket. The plugin's socket is on a
  volume mounted into the guard and the plugin containers only.
- The guard holds no Proxmox credential and makes no Proxmox call.
- The operator configures the guard with: tenant, cluster name and UID, the
  cluster's `controllerVMID`, the tenant's allowed storage IDs and the
  Proxmox nodes the cluster may use. When any of these changes the operator
  restarts the guard with the new values. A storage removed from the tenant
  takes no new volumes; existing volumes on it keep working.
- The operator sets `--timeout=30s` on every sidecar (section 4 depends on
  it).
- Each guard runs under its own service account. Admission limits that
  account to `Volume` objects whose `spec.clusterUID` is its cluster's
  (section 11).
- A tenant cannot reach the pod, its configuration or its Secrets (API
  contract, sections 5 and 9).

Three rules hold for every call:

- The guard **fails closed**: if it cannot decide, the call fails with a
  retryable error. CSI sidecars retry, so nothing is lost, only delayed.
- The guard is **never a pass-through**. A call, a capability or a parameter
  without a row in section 5 is answered `UNIMPLEMENTED` or refused,
  including calls added to CSI later.
- Everything in a call is the tenant's input. A tenant administers the
  workload cluster and can write any claim, class or `PersistentVolume`, so
  the guard trusts no name, size, parameter, context or node ID in it.

## 2. Ownership

A volume belongs to a cluster when its Proxmox name starts with
`vm-<controllerVMID>-`, with that cluster's `controllerVMID`. The guard reads
the name from the CSI volume ID. A call that names an existing volume is
refused with `PERMISSION_DENIED` unless:

- the volume ID parses (otherwise `INVALID_ARGUMENT`),
- the name carries the guard's own `controllerVMID`, and
- the storage in the ID is one of the tenant's.

This is what stops a hand-written `PersistentVolume` from reaching another
tenant's disk, or another cluster's disk of the same tenant. The Proxmox ACL
of the token stays the second line of defence. The format of the volume ID
is the plugin's **(open, point 1)**.

A `controllerVMID` is never given to a new cluster while a `Volume` object
that carries it exists. Otherwise a new cluster would own the retained
volumes of a deleted one.

## 3. The `Volume` object

One namespaced object per volume the guard has asked for or the operator has
found. It is the durable record of the reservation and what owners see (API
contract, section 8). Two writers, each with its own part:

| Part | Writer | Fields |
| --- | --- | --- |
| `spec` | the guard | `clusterName`, `clusterUID`, `controllerVMID`, `storage`, `sizeGiB` (what is asked for), `volumeID` (the CSI volume ID, set once the plugin has created the volume), `claim` (namespace and name of the claim in the workload cluster, for people), `lastAttemptTime` (the last `CreateVolume` the guard handled for it) |
| `status` | the operator | `grantedGiB`, `provisionedGiB` (as measured on Proxmox), `phase`, `reclaimPolicy` (last seen in the workload cluster), `conditions`, `observedGeneration` |

**Name:** `vm-<controllerVMID>-<CSI volume name>`, the name the disk has on
Proxmox, so a retried call finds its object and one name means one thing
everywhere. The guard accepts only CSI volume names of the form the
provisioner makes, `pvc-` and a UUID; anything else is `INVALID_ARGUMENT`.
Guard and operator select objects by `controllerVMID` and `clusterUID`,
never by cluster name: a name can be used again, a UID cannot.

**Conditions** (what the components act on; reasons are API):

| Type | True | False, with reason |
| --- | --- | --- |
| `Granted` | `spec.sizeGiB` is reserved; `grantedGiB` equals it | `QuotaExceeded` (does not fit), `TenantOverQuota` (the tenant is not `WithinQuota`), `ClusterDeleting` |
| `Ready` | the volume exists on Proxmox and is counted | `NotCreated`, `Deleting`, `MissingOnProxmox` |

A condition counts only when its `observedGeneration` is the object's
current generation.

**Phase** is a summary for people; no component acts on it.

| Phase | Meaning |
| --- | --- |
| `Pending` | asked for; not granted yet, or refused (see `Granted`) |
| `Granted` | reserved; not yet on Proxmox |
| `Bound` | on Proxmox and referenced by a persistent volume of its cluster |
| `Retained` | on Proxmox, referenced by nothing: its cluster is gone, or no persistent volume names it (reason `Unreferenced`) |
| `Deleting` | being removed from Proxmox |

Sizes are whole GiB, rounded up from the bytes the CSI call asks for.

The operator puts the finalizer `kurnik.run/proxmox-volume` on every
`Volume` and removes it only when the volume is confirmed absent from
Proxmox. The reservation of a tenant is always recomputed from its `Volume`
objects (the sum of `grantedGiB`), never kept as a running total, so a step
missed while the operator was down corrects itself.

## 4. The grant

The operator is the only writer of a tenant's reservation and decides the
`Volume` objects of a tenant one at a time (API contract, section 6).

- `Granted` becomes true when `spec.sizeGiB` fits what is left of `diskGiB`;
  `grantedGiB` is set to it.
- Otherwise `Granted` is false, and the message says how much was asked, how
  much is left and what to do.
- A larger `spec.sizeGiB` on a granted volume: `grantedGiB` follows if the
  difference fits; otherwise it stays, and `Granted` is false for the new
  generation.
- **A grant is for one size.** The operator keeps `grantedGiB` at the larger
  of `spec.sizeGiB` and `provisionedGiB`, and lowers it to that when it is
  higher. An expansion that was granted and then failed or was given up
  therefore returns its reservation.
- No volume of a cluster that is being deleted is granted.

The guard waits for a decision until one second before the deadline of the
CSI call, at most 20 seconds, and then fails the call with `UNAVAILABLE`.
The object stays and the retry finds it.

To keep a tenant from loading the management cluster with refusals, a
cluster may have at most 20 objects that are not granted; beyond that the
guard refuses without creating an object.

## 5. What the guard does with each CSI call

The guard handles one call per volume at a time; a second call for the same
volume is answered `ABORTED`, as CSI allows. It writes `Volume` objects with
a precondition on their version, and removes `secrets` from every call.

| Call | The guard |
| --- | --- |
| `CreateVolume` | Checks, in this order: the volume name (section 3); a `capacity_range` with `required_bytes` above zero (else `INVALID_ARGUMENT`); the storage is one of the tenant's; the parameters are on the allow-list (**open, point 2**); no content source (else `INVALID_ARGUMENT`); every topology requirement names a Proxmox node the cluster may use. Creates the `Volume` if it does not exist. If it exists with another `sizeGiB` and is granted or created: `ALREADY_EXISTS`. Writes `lastAttemptTime`, reads the object again, and forwards only when `Granted` is true **and** `grantedGiB` equals the request rounded up; the forwarded `capacity_range` is rewritten to exactly `grantedGiB`. On success writes `spec.volumeID`; if the plugin reports a larger size than granted, raises `spec.sizeGiB` to it so that it is counted. `Granted` false: answers `OUT_OF_RANGE` with the condition's message, which the provisioner shows as an event on the claim, and deletes the object so that a later retry asks again (**open, point 7**). No decision in time: `UNAVAILABLE` |
| `DeleteVolume` | Ownership. Forwards. On success deletes the `Volume` object. A volume ID with no object (already deleted) is forwarded all the same: delete is idempotent |
| `ControllerPublishVolume` | Ownership. The node ID must name a machine of the guard's own cluster (else `PERMISSION_DENIED`); the guard reads the cluster's machines for this. `volume_context` is held to the same allow-list as parameters. Then forwards |
| `ControllerUnpublishVolume` | Ownership, then forwards |
| `ControllerExpandVolume` | Ownership. Sets `spec.sizeGiB` to the request rounded up, but never below `status.provisionedGiB`. Forwards when `Granted` is true and `grantedGiB` equals it, with `capacity_range` rewritten as for create. `Granted` false: `OUT_OF_RANGE` with the condition's message. In that case and when no decision comes in time, the guard sets `spec.sizeGiB` back to `status.provisionedGiB`. A volume with no object (adopted a moment later by the operator, section 6): `UNAVAILABLE` |
| `ControllerModifyVolume` | Ownership and the parameter allow-list, then forwards |
| `ValidateVolumeCapabilities`, `ControllerGetVolume` | Ownership, then forwards |
| `ListVolumes` | Forwards and returns only the cluster's volumes |
| `GetCapacity` | Not offered: the free space of a shared storage is a fact about other tenants |
| `CreateSnapshot`, `DeleteSnapshot`, `ListSnapshots`, `GetSnapshot`, the group controller service | `UNIMPLEMENTED` (decision 0016) |
| `ControllerGetCapabilities` | Returns only the capabilities that have a row above and that the plugin offers |
| Identity service, probes | Forwards |
| Anything else | `UNIMPLEMENTED` |

Every refusal by the guard is logged with tenant, cluster, call and reason,
and counted (section 9).

## 6. What the operator does besides granting

**Mirrors the workload cluster.** It watches the persistent volumes of each
workload cluster. A persistent volume is matched to a `Volume` by its volume
handle (`spec.volumeID`). The operator writes the reclaim policy into
`status.reclaimPolicy`; when several persistent volumes name one handle,
`Retain` wins. This is why deleting a cluster needs no call to the cluster
at that moment.

**Compares with Proxmox**, regularly and before the first grant after it
starts (so that a restored management cluster corrects its records before
it hands out space). Volumes named after a cluster's `controllerVMID` are
the truth:

| `Volume` object | On Proxmox | Persistent volume in the cluster | The operator |
| --- | --- | --- | --- |
| granted, no `volumeID` | absent | claim in `spec.claim` exists, or an attempt in the last 10 minutes | waits |
| granted, no `volumeID` | absent | claim gone and no attempt for 10 minutes | deletes the object; the reservation is released |
| not granted | absent | claim gone and no attempt for 10 minutes | deletes the object |
| any, no `volumeID` | present | any | writes nothing into `spec`; sets `provisionedGiB`; the guard's retry writes `volumeID` |
| none | present | any | creates the object (`Bound`, or `Retained` with reason `Unreferenced`), counts it even over quota, and raises an alert: only the guard should create volumes |
| created | present | present | `Bound` |
| created | present | absent for 10 minutes, cluster alive | `Retained` with reason `Unreferenced`; an owner can delete it. Back to `Bound` if a persistent volume names it again |
| created | absent in two comparisons in a row | any | `Ready` false with `MissingOnProxmox`, an alert, then the object is deleted and the reservation released |

**Deleting a cluster.** The operator holds the finalizer
`kurnik.run/volumes` on every `Cluster`. The order is:

1. The deletion is admitted (API contract, section 9: refused while volumes
   would be retained, unless the annotation is set). From now on no volume
   of the cluster is granted. Attach and detach keep working.
2. Cluster API deletes the machines. If destroying a VM on Proxmox also
   removes a disk that is attached to it but named after another VMID, the
   operator must first detach the cluster's volumes from each machine, held
   by a Cluster API pre-terminate hook on the machine **(open, point 3)**.
3. When no machine of the cluster is left, the operator stops the cluster's
   CSI controller pod, the guard with it. Nothing can create or delete a
   volume of the cluster any more except the operator.
4. The operator deletes on Proxmox every volume whose last seen policy is
   `Delete` and marks the others `Retained`. A volume whose policy was never
   seen is retained: losing data is worse than keeping it.
5. The operator removes its finalizer. Retained volumes stay reserved.

Volumes are deleted **after** the machines, because a disk attached to a
running VM cannot be removed.

**Deleting a retained volume.** Owners may delete a `Volume` only when it is
`Retained` (admission, section 11). The operator then checks that the disk
is attached to no VM (if it is, it waits and says so in `Ready`), deletes it
on Proxmox with the tenant's CSI token and removes the finalizer.

**Releases** the reservation of a volume only when the volume is confirmed
gone from Proxmox.

`Volume` objects that are not yet on Proxmox do not block the deletion of a
tenant; every other `Volume` does.

## 7. Failure behaviour

| What fails | Effect |
| --- | --- |
| The operator is down | New volumes and expansions wait and are retried. Attach, detach and delete keep working: they need no grant |
| The guard restarts between grant and creation | The retried `CreateVolume` finds the granted object and continues; the plugin's create is idempotent by name |
| The plugin creates the volume but the guard cannot write `volumeID` | The call fails as retryable and the retry writes it; meanwhile the operator's comparison finds the volume and counts it |
| Storage or Proxmox is down for a long time during a create | The object stays as long as its claim exists (section 6), so the reservation is not given to another claim under a create in flight |
| The management cluster's API is unreachable from the guard | Every call that needs a `Volume` object fails as retryable. Calls that need only ownership keep working |
| The workload cluster's API is unreachable | The sidecars stop; nothing reaches the guard. Reclaim policies stay as last seen |
| The management cluster is restored from a backup | The operator grants nothing until one comparison with Proxmox has finished |

## 8. The management cluster's own volumes

From the moment the management cluster is the cluster of the tenant `system`
(decision 0012), its CSI controller has a guard like any other. The
datastores of hosted control planes are its volumes and count against
`system`. When `system` has no disk left, a new hosted cluster cannot get
its datastore; the tenant operator reports this on the affected `Cluster`
entry in `Tenant.status.clusters` in words for the tenant ("the platform has
no room for this control plane; ask a platform administrator"), and on the
`system` tenant with the numbers.

## 9. Metrics

From the guard, with labels `tenant` and `workload_cluster`:
`kurnik_volume_guard_requests_total` (labels `call`, `result`:
`forwarded`, `refused_quota`, `refused_ownership`, `refused_parameter`,
`unavailable`) and `kurnik_volume_guard_grant_wait_seconds`. From the
operator: `kurnik_tenant_volumes` (labels `tenant`, `phase`) and
`kurnik_tenant_unknown_volumes_total` for volumes found on Proxmox without an
object.

## 10. Open points

| # | Point | Settled by |
| --- | --- | --- |
| 1 | The exact format of the plugin's volume ID and node ID, for shared and for local storage, and that the Proxmox name is always `vm-<controllerVMID>-<CSI volume name>` | S2 |
| 2 | The allow-list of StorageClass and VolumeAttributesClass parameters and of `volume_context` keys (replication, for one, needs privileges the tenant's token must not have) | S2, S3 |
| 3 | Whether destroying a VM removes an attached disk named after another VMID, and so whether volumes must be detached before machines are deleted | S2 |
| 4 | Whether the plugin's size on Proxmox always equals the CSI request rounded up to GiB | S2 |
| 5 | Attaching a `Retained` volume to a new cluster (not in 0.1): the path that would be needed | after 0.1 |
| 6 | Whether the upstream ownership option (planned contribution, spec section 2.2) replaces section 2 here or stays behind it | team 3, when upstream answers |
| 7 | How the provisioner and the resizer react to `OUT_OF_RANGE` for a quota refusal (shown on the claim, retried slowly, the user can lower the request), compared with `RESOURCE_EXHAUSTED`, which the provisioner may take as a reason to reschedule the pod. Also the sidecars' default timeouts | S2 |
| 8 | Which of `ListVolumes` and `ControllerGetVolume` the plugin offers | S2 |

## 11. What this changes in the other drafts

The kurnik.run API contract (`kurnik-api.md`):

- **Section 4.** A `controllerVMID` is not reissued while a `Volume` carries
  it.
- **Sections 5 and 8.** Volumes of a deleted cluster are removed after its
  machines are gone, not before (section 6 here).
- **Section 6.** The guard does not ask the operator in a call; it writes a
  `Volume` and waits for the condition `Granted`.
- **Section 8.** Objects exist from the request on, and for volumes the
  operator finds. Phases are those of section 3. The volume is named by
  `spec.volumeID` (the CSI ID) and the object's name (the Proxmox name);
  `status.proxmoxVolume` goes. When a cluster's API cannot be reached, the
  last reclaim policy seen decides, and a volume whose policy was never seen
  is retained.
- **Section 9.** New rules for `Volume`: an owner may only delete, and only
  a `Retained` volume; each guard's service account may write only objects
  with its own `clusterUID`; only the operator writes `status`.

The cluster class contract (`cluster-classes.md`), section 8: the same
change of order, and of the rule for a cluster whose API cannot be reached.
