# Contract: cluster classes

Status: **draft**. Not approved. Owner: team 1. Consumers: teams 2, 3, 4.
Becomes binding when the leads of the consuming teams approve it; the
product owner approves it too, because the variables are what users type
([AGENTS.md](../../AGENTS.md)). Needed in P1 ([plan](../plan.md), section 3).

This contract fixes what a user may write in a `Cluster`, what the platform
fills in, and what every cluster of a class is guaranteed to have. It follows
the [spec](../spec/spec.md), sections 3.2, 4, 4a, 5, 6, 7 and 8, and decisions
0010 to 0017. It does not describe how the classes are written.

Everything that a spike can still change is listed in section 9, and marked
**(open)** where it appears.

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

How a class is named across releases is **(open, section 9, point 1)**.

## 2. What a user writes

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: prod
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard, namespace: kurnik-system }
    version: v1.36.8
    controlPlane: { replicas: 3 }
    workers:
      machineDeployments:
        - class: worker
          name: general
          replicas: 3
```

Fields of the topology that users may set: `classRef`, `version`,
`controlPlane.replicas`, `variables`, and per node pool `class`, `name`,
`replicas`, the two autoscaler annotations, `metadata.labels` and
`variables.overrides`. `spec.clusterNetwork` may set the pod and service
ranges; the defaults are `10.244.0.0/16` and `10.96.0.0/12`.

`controlPlane.replicas`: 1 or 3 for `standard`, 3 for `standard-ha`, 1 to 3
for `hosted` (pods, default 2).

## 3. Variables

All are optional.

| Variable | Type and default | Classes | Per pool | Meaning |
| --- | --- | --- | --- | --- |
| `controlPlaneSize` | `{vcpus: 2, memoryGiB: 4, diskGiB: 40}` | `standard`, `standard-ha` | | Size of each control-plane VM |
| `workerSize` | `{vcpus: 4, memoryGiB: 8, diskGiB: 60}` | all | yes | Size of each worker VM |
| `vmStorage` | the first ID of the tenant's `storage` | all | yes | Proxmox storage for the system disks; must be one of the tenant's |
| `zone` | none: any allowed Proxmox node | all | yes | Pin a node pool to one Proxmox node (one pool per zone is how a pool is spread, spec section 5) |
| `nodeOS` | `ubuntu` until Flatcar is the default (decision 0014) | all | | `ubuntu` or `flatcar` |
| `oidc` | none | all | | `{issuerURL, clientID, usernameClaim: sub, groupsClaim: groups}` for the API server |
| `loadBalancerAddresses` | `4` | all | | How many LoadBalancer addresses the cluster claims from the tenant (decision 0017); `0` is allowed |
| `networkMode` | `native` | all | | Cilium `native` routing or `tunnel` (spec section 7) |
| `registryMirror` | none | all | | Registry that containerd uses as a mirror, for offline sites |
| `metricsRemoteWriteURL` | none | all | | Where the cluster's metrics are sent |
| `sshAuthorizedKeys` | `[]` | all | | Keys for break-glass access to nodes. Empty means nobody can log in |
| `datastore` | `dedicated` | `hosted` | | `dedicated` etcd per cluster or `shared` |

Rules for variables:

- **Sizes come from `controlPlaneSize` and `workerSize` only.** The quota
  webhook computes a cluster's worst case from the defaulted values of these
  two variables, the replica counts and the autoscaler maximum (see the
  [kurnik.run API contract](kurnik-api.md), section 5). A class must not size
  a machine from anything else. The same values produce the capacity
  annotations for scale-from-zero.
- A new variable is optional and has a default, or it is a breaking change.
- Removing or renaming a variable, or changing a default so that existing
  clusters roll, happens only in a new release of the class and is in the
  release notes.

## 4. What the platform fills in

One reserved variable, `kurnik`, carries what the cluster needs from its
tenant. The tenant operator's mutating webhook sets it when the `Cluster` is
admitted; a user who sets or changes it is refused.

```yaml
- name: kurnik
  value:
    environment: dc1                       # region
    pool: kurnik-team-a
    vmidRange: { start: 104000, end: 104999 }
    vnet: kta0a1
    gateway: 198.51.100.1
    prefix: 24
    dnsServers: [192.0.2.53]
    allowedNodes: [pve1, pve2, pve3]
    credentialsSecret: proxmox-capmox      # in the cluster's namespace
    nodePool: nodes                        # InClusterIPPool for node addresses
    controlPlaneEndpoint: 198.51.100.117   # claimed for this cluster; for `hosted` from the environment's range
    loadBalancerAddresses: [198.51.100.200, 198.51.100.201, 198.51.100.202, 198.51.100.203]
    storageClasses: [san, local-lvm]       # the first is the default StorageClass
```

Team 2 owns the content, team 1 owns its use. A field is added to it only by
changing this contract.

## 5. What every cluster has

A cluster of any class, once it reports `Available`:

| Area | Guarantee |
| --- | --- |
| Conformance | passes the CNCF conformance suite for its version |
| Network | Cilium as CNI and kube-proxy replacement; LoadBalancer Services get addresses from the claimed set, announced on layer 2 |
| API server | one stable address; OIDC as configured; audit logging on; an admin kubeconfig in the tenant namespace for break-glass |
| Nodes | labels `topology.kubernetes.io/region` (the environment) and `topology.kubernetes.io/zone` (the Proxmox node), and `kurnik.run/pool` (the node pool); provider ID set; no SSH access unless keys were given |
| Storage | one StorageClass per storage ID of the tenant, named after it, the tenant's first as default; volume expansion; no snapshots in 0.1 (decision 0016) |
| Repair | a `MachineHealthCheck` replaces a node that stays unhealthy |
| Autoscaling | a node pool with the two autoscaler annotations scales between them, from zero too |
| Metrics | metrics-server, node-exporter, kube-state-metrics |
| Hardening | kubeadm settings aligned with the CIS benchmark; Pod Security Admission `baseline` by default |
| Credentials | no Proxmox credential and no management cluster credential anywhere in the cluster |

What runs where:

| Component | Runs in | Installed by |
| --- | --- | --- |
| Cilium, CSI node plugin, metrics-server, node-exporter, kube-state-metrics | the workload cluster | the class (CAAPH) |
| kube-vip | control-plane VMs (`standard`, `standard-ha`) | the class |
| cloud controller, CSI controller with volume guard | the management cluster, tenant namespace | the tenant operator |
| cluster-autoscaler | the management cluster, tenant namespace | the class |
| API server, controller manager, scheduler, datastore (`hosted`) | the management cluster, tenant namespace | Kamaji |

A tenant who administers the cluster can remove what runs inside it. The
platform puts add-ons back on the next reconcile and promises nothing for a
cluster whose owner fights it.

## 6. Lifecycle guarantees

- **Kubernetes upgrade**: change `topology.version` by one minor at most;
  control plane first, then node pools, by replacing machines. Versions a
  release accepts are in its compatibility matrix.
- **Node OS and add-on upgrade**: by moving to a new release of the class;
  machines are replaced, add-ons are upgraded by Helm.
- **Replacement, never patching**: no node is changed in place.
- **Rollout surge**: one extra machine per node pool and per control plane
  during a rollout. The quota reserves it.
- **Delete**: nothing of the cluster is left on Proxmox, except volumes whose
  reclaim policy keeps them.

## 7. Node images

Team 1 builds them (`kurnik image`, W4); the classes find them by Proxmox
tags, so no template ID appears in a class.

- One template per Kubernetes patch version and node OS, in the environment's
  `templatePool`.
- Tags: `kurnik`, `k8s-<version>` (for example `k8s-v1.36.8`) and
  `os-<name>` (`os-ubuntu`, `os-flatcar`). Exactly one template may carry a
  given combination.
- An image contains the container images of its Kubernetes version, so a
  node needs a registry only for add-ons (spec section 10).

## 8. What a class may assume

From the tenant operator (team 2): the variable `kurnik` is set and valid
before Cluster API sees the cluster; the Secret, pools and vnet it names
exist; the worst case fits the quota. From team 3: CAPMOX with credentials
per cluster; HA registration and affinity for `standard-ha`. From team 4:
`kurnik init` uses `standard` exactly as a tenant would, with the tenant
`system`.

## 9. Open points

| # | Point | Settled by |
| --- | --- | --- |
| 1 | **Class names across releases.** Cluster API rolls every cluster of a class when the class object changes. Proposal: class objects are immutable and carry the release in their name (`standard-v0.1.0`); upgrading is changing `classRef`. The spec's example uses a bare `standard-ha`, so this changes what users type | product owner, before P1 ends |
| 2 | Whether node pools may set taints, and through which field | team 1, P1 |
| 3 | Default sizes of control plane and workers | S1 |
| 4 | Whether `sshAuthorizedKeys` can stay empty on Flatcar (the CAPMOX flavour asks for a key) | S7 |
| 5 | The fixed quota charge of a hosted control plane, and limits of the `shared` datastore | S6 |
| 6 | How a release publishes the Kubernetes versions it accepts, so that admission and users read the same list | teams 1, 2, 5, P1 |
| 7 | Tag names for templates, and whether CAPMOX's tag lookup is enough | S1 |
