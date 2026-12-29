# Contract: what the web console reads and writes

Status: **draft**. Owner: team 4 (the console is its consumer). Providers:
team 2 (tenant operator, webhooks, RBAC) and team 1 (cluster classes).
Becomes binding when the leads of teams 1, 2 and 4 approve it; the product
owner approves it too, because it adds to a public API and widens what a
tenant owner can read ([AGENTS.md](../../AGENTS.md)). Follows
[decision 0024](../decisions/0024-console-built-alongside-0.1.md) and spec
section 13a.

The console ships in 0.2. This contract fixes, already in 0.1, everything
the console needs from the management cluster's API, so that the console is
built in parallel and 0.2 needs no migration. Sections 4 and 5 are the work
0.1 has to do for it (work packages W25 and W8); section 9 records what
the product owner decided.

## 1. Rules

1. The console is a client of the management cluster's Kubernetes API and
   nothing else. It signs the user in through OIDC as a public client with
   PKCE and calls the API with the user's own token. It keeps no state,
   holds no credential of its own and has no privilege a user lacks with
   `kubectl`. The console in the management cluster does so
   ([decision 0048](../decisions/0048-console-sign-in.md)); `kurnik console`
   on a user's own machine uses their kubeconfig instead.
2. Everything the console shows is in an object's `spec`, `status`,
   conditions, events or admission responses. Nothing only in logs or
   metrics (spec 13a). The exception is what managed monitoring is for, a
   tenant's alerts and a cluster's load, which the console reads through the Kubernetes API too
   ([monitoring contract](monitoring.md), section 8).
3. The console writes only the objects and fields in section 2. Every write
   is the same object a GitOps repository would hold, and the console shows
   it to the user before it is sent.
4. The console never computes a rule the platform enforces (quota, allowed
   classes, versions, storage). It sends the object with a server-side dry
   run and shows what the platform answers (section 5).
5. A field, condition type, reason or annotation this contract lists is not
   renamed or removed without changing this contract first.

## 2. What the console writes

| Who | Object | Fields |
| --- | --- | --- |
| Tenant owner | `Cluster` (`cluster.x-k8s.io/v1beta2`) in `tenant-<tenant>`: create, update, delete | `metadata.name`; `spec.topology.classRef.name`; `spec.topology.classRef.namespace`, always `kurnik-system`; `spec.topology.version`; `spec.topology.controlPlane.replicas` and variable `controlPlaneSize`, neither for a class `hosted-*`; variable `nodeOS` ([decision 0036](../decisions/0036-node-os-variable.md)); `spec.topology.workers.machineDeployments[]`: `class`, `name`, `replicas`, the autoscaler annotations `cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size` and `-max-size`, the override of `workerSize`; to delete a cluster with volumes to keep (reasons `RetainedVolumes` and `VolumesUnknown`), the annotation `kurnik.run/allow-delete-with-retained-volumes`; to restore a cluster, the annotations `kurnik.run/etcd-restore-snapshot` and `kurnik.run/etcd-restore-confirm`, and to change its backup schedule `kurnik.run/etcd-backup-every-hours` and `kurnik.run/etcd-backup-keep` ([decision 0039](../decisions/0039-workload-etcd-backup.md)) |
| Tenant owner | `RetainedVolume` (`kurnik.run/v1alpha1`) in `tenant-<tenant>`: update, delete ([decision 0045](../decisions/0045-retained-volumes.md)) | `spec.clusterName` |
| Tenant owner | `AlertReceiver` (`kurnik.run/v1alpha1`) in `tenant-<tenant>`: create, update, delete ([decision 0047](../decisions/0047-tenants-choose-alert-receivers.md)) | the whole `spec` when it is made; later the annotation `kurnik.run/test-alert` |
| Platform administrator | `Tenant` (`kurnik.run/v1alpha1`) | the whole `spec` |
| Platform administrator | `ProxmoxEnvironment` | nothing in the first console; read only |

The console never writes the variable `kurnik`, another annotation `kurnik.run/*`,
a provider object (`ProxmoxCluster`, `ProxmoxMachine`, templates) or a
`MachineDeployment` directly. The admission webhook already refuses most of
this from a tenant owner; the console does not offer it.

## 3. What the console reads today

| Screen | Object and fields | Who can read it on main |
| --- | --- | --- |
| Cluster list and detail | `Cluster` spec and `status.conditions`; annotations `kurnik.run/granted`, `kurnik.run/reserved`, `kurnik.run/refused` | owners, administrators |
| Node pools | `MachineDeployment` `status.replicas`, `status.readyReplicas`, `status.conditions` | owners, administrators |
| Nodes | `Machine` `status.nodeRef`, `status.phase`, `status.conditions`, `spec.infrastructureRef` | owners, administrators |
| Problems, history | `Event`s on the `Cluster` and its machines, with the operator's reasons | owners, administrators |
| Backups | `EtcdSnapshot` spec; the `Cluster`'s condition `EtcdBackup` ([decision 0039](../decisions/0039-workload-etcd-backup.md)) | owners, administrators |
| Retained volumes | `RetainedVolume` spec; `status.fromClusterName`, `claimNamespace`, `claimName`, `sizeGiB`, `clusterName`, `releasingSince`, whether `proxmoxNode` is set, `persistentVolume.name` and `.nodeStageSecret`, condition `Ready` | owners, administrators |
| Where alerts are sent | `AlertReceiver` spec; the annotation `kurnik.run/test-alert`, `status.usedGeneration`, `status.lastTest`, conditions `Ready` and `TestDelivered` ([monitoring contract](monitoring.md), section 7b) | owners, administrators |
| Alerts, load | `GET` on `tenants/<tenant>/prometheus/api/v1/alerts` of `monitoring.kurnik.run` ([monitoring contract](monitoring.md), section 8): those whose `state` is `firing`, with `activeAt`, the labels `alertname`, `severity` and `cluster` and the annotation `summary` (or `description`); and on a cluster's page `query`, to see whether the cluster's series `up` arrive and how full its volumes are (`kubelet_volume_stats_*`), and `query_range` for the last day of its nodes' load (`node_cpu_seconds_total`, `node_memory_*`); 404 means that managed monitoring is not installed or off | owners, administrators |
| Tenant | `Tenant` spec, `status.conditions`, `status.namespace`, `status.proxmox` | administrators (owners with C4) |
| Environment | `ProxmoxEnvironment` spec, `status.proxmoxVersion`, `status.nodes`, conditions | administrators |

Tenant owners do not see VMIDs or Proxmox node names: they cannot read
`ProxmoxMachine`, and a `Machine`'s `providerID` holds the VM's SMBIOS UUID,
not its VMID. Administrators read `ProxmoxMachine` for diagnostics.

## 4. Additions to the API (team 2 unless stated)

C1 to C5 and C7 add fields or objects and change no behaviour. C6 changes
admission (section 5).

**C1 `Tenant.status.usage`.** What the tenant has reserved and what runs,
with the Proxmox keys of `spec.quota` (not its `metrics` part, decision 0031):

```yaml
status:
  usage:
    reserved: { vcpus: 106, memoryGiB: 212, diskGiB: 1600, clusters: 3 }  # sum of kurnik.run/reserved of the granted clusters
    measured: { vcpus: 44, memoryGiB: 88, diskGiB: 720 }                  # what runs on Proxmox (spec 3.3, item 5)
    measuredTime: "2026-12-16T14:05:00Z"
    formerStoragesGiB: 0                                                  # volumes on storages the tenant no longer has (decision 0045)
    retainedVolumesGiB: 120                                               # of measured: the tenant's RetainedVolumes (decision 0045)
```

`reserved` is the number the grant and admission decide with. A failed
measurement sets the condition `UsageMeasured` to `False`. The condition
`VolumesAccounted` is `False` when Proxmox has volumes that kurnik cannot assign,
or when it could not look.

**C2 `Tenant.status.clusters`, filled.** The field is declared and never
written today. Each entry gets:

```yaml
- name: prod
  class: standard-v0.5.0
  newerClass: standard-v0.6.0           # the newest installed release of the class; absent when the cluster has it, or the class has no releases
  granted: false                        # reserved is absent until the grant
  reason: OverQuota                     # why the cluster still waits for its grant; empty once granted
  message: Cluster "prod" needs ...     # conventions section 7
```

`reason` and `message` describe only a cluster that waits for its grant. A
granted cluster carries none: a growth over the quota is refused at
admission (C6, section 5), so the refusal goes to whoever applied it and
nothing is stored. Owners read this only with C4; without it they have the
annotation `kurnik.run/refused`, removed at the grant, and the Warning
event.

**C3 `ProxmoxEnvironment.status.nodeResources`.** A new list next to
`status.nodes` (which stays a list of names, read by the controllers):

```yaml
status:
  nodeResources:
    - name: pve1
      online: true
      vcpus: 64
      memoryGiB: 256
      allocatedVCPUs: 40        # by VMs of this installation, from /cluster/resources?type=vm
      allocatedMemoryGiB: 168
```

Read from `/cluster/resources?type=node` and `?type=vm`. For administrators
only; it names no tenant.

**C4 Owners read their own `Tenant`.** `Tenant` is cluster-scoped and the
owner `Role` is namespaced, so owners cannot read it today. The operator
creates per tenant a `ClusterRole` `kurnik:tenant-reader:<tenant>` with
`get`, `list`, `watch` on `tenants` and `resourceNames: [<tenant>]`, and a
`ClusterRoleBinding` of the same name to `spec.owners`; both carry an owner
reference to the `Tenant` and go with it. `list` and `watch` work only with
`fieldSelector=metadata.name=<tenant>`, so the console asks that way.

What owners gain: their tenant's whole `spec` (quota, network, storage,
owners), `status.conditions`, `status.namespace`, `status.proxmox` (Proxmox
user, pool, vnet, VMID ranges), `status.clusters` and `status.usage`. So a
message on a `Tenant` no longer names another tenant: conventions section 7
changes with this contract. Widens what a tenant can read: approved by the product owner on
2026-12-16.

**C5 Offered classes and versions (team 1, with team 2).** The console and
the webhook (spec 3.3, item 2) need one list of the classes and Kubernetes
versions a release offers. Agreed (teams 1, 2 and 4):

- every `ClusterClass` in `kurnik-system` carries the labels
  `kurnik.run/class-family` (`standard`, `standard-ha`, `hosted`) and
  `kurnik.run/release`, and the annotation `kurnik.run/kubernetes-versions`
  (comma-separated, recommended first);
- tenant owners may `get`, `list`, `watch` `clusterclasses` in
  `kurnik-system` (approved, as C4);
- the webhook refuses a version not in the class's list when the version or
  the class changes; an update that keeps both is not checked, so a cluster
  on a version a newer release dropped can still be scaled;
- the console reads the size limits for its forms from the class's variable
  schema (`controlPlaneSize`, `workerSize`), and the operating systems to
  choose from from the `enum` of `nodeOS`; a class without it has only Ubuntu.

Implemented: the refusals start with `[UnsupportedVersion]`, or
`[ClassNotFound]` when the class does not exist in `kurnik-system`. A class
without the annotation offers any version.

**C7 Access to a workload cluster.** Spec 8 decides OIDC through class
variables, with the admin kubeconfig for break-glass only. Owners cannot
read Secrets, and `<cluster>-ca` holds the CA key next to its certificate.
So the operator writes a `ConfigMap` `<cluster>-access` in the tenant
namespace with the API address, the CA certificate (never the key) and the
OIDC issuer and client ID of the cluster, and the owner `Role` may read it.
The console and the CLI build a kubeconfig from it.

Decided by the product owner on 2026-12-16: the operator fills the class
variable `oidc` from the installation's identity provider, and the owners'
group gets `cluster-admin` in the workload cluster. The classes carry the
variable `oidc`.

Implemented ([decision 0025](../decisions/0025-oidc-for-workload-clusters.md)):
the keys of `<cluster>-access` are `server`, `ca.crt`, `oidcIssuerURL`,
`oidcClientID`, `oidcCA` and `oidcScopes`. The `oidc*` keys are there only when
the cluster trusts a provider: `oidcCA` when the provider's certificate is not
from a public authority, `oidcScopes` (separated by spaces) when the platform
set the provider. Without `oidcScopes`, ask for `email groups`. From `standard-v0.7.0` and
`hosted-v0.3.0` on, the variable `oidc` has `maxTokenLifetimeMinutes` (5 to
1440; without it 1440 counts). With the installation's issuer an owner cannot
change it or the client ID; the refusal starts with `[IdentityProvider]`. User
and group names in a workload cluster are prefixed with `oidc:`. Owners read
every ConfigMap in their namespace, so no ConfigMap there may hold a secret.
A cluster can set its own `oidc`; the console marks an issuer in
`<cluster>-access` that is not the installation's.

## 5. Quota answered by the API server

The console asks before it writes: it sends the `Cluster` with
`dryRun=All` and shows the warnings or the refusal it gets back.

A class release also lists the releases a running cluster may move from, in the
annotation `kurnik.run/moves-from` (comma-separated; missing means none). While
a cluster moves it has the annotation `kurnik.run/class-move` (JSON: `from`,
`to`, `phase`, `since`) and the condition `ClassMove`, whose message says what
the move is doing or waiting for; both go when it is done. Refusals start with
`[ClassChange]` ([decision 0038](../decisions/0038-class-moves.md)).

To restore a cluster, the console sends the annotation
`kurnik.run/etcd-restore-snapshot` alone as a dry run. The webhook refuses with
`[EtcdRestore]`. When a confirmation is all that is missing, the refusal says
what would be lost and ends with a sentence that starts with
`To confirm, set annotation`; the console and `kurnik cluster restore` tell it
from other refusals by these words. The console shows the text and, once the
user has typed the cluster's name, sends both annotations in one edit. A
restore under way has the annotation `kurnik.run/etcd-restore-state` (JSON:
`snapshot`, `phase`, `again` and others) and the condition `EtcdRestore`.
Removing the first annotation cancels a restore that has changed nothing yet.

**C6 Quota at admission (team 2, W8).**

- **Create** keeps today's behaviour: an over-quota `Cluster` is admitted,
  paused and granted when quota frees up, so a GitOps apply waits instead of
  failing. The webhook adds an admission warning with what the cluster
  reserves and what the tenant has left, and one that says the cluster will
  wait when it does not fit. A dry run returns both. When as many clusters
  as twice the tenant's `quota.clusters`, and at least 10, wait already, one
  more is refused with `[TooManyWaiting]` (decided by the product owner on
  2026-12-22).
- **Growth** of a granted cluster (more replicas, a larger maximum, a larger
  size, more pools) is refused at admission when the tenant's reserved total
  plus the growth exceeds the quota, with the message of conventions
  section 7. Today growth is never checked (PoC report, finding 6). When it
  fits, the mutating webhook raises the cluster's `kurnik.run/reserved` in
  the same request.
  Growth counts per part, the control plane and each pool by name: machines
  of a removed, shrunk or resized pool run on until they are deleted, so a
  new or larger pool comes on top of what the cluster already reserves, even
  when its largest size stays the same (decided by the product owner on
  2026-12-21). A pool that leaves its replicas unset counts at least the
  replicas its `MachineDeployment` has, which can be above its autoscaler
  maximum. Until Cluster API has handled the cluster's last change that
  number is not final, and growth is refused with `[ChangePending]`; the
  same request can be decided seconds later.
- **Everything else is allowed:** deletion, a change that raises no
  part of the cluster (a shrink, also after an administrator lowered the
  quota), and changes by platform controllers, exempted by `matchConditions`
  as the pause webhook already does.
- **Shrinks:** the operator lowers `kurnik.run/reserved` once the
  `MachineDeployment`s have reached the smaller size and the machines beyond
  it are gone, not at admission.
- **The race:** two growths admitted at the same moment may each fit and
  together exceed the quota. This is accepted and bounded (decided by the
  product owner on 2026-12-16): the operator sums `kurnik.run/reserved`
  again on every change, sets `WithinQuota` to `False` on the `Tenant` while
  the sum is over, and admission refuses every further growth of that tenant
  until it is under again. The user docs on quota (W18) and spec 3.3 say so.
- Spec 3.3 item 1 keeps its scope: the same check also runs on
  `MachineDeployment` and `MachinePool`, which the console never writes.
- Every warning and refusal starts with its stable reason in brackets, for
  example `[OverQuota]`, so a console can tell them apart and translate
  them (section 6).
- The webhook declares `sideEffects: None`, so a dry run reaches it.

**C8 Hosted clusters (team 1, with team 2).** Spec 4a charges a hosted
cluster a fixed amount for its control plane: 1 vCPU, 2 GiB and 10 GiB per
cluster (decision 0037), where every other class is charged `replicas + 1`
control-plane VMs. `worstCase` counts it for classes named `hosted-*`. The console shows it through the warnings of C6.

## 6. Messages and localisation

The console is written in English and is localisable: every string of the
console is in a message catalogue, English is the source.

Messages from the platform (admission warnings and refusals, conditions,
events, `Tenant.status.clusters[].message`) are English. A localised console
translates a message by its stable reason when it has a translation and
shows the English text otherwise. So every refusal and condition the
console shows has a reason (conventions section 2), and a message that
carries numbers has them in a fixed order that a translation can reuse.

## 7. Developing the console without Proxmox

- **Fixtures**: a set of `Tenant`, `ProxmoxEnvironment`, `Cluster`,
  `MachineDeployment`, `Machine` and `Event` objects with filled statuses,
  applied to a kind cluster that has the CRDs of kurnik and Cluster API.
  Owned by team 4, kept in step with this contract.
- **Live clusters** without Proxmox: Cluster API's Docker provider (CAPD)
  in the same kind cluster, with a test class shaped like `standard`.
- CI for the console uses only these; the Proxmox lab is used for the
  release run.

## 8. Order

| Item | Work package | Phase |
| --- | --- | --- |
| C1, C2, C3, C4, C7 | W25 (new, team 2) | P2 |
| C6 | W8 | P2 |
| C5 | W5 with W8 | P2 |
| C8 | W13 | P4 |
| Headlamp plugin skeleton, fixtures, read-only screens | W26 (new, team 4) | from now, ships in 0.2 |

## 9. Decisions of the product owner

Decided on 2026-12-16 by the product owner: tenant owners may read their own
`Tenant` and the `ClusterClass`es in `kurnik-system` (C4, C5); OIDC for
workload clusters as in C7; the bounded race of concurrent growths (C6),
documented; Headlamp as the base of the console (decision 0024). The
contract becomes binding when the leads of teams 1, 2 and 4 approve it.
