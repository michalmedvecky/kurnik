# Contract: the volume guard and the tenant operator

Status: **draft**. Not approved, and not to be approved as binding before the
spikes S2 and S3 have reported. Owner: team 3. Consumer and co-author:
team 2. Needed before work package W23 starts ([plan](../plan.md)).

The volume guard is the small CSI proxy of decision
[0011](../decisions/0011-volume-guard.md). This contract fixes what it does
with each CSI call, how it and the tenant operator share the disk reservation
through `Volume` objects, and who cleans up. It completes sections 6 and 8 of
the [kurnik.run API contract](kurnik-api.md). It does not describe how either
component is built.

Open points are in section 9 and marked **(open)** where they appear.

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
- The guard is configured by the operator with: tenant, cluster, the
  cluster's `controllerVmID`, and the tenant's allowed storage IDs.
- A tenant cannot reach the pod, its configuration or its Secrets (API
  contract, sections 5 and 9).

The guard **fails closed**: if it cannot decide, the call fails with a
retryable error. CSI sidecars retry, so nothing is lost, only delayed.

## 2. Ownership

A volume belongs to a cluster when its Proxmox name starts with
`vm-<controllerVmID>-`, with that cluster's `controllerVmID`. The guard reads
the name from the CSI volume ID. Every call that names an existing volume is
refused unless the volume belongs to the guard's own cluster.

This is what stops a hand-written `PersistentVolume` from reaching another
tenant's disk, or another cluster's disk of the same tenant. The Proxmox ACL
of the token stays the second line of defence. The format of the volume ID
is the plugin's **(open, point 1)**.

## 3. The `Volume` object

One namespaced object per volume the guard has asked for. It is the durable
record of the reservation and what owners see (API contract, section 8).
Two writers, each with its own part:

| Part | Writer | Fields |
| --- | --- | --- |
| `spec` | the guard | `cluster`, `storage`, `sizeGiB` (what is asked for), `volumeID` (set once the plugin has created the volume), `claim` (namespace and name of the claim in the workload cluster, for people) |
| `status` | the operator | `grantedGiB`, `phase`, `reclaimPolicy` (last seen in the workload cluster), `conditions` |

Name: `<cluster>-<CSI volume name>`. The CSI volume name is the one the
provisioner sends (`pvc-<uid>`), so a retried call finds its object.

Phases:

| Phase | Meaning |
| --- | --- |
| `Pending` | asked for, not yet decided |
| `Granted` | fits the quota; the reservation includes it; the guard may create it |
| `Refused` | does not fit; the condition gives the numbers |
| `Bound` | exists on Proxmox and is used by its cluster |
| `Retained` | exists on Proxmox, its cluster is gone or has released it and its policy keeps it |
| `Deleting` | being removed from Proxmox |

Sizes are whole GiB, rounded up from the bytes the CSI call asks for.

## 4. The grant

The operator is the only writer of a tenant's reservation and decides the
`Volume` objects of a tenant one at a time (API contract, section 6).

- `Pending` to `Granted`: `sizeGiB` fits what is left of `diskGiB`; the
  reservation grows by it.
- `Pending` to `Refused`: it does not fit, or the tenant is not
  `WithinQuota`. The condition says how much was asked, how much is left and
  what to do.
- A larger `spec.sizeGiB` on a granted volume: `grantedGiB` follows if the
  difference fits; otherwise it stays and a condition says why.
- A smaller `spec.sizeGiB` is ignored: volumes do not shrink.

The operator decides within seconds. The guard waits up to 20 seconds for a
decision and otherwise fails the call as retryable; the object stays and the
retry finds it.

## 5. What the guard does with each CSI call

| Call | The guard |
| --- | --- |
| `CreateVolume` | Refuses a storage outside the tenant's list, parameters outside the allow-list (**open, point 2**) and any content source (clone, restore). Creates the `Volume` if it does not exist. `Granted`: forwards; on success writes `spec.volumeID`. `Refused`: answers `RESOURCE_EXHAUSTED` with the condition's message, which the provisioner shows as an event on the claim, and deletes the object so that a later retry asks again. No decision in time: `UNAVAILABLE` |
| `DeleteVolume` | Ownership. Forwards. On success deletes the `Volume` object. A volume that is not the cluster's: `FAILED_PRECONDITION`, nothing forwarded |
| `ControllerPublishVolume`, `ControllerUnpublishVolume` | Ownership, then forwards. Which VM a volume may be attached to is left to the token's ACL: only VMs in the tenant's pool |
| `ControllerExpandVolume` | Ownership. Raises `spec.sizeGiB`; forwards when `grantedGiB` has followed; otherwise `RESOURCE_EXHAUSTED` with the condition's message, and sets `spec.sizeGiB` back |
| `ControllerModifyVolume` | Ownership and the parameter allow-list, then forwards |
| `ValidateVolumeCapabilities`, `ControllerGetVolume` | Ownership, then forwards |
| `ListVolumes` | Forwards and returns only the cluster's volumes |
| `GetCapacity` | Forwards for the tenant's storage IDs only |
| `CreateSnapshot`, `DeleteSnapshot`, `ListSnapshots` | `UNIMPLEMENTED` (decision 0016) |
| `ControllerGetCapabilities` | Forwards and removes snapshot and clone capabilities |
| Identity service, probes | Forwards |

Every refusal by the guard is logged with tenant, cluster, call and reason,
and counted (section 8).

## 6. What the operator does besides granting

- **Mirrors the reclaim policy.** It watches the persistent volumes of each
  workload cluster and writes the policy of each into
  `status.reclaimPolicy`. This is why deleting a cluster needs no call to the
  cluster at that moment.
- **Compares with Proxmox.** Volumes named after a cluster's `controllerVmID`
  are the truth. A volume on Proxmox with no object gets one (`Bound`, or
  `Retained` if nothing uses it) and is counted; it is also an alert, because
  only the guard should create volumes. An object `Granted` for an hour with
  no volume on Proxmox and no persistent volume in the cluster is deleted
  and its reservation released (a claim that was withdrawn mid-way).
- **Cluster deletion.** After the cluster's machines are gone the operator
  deletes on Proxmox every volume whose last seen policy is `Delete`, and
  marks the others `Retained`. A volume whose policy was never seen is
  retained: losing data is worse than keeping it. The admission rule "refused
  while the cluster has volumes that would be retained" reads these objects.
  Whether Proxmox leaves a foreign-named disk alone when the VM it is
  attached to is destroyed decides whether the operator must detach first
  **(open, point 3)**.
- **Deleting a retained volume.** When an owner deletes a `Retained`
  `Volume`, the operator deletes the volume on Proxmox with the tenant's CSI
  token, then lets the object go and releases the reservation. Deleting an
  object in any other phase is refused: a volume in use is deleted through
  its claim.
- **Releases** the reservation only when the volume is confirmed gone from
  Proxmox.

## 7. Failure behaviour

| What fails | Effect |
| --- | --- |
| The operator is down | New volumes and expansions wait and are retried. Attach, detach and delete keep working: they need no grant |
| The guard restarts between grant and creation | The retried `CreateVolume` finds the `Granted` object and continues; the plugin's create is idempotent by name |
| The plugin creates the volume but the guard cannot write `volumeID` | The retry writes it; meanwhile the operator's comparison with Proxmox finds the volume |
| The management cluster's API is unreachable from the guard | Every call that needs a `Volume` object fails as retryable. Calls that need only ownership keep working |
| The workload cluster's API is unreachable | The sidecars stop; nothing reaches the guard. Reclaim policies stay as last seen |

## 8. Metrics

From the guard, with labels `tenant` and `cluster`:
`kurnik_volume_guard_requests_total` (labels `call`, `result`:
`forwarded`, `refused_quota`, `refused_ownership`, `refused_parameter`,
`unavailable`) and `kurnik_volume_guard_grant_wait_seconds`. From the
operator: `kurnik_tenant_volumes` (labels `tenant`, `phase`) and
`kurnik_tenant_unknown_volumes_total` for volumes found on Proxmox without an
object.

## 9. Open points

| # | Point | Settled by |
| --- | --- | --- |
| 1 | The exact format of the plugin's volume ID, for shared and for local storage, and that the Proxmox name is always `vm-<controllerVmID>-<CSI volume name>` | S2 |
| 2 | The allow-list of StorageClass and VolumeAttributesClass parameters (replication, for one, needs privileges the tenant's token must not have) | S2, S3 |
| 3 | Whether destroying a VM removes an attached disk named after another VMID, and so whether volumes must be detached before machines are deleted | S2 |
| 4 | Whether the plugin's size on Proxmox always equals the CSI request rounded up to GiB | S2 |
| 5 | Attaching a `Retained` volume to a new cluster (not in 0.1): the path that would be needed | after 0.1 |
| 6 | Whether the upstream ownership option (planned contribution, spec section 2.2) replaces section 2 here or stays behind it | team 3, when upstream answers |

## 10. What this changes in the kurnik.run API contract

Section 8 of that draft says that when a cluster's API cannot be reached all
its volumes are retained. With the mirrored reclaim policy of section 6 here,
the rule becomes: the last policy seen decides, and a volume whose policy was
never seen is retained. That draft is updated in its own pull request.
