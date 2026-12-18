# Contract: cluster classes

Status: **draft**. Not approved, and not to be approved as binding before the
spikes S3a and S1 have reported. Owner: team 1. Consumers: teams 2, 3, 4.
Becomes binding when the leads of the consuming teams approve it; the
product owner approves it too, because the variables are what users type
([AGENTS.md](../../AGENTS.md)). Needed in P1 ([plan](../plan.md), section 3).

This contract fixes what a user may write in a `Cluster`, what the platform
supplies, and what every cluster of a class is guaranteed to have. It follows
the [spec](../spec/spec.md), sections 3.2, 4, 4a, 5, 6, 7 and 8, and decisions
0010 to 0017. It does not describe how the classes are written.

Everything that a spike can still change is listed in section 11, and marked
**(open)** where it appears. Section 12 lists where this draft departs from
the spec's wording and needs the product owner.

## 1. The classes

All classes live in the namespace `kurnik-system` and are referenced from
tenant namespaces.

| Class | Control plane | Phase | For |
| --- | --- | --- | --- |
| `standard` | 1 or 3 VMs in the tenant's pool, kubeadm, kube-vip | P1 | the default; the management cluster until P3 |
| `standard-ha` | 3 VMs registered with Proxmox HA and spread over Proxmox nodes by affinity rules | P3 | clusters that must survive a host failure without waiting for a repair; the management cluster from P3 |
| `hosted` | pods in the management cluster (Kamaji), no control-plane VMs | P4 | small and cheap clusters |

Rules that hold for all of them:

- Node bootstrap is kubeadm; workers of every class use the same node images.
- Every class has exactly one worker class, `worker`.
- A class works with no variables set: `kubectl apply` of a `Cluster` with a
  class, a version and one node pool gives a working cluster (principle 2).
- No class puts a Proxmox credential into the cluster it creates.

**Names carry a release** (decision 0018). A class object is named
`<class>-v<release>`, for example `standard-v0.1.0`, where the release is the
kurnik release in which that class last changed. A released class object
never changes, and it is never removed while a cluster refers to it. A
platform upgrade adds new class objects only when a class changed, and
touches no existing cluster. A cluster moves to a newer class when its owner
changes `classRef`. A kurnik release accepts the classes of its own minor
line and of the minor line before it (for example 0.2.x accepts classes
named v0.2.* and v0.1.*); clusters on older classes keep running and can be
scaled and deleted, but must move before any other change of class or
version. This document says `standard`, `standard-ha` and `hosted` for the
three families.

## 2. What a user writes

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: prod
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.1.0, namespace: kurnik-system }
    version: v1.36.8
    controlPlane: { replicas: 3 }
    workers:
      machineDeployments:
        - class: worker
          name: general
          replicas: 3
```

**Allow-list.** The whole `Cluster` object is under an allow-list (see the
[kurnik.run API contract](kurnik-api.md), section 9). Within the topology a
user may set these fields and no others:

- `classRef`, `version`, `variables`;
- `controlPlane.replicas`;
- per node pool: `class`, `name`, `replicas`, the two autoscaler annotations
  (`cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size` and
  `-max-size`), `metadata.labels`, and `variables.overrides` for the
  variables marked "per pool" in section 3.

`spec.clusterNetwork` may set the pod and service ranges; the defaults are
`10.244.0.0/16` and `10.96.0.0/12`. They must not overlap the tenant's
network or the environment's reserved ranges, and cannot change later.

Replica rules:

| Field | Unset means | Allowed |
| --- | --- | --- |
| `controlPlane.replicas` | `standard`: 1. `standard-ha` and `hosted`: refused, it must be written (the platform does not rewrite a user's object to fill it in) | `standard`: 1 or 3; `standard-ha`: 3; `hosted`: 1 to 3 |
| pool `replicas`, no autoscaler annotations | 1 | 0 or more |
| pool `replicas`, with autoscaler annotations | the autoscaler decides | must be unset; minimum and maximum are integers, minimum not above maximum |

Labels a user sets on a node pool reach its Nodes only under the prefixes
Cluster API synchronises (for example `node.cluster.x-k8s.io/`).

## 3. Variables

All are optional.

| Variable | Type and default | Classes | Per pool | Meaning |
| --- | --- | --- | --- | --- |
| `controlPlaneSize` | `{vcpus: 2, memoryGiB: 4, diskGiB: 40}` | `standard`, `standard-ha` | | Size of each control-plane VM |
| `workerSize` | `{vcpus: 4, memoryGiB: 8, diskGiB: 60}` | all | yes | Size of each worker VM |
| `controlPlaneStorage` | the tenant's first storage ID | `standard`, `standard-ha` | | Proxmox storage for control-plane system disks. `standard-ha` is refused on storage that is not shared, because Proxmox HA cannot restart such a VM on another node |
| `workerStorage` | the tenant's first storage ID | all | yes | Proxmox storage for worker system disks |
| `zone` | none: any allowed Proxmox node | all | yes | Pin a node pool to one Proxmox node (one pool per zone is how a pool is spread, spec section 5) |
| `nodeOS` | `ubuntu` until Flatcar is the default (decision 0014) | all | | `ubuntu` or `flatcar` |
| `oidc` | none | all | | `{issuerURL, clientID, usernameClaim: sub, groupsClaim: groups}` for the API server |
| `loadBalancerAddressCount` | unset | all | | Unset: the cluster gets up to 4 addresses, as many as the tenant has free, possibly none. A number: exactly that many, or the cluster is refused. `0` is allowed |
| `networkMode` | `native` | all | | Cilium `native` routing or `tunnel` (spec section 7) |
| `registryMirror` | none | all | | Registry that containerd uses as a mirror, for offline sites |
| `sshAuthorizedKeys` | `[]` | all | | Keys for break-glass access to nodes. Empty means nobody can log in |
| `datastore` | `dedicated` | `hosted` | | `dedicated` etcd per cluster or `shared` |

Planned, not in this draft: node pool taints (needed by P4 for the pool that
carries hosted control planes, **open, point 2**) and a remote-write target
for metrics (spec section 9; it needs an agent in the add-on set and a way to
pass credentials, **open, point 8**).

Rules for variables:

- **Sizes come from `controlPlaneSize` and `workerSize` only.** The quota
  webhook computes a cluster's worst case from the defaulted values of these
  two variables, the replica counts and the autoscaler maximum (API contract,
  section 6). A class must not size a machine from anything else.
- **Rollout surge is fixed by the class**: one extra machine per node pool
  and one per control plane. Users cannot set a rollout strategy. The quota
  reserves the surge.
- A new variable is optional and has a default, or it is a breaking change.
- Removing or renaming a variable, or changing a default so that existing
  clusters roll, happens only in a new release of the class and is in the
  release notes.

## 4. Platform values

A class needs values that belong to the tenant, not to the user. They reach
the class under one reserved name, `kurnik`. Users never set it.

```yaml
kurnik:
  environmentName: main                  # region                           fixed
  proxmoxPool: kurnik-x7k2p-team-a       #                                  fixed
  vmidRange: { start: 104000, end: 104899 }  # for machines                 fixed
  controllerVMID: 104999                 # names this cluster's volumes; never a VM   fixed
  vnet: kta0a1                           #                                  fixed
  subnets:                               # a list, one IPv4 entry in 0.1     fixed
    - { gateway: 198.51.100.1, prefix: 24, nodeAddressPool: nodes }   # InClusterIPPool
  credentialsSecret: proxmox-capmox      # in the cluster's namespace       fixed
  controlPlaneEndpoint: 198.51.100.117   # claimed for this cluster         fixed
  loadBalancerAddresses: [198.51.100.200, 198.51.100.201]   #              in place
  dnsServers: [192.0.2.53]               #                                  in place
  allowedNodes: [pve1, pve2, pve3]       #                                  in place
  storage: [san, local-lvm]              # Proxmox storage IDs; the first is the default StorageClass   in place
```

- **Fixed** values never change during the life of a cluster.
- **In place** values can change when the tenant or the environment changes.
  A class must not use them where a change replaces machines: not in a
  machine template, not in bootstrap data. They may feed add-on values and
  placement of new machines only. Adding a Proxmox node must not roll a
  cluster.
- Team 2 owns the content, team 1 owns its use. A field is added only by
  changing this contract.

**Delivery** (decided by the product owner on 2026-12-10). The tenant
operator writes the values into the `Cluster` as the variable `kurnik`. (A Cluster API runtime extension that supplies them at
render time was considered and dropped: it would be a second mechanism and a
service on which every render of every cluster depends, and P1 already
writes the variable.) Consequences that classes and other teams rely on:

- A new `Cluster` is created paused (API contract, section 6). The operator
  grants its quota, claims its addresses in a controller (never in a
  webhook), writes `kurnik`, and unpauses. Until then the cluster does
  nothing and says why in a condition.
- `kurnik` is optional in the class's variable schema, because the object
  must be valid before the operator has written it. A class must be built so
  that a cluster without `kurnik` cannot produce a machine.
- The operator rewrites the variable when an in-place value changes.
- Admission refuses `kurnik` from anyone but the platform, also in
  `variables.overrides`. Sending the object back with the value the platform
  wrote is not a change and is accepted.
- The `Cluster` in the management cluster therefore differs from the one in
  git by `spec.paused`, one variable and one label. Server-side apply leaves
  fields it does not own alone; team 4 documents the settings for the common
  GitOps tools.
- Add-on values can read `kurnik` from the `Cluster`, which is how the
  Cilium address pool and the StorageClasses get their content (**open,
  point 3**).

## 5. Before the tenant operator exists (P1)

The operator, tenants and the webhooks arrive in P2 (decision 0012). In P1:

- `kurnik init`, and the end-to-end harness for test clusters, compute the
  platform values with team 2's library and write them as the variable
  `kurnik` before they create the `Cluster`, and place the add-on set in its
  namespace. There is no pause, no quota and no refusal of user mistakes.
- The cloud controller and the CSI controller of a cluster are applied by
  the same tools from manifests that team 3 supplies. For the management
  cluster they run in the management cluster itself.
- The guarantees of section 6 hold in P1 for clusters created this way; the
  rows "Credentials" and "Storage" are enforced by the platform only from P2.

## 6. What every cluster has

A cluster of any class, once it reports `Available`:

| Area | Guarantee |
| --- | --- |
| Conformance | passes the CNCF conformance suite for its version |
| Network | Cilium as CNI and kube-proxy replacement; LoadBalancer Services get addresses from `kurnik.loadBalancerAddresses`, announced on layer 2 |
| API server | one stable address; OIDC as configured; audit logging on; an admin kubeconfig in the tenant namespace for break-glass |
| Nodes | labels `topology.kubernetes.io/region` (the environment) and `topology.kubernetes.io/zone` (the Proxmox node); provider ID set; no SSH access unless keys were given |
| Storage | one StorageClass per ID in `kurnik.storage`, named after it, the first as default; volume expansion; no snapshots in 0.1 (decision 0016); a `ResourceQuota` on claims as an early, readable error (the enforcement is the volume guard) |
| Repair | a `MachineHealthCheck` replaces a node that stays unhealthy. Machines of a pool pinned to a `zone` whose Proxmox node is down are not replaced elsewhere; they return with the node or when the user changes the pool |
| Autoscaling | a node pool with the two autoscaler annotations scales between them, from zero too (how capacity is announced: **open, point 4**) |
| Metrics | metrics-server, node-exporter, kube-state-metrics |
| Hardening | kubeadm settings aligned with the CIS benchmark; Pod Security Admission `baseline` by default |
| Credentials | no Proxmox credential and no management cluster credential anywhere in the cluster |

A tenant who administers the cluster can remove what runs inside it. The
platform puts add-ons back on the next reconcile and promises nothing for a
cluster whose owner fights it.

## 7. Who runs what

| Component | Runs in | Deployed by | Manifests and versions |
| --- | --- | --- | --- |
| Cilium (with its LoadBalancer pool), CSI node plugin, StorageClasses, `ResourceQuota`, metrics-server, node-exporter, kube-state-metrics | the workload cluster | CAAPH, from the add-on set of the class release | team 1 (CSI node plugin: team 3) |
| kube-vip | control-plane VMs (`standard`, `standard-ha`) | the class | team 1 |
| cloud controller | the management cluster, tenant namespace | the tenant operator | team 3 |
| CSI controller with the volume guard | the management cluster, tenant namespace | the tenant operator | team 3 |
| cluster-autoscaler | the management cluster, tenant namespace | the tenant operator | team 1 |
| API server, controller manager, scheduler, datastore (`hosted`) | the management cluster, tenant namespace | Kamaji, from the class | team 1 |

A ClusterClass cannot create objects in the management cluster, so
everything per cluster on the management side has one deployer: the tenant
operator. The CSI controller and node plugin versions are pinned together by
the release.

**Add-on sets.** CAAPH's `HelmChartProxy` selects clusters only in its own
namespace and only by label, so a class in `kurnik-system` cannot install
anything by itself. Each class release therefore ships an add-on set (charts,
versions, value templates; team 1). The tenant operator places the sets of
all accepted class releases in every tenant namespace and labels each
`Cluster` with the set of its class release. Owners cannot set that label.

## 8. Lifecycle guarantees

- **Kubernetes upgrade**: change `topology.version` by one minor at most;
  control plane first, then node pools, by replacing machines. Versions a
  release accepts are in its compatibility matrix (**open, point 6**).
- **Node OS and add-on upgrade**: by moving to a new release of the class;
  machines are replaced, add-ons are upgraded by Helm.
- **Replacement, never patching**: no node is changed in place.
- **Delete**: nothing of the cluster is left on Proxmox, except volumes whose
  reclaim policy keeps them (the last policy the tenant operator saw
  decides; a volume whose policy it never saw is kept). Removing volumes
  after the machines are gone is the tenant operator's work, not the
  class's (API contract, section 8).

## 9. Node images

Team 1 builds them (`kurnik image`, W4); the classes find them by Proxmox
tags, so no template ID appears in a class.

- One template per Kubernetes patch version and node OS, in the environment's
  `templatePool`.
- Tags: `kurnik`, `k8s-<version>` (for example `k8s-v1.36.8`) and
  `os-<name>` (`os-ubuntu`, `os-flatcar`). Exactly one template may carry a
  given combination (**open, point 7**).
- An image contains the container images of its Kubernetes version, so a
  node needs a registry only for add-ons (spec section 10).

## 10. What a class may assume

From team 2: the platform values of section 4 are complete and valid before
any template is rendered; the Secret, address pool and vnet they name exist;
the worst case fits the quota. From team 3: CAPMOX with credentials per
cluster; several clusters sharing one VMID range and one address pool
(**open, point 5**); HA registration and affinity for `standard-ha`. From
team 4: `kurnik init` uses `standard` exactly as a tenant would.

## 11. Open points

| # | Point | Settled by |
| --- | --- | --- |
| 1 | A newer class is shown per cluster in `Tenant` status and counted in a metric (API contract, sections 4 and 10). Whether it is also a condition on the `Cluster` | teams 1 and 2, P1 |
| 2 | Node pool taints: the field and its limits. Needed by P4 at the latest | team 1, P1 |
| 3 | Whether CAAPH value templates can read the variable `kurnik` from the `Cluster` in the pinned versions, and whether Cluster API accepts a paused `Cluster` whose optional variable is still missing | S1 |
| 4 | Capacity for scale-from-zero: a class cannot annotate a node pool from `workerSize`. Either the platform writes the capacity annotations, or CAPMOX reports capacity in the template status (a planned upstream contribution) | S4 |
| 5 | CAPMOX with several clusters drawing VMIDs from one range and addresses from one `InClusterIPPool` at the same time | S3a |
| 6 | How a release publishes the Kubernetes versions it accepts, so that admission and users read the same list | teams 1, 2, 5, P1 |
| 7 | Tag names for templates, and whether CAPMOX's tag lookup is enough | S1 |
| 8 | Remote-write of metrics: which agent, and how credentials are passed | team 1, P1 |
| 9 | Default sizes of control plane and workers | S1 |
| 10 | Whether `sshAuthorizedKeys` can stay empty on Flatcar (the CAPMOX flavour asks for a key) | S7 |
| 11 | The fixed quota charge of a hosted control plane, and limits of the `shared` datastore | S6 |

## 12. Departures from the spec's wording

For the product owner to confirm or reject with this contract:

- Spec section 7 says the operator renders the Cilium address pool. Here the
  add-on set renders it from `kurnik.loadBalancerAddresses` in the `Cluster`,
  so that add-on values have one source.
- Platform values are written into the user's `Cluster` object (one
  variable, one label, `spec.paused` for a moment). The spec does not say
  how they travel; decided on 2026-12-10.
- `controlPlane.replicas` must be written for `standard-ha` and `hosted`.
- Spec section 5 says the class derives the capacity annotations from
  `workerSize`. A class cannot do that (point 4).
- Spec section 9 lists a remote-write URL as a class variable. It is planned
  but not in this draft (point 8).
