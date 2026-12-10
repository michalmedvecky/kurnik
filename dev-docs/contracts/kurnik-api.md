# Contract: the `kurnik.run` API

Status: **draft**. Not approved. Owner: team 2. Consumers: teams 1, 3, 4.
Becomes binding when the leads of the consuming teams approve it; the
product owner approves it too, because it is a public API
([AGENTS.md](../../AGENTS.md)). Needed by the start of P2
([plan](../plan.md), section 3).

This contract fixes what other teams build against: the two kinds, their
fields, what the tenant operator creates from them and under which names, and
what admission refuses. It follows the [spec](../spec/spec.md), sections 3,
6, 7, 8 and 11, and decisions 0010, 0011, 0012 and 0017. It does not describe
how the operator is built.

Everything that a spike can still change is listed in section 8, and marked
**(open)** where it appears.

## 1. Group, version, scope

- Group `kurnik.run`, version `v1alpha1`. Fields may change between releases
  until `v1beta1`; a conversion webhook exists before `v1beta1` is served.
- `ProxmoxEnvironment` and `Tenant` are **cluster-scoped**. Only platform
  administrators write them. Tenant owners read their own `Tenant`.
- Both kinds report `status.conditions` in the Cluster API style (`type`,
  `status`, `reason`, `message`, `observedGeneration`) and a summary condition
  `Ready`.

## 2. ProxmoxEnvironment

One Proxmox VE cluster. It is the region of every cluster created in it; its
Proxmox nodes are the zones.

```yaml
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: dc1                              # also the region name
spec:
  endpoint:
    url: https://pve.example.com:8006
    caBundle: ""                         # PEM; empty means the system trust store
  credentialsRef:                        # the platform token; Secret in kurnik-system
    name: dc1-platform-token
  nodes: []                              # Proxmox nodes kurnik may use; empty means all
  templatePool: kurnik-templates         # Proxmox pool that holds the node image templates
  storage:
    allowed: [san, ceph, local-lvm]      # storage IDs that tenants may be granted
    bootstrap: bootstrap                 # storage for bootstrap ISOs (spec section 8)
  network:
    zone: tenants                        # SDN zone in which tenant vnets are created
    tagRange: { start: 2000, end: 2999 } # VLAN tags or VXLAN IDs for tenant vnets
    hostedControlPlaneAddresses: [192.0.2.200-192.0.2.239]
    dnsServers: [192.0.2.53]
  vmidRange: { start: 100000, end: 999999 }   # tenant VMID ranges are cut from this
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `endpoint.url` | yes | yes | Changing the Proxmox cluster means a new environment |
| `endpoint.caBundle` | no | no | There is no "skip verification" field |
| `credentialsRef.name` | yes | no | Secret in `kurnik-system` with keys `token` and `secret`. Used by the tenant operator only |
| `nodes` | no | no | Removing a node that still runs machines is refused |
| `templatePool` | yes | no | Tenant tokens get read access to it |
| `storage.allowed` | yes | no | Removing an ID that a tenant uses is refused |
| `storage.bootstrap` | yes | no | Sharing between tenants or a directory each: **(open, S3)** |
| `network.zone`, `network.tagRange` | yes, unless every tenant names an `existingVnet` | zone yes | Shrinking the range below what is used is refused |
| `network.hostedControlPlaneAddresses` | only for the class `hosted` | no | In the management network; one address per hosted cluster |
| `network.dnsServers` | yes | no | Given to nodes |
| `vmidRange` | yes | no | Shrinking below what is used is refused |

Status:

```yaml
status:
  conditions:
    - type: Ready               # summary
    - type: CredentialsValid    # the platform token works and has the platform role
    - type: PrerequisitesMet    # the checks of spec section 12; the message names what is missing
  proxmoxVersion: "9.3"
  nodes: [pve1, pve2, pve3]     # nodes in use, as seen
  tenants: 4
  hostedControlPlaneAddresses: { total: 40, used: 7 }
```

## 3. Tenant

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environment: dc1
  quota: { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3 }
  network:
    cidr: 198.51.100.0/24
    gateway: 198.51.100.1
    addresses: [198.51.100.100-198.51.100.199]
    loadBalancerAddresses: [198.51.100.200-198.51.100.249]
    # existingVnet: tenant-a            # instead of letting the operator create a vnet
  storage: [san, local-lvm]
  owners: [group:team-a-admins]
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `environment` | yes | yes | |
| `quota.vcpus`, `memoryGiB`, `diskGiB`, `clusters` | yes | no | Lowering below what is reserved is refused, with the numbers in the message |
| `network.cidr`, `network.gateway` | yes | yes | With `existingVnet` they describe the prepared network |
| `network.addresses` | yes | no | Inside `cidr`; ranges can be added; removing a range with claimed addresses is refused |
| `network.loadBalancerAddresses` | no | no | Same rules. Without it clusters get no LoadBalancer addresses |
| `network.existingVnet` | no | yes | A vnet or bridge the Proxmox administrator prepared; the operator then creates no vnet and no firewall rules |
| `storage` | yes, at least one | no | Each ID must be in the environment's `storage.allowed`; the first is the default. Removing an ID with volumes or disks is refused |
| `owners` | yes | no | `group:<name>` or `user:<name>`, as the identity provider of the management cluster presents them |

Reserved name: the tenant `system` is created by `kurnik init` and holds the
management cluster (decision 0012). It cannot be deleted.

What extra traffic a tenant may open in its firewall ("what the tenant spec
opens", spec section 7) has no field yet **(open, S8)**.

Status:

```yaml
status:
  conditions:
    - type: Ready
    - type: ProxmoxReady       # pool, user, tokens, ACLs, VMID range
    - type: NetworkReady       # vnet, subnet, firewall, address pools
    - type: WithinQuota        # False when measured usage exceeds the quota
  namespace: tenant-team-a
  proxmox:
    pool: kurnik-team-a
    vnet: kta0a1               # generated; Proxmox limits vnet names to 8 characters
    vmidRange: { start: 104000, end: 104999 }
    controllerVmID: 104999     # names the tenant's persistent volumes
  quota:                       # same four keys in each block
    hard:     { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3 }
    reserved: { vcpus: 40, memoryGiB: 160, diskGiB: 900,  clusters: 2 }   # admitted worst case
    used:     { vcpus: 22, memoryGiB: 88,  diskGiB: 610,  clusters: 2 }   # measured on Proxmox
  addresses:             { total: 100, used: 17 }
  loadBalancerAddresses: { total: 50,  used: 8 }
```

## 4. What the operator creates for a tenant

Other teams may rely on these names and on nothing else.

In the management cluster, namespace `tenant-<name>`, everything labelled
`kurnik.run/tenant: <name>`:

| Object | Name | For |
| --- | --- | --- |
| Secret | `proxmox-capmox` | CAPMOX; keys `url`, `token`, `secret`. Cluster classes reference it by name, without a namespace |
| Secret | `proxmox-csi` | the CSI controller of each cluster |
| Secret | `proxmox-ccm` | the cloud controller of each cluster |
| InClusterIPPool | `nodes` | node addresses and API server addresses of clusters with their own control-plane VMs |
| InClusterIPPool | `load-balancers` | LoadBalancer addresses |
| Role, RoleBinding | `kurnik:tenant-owner` | owners: write `Cluster`; read Cluster API objects, events and the cluster's kubeconfig Secret. No access to provider objects or to the three Secrets above |
| ClusterRole, binding | `kurnik:tenant:<name>` | owners: read their own `Tenant` |

On Proxmox: a pool, a user, three tokens with privilege separation and one
role each, ACLs, a VMID range, and (unless `existingVnet`) a vnet with subnet
and firewall rules. The privileges per token are a separate contract
("Proxmox privileges per component", due at the end of P0).

For each `Cluster` in the namespace the operator also runs, in the same
namespace, the cloud controller and the CSI controller with the volume guard
(decisions 0010, 0011). Their names and the kubeconfig they use are internal.

## 5. Quota accounting

The numbers that admission, the volume guard and status share.

- **Reserved** is the worst case of everything admitted. Per cluster: control
  plane replicas x control-plane size, plus for every node pool its maximum
  size (the autoscaler maximum annotation, or `replicas` without it) plus the
  rollout surge, x the pool's size. A hosted cluster is charged a fixed
  amount for its control plane, a value of the release.
- **`diskGiB`** counts the system disks of all machines as above, plus
  persistent volumes. Volumes are reserved when the volume guard admits them,
  not at cluster admission.
- **`clusters`** counts `Cluster` objects in the namespace.
- **Used** is measured on Proxmox per tenant pool. `WithinQuota` turns False
  when used exceeds hard; new clusters, scale-ups and volumes are then
  refused until it is True again.

How the class tells admission the size of a machine is part of the
[cluster class contract](cluster-classes.md).

## 6. Admission rules

Every refusal names the rule, the numbers and what to do next (principle 4).

On `Tenant` and `ProxmoxEnvironment`: the rules in the tables above; address
ranges of two tenants in one environment must not overlap; a tenant is not
deleted while it owns clusters, volumes or claimed addresses; an environment
is not deleted while it has tenants.

On objects in a tenant namespace:

| Object | Refused when |
| --- | --- |
| `Cluster` | it has no managed topology; its class is not one the release ships; its Kubernetes version is not in the release matrix; a variable names storage outside the tenant's `storage`; the worst case exceeds what is left of the quota; no address is left for it |
| `Cluster` (update) | the same, computed on the new state; a version change of more than one minor |
| `Cluster` (delete) | retained volumes exist and the annotation `kurnik.run/delete-retained-volumes: "true"` is not set |
| `MachineDeployment`, `MachinePool` | it does not belong to a `Cluster` with a managed topology (owners have no rights to write them; this is the second line of defence) |
| any provider object with a credentials reference | the reference names another namespace |

## 7. Metrics

Per tenant, with the label `tenant`: `kurnik_tenant_quota_hard`,
`kurnik_tenant_quota_reserved`, `kurnik_tenant_quota_used` (label `resource`:
`vcpus`, `memory_bytes`, `disk_bytes`, `clusters`), and
`kurnik_tenant_addresses_total` and `kurnik_tenant_addresses_used` (label
`pool`). The 0.2 console and monitoring read status and these metrics only
(decision 0009).

## 8. Open points

| Point | Settled by |
| --- | --- |
| Bootstrap storage: shared, or a directory per tenant, and which field that needs | S3 |
| One Proxmox user per tenant with three tokens, or three users | S3 |
| Firewall field for what a tenant may open, and whether rules sit on the vnet or on each VM | S8 |
| Size of a tenant's VMID range (fixed per environment, or a field) | S1, S3 |
| Whether `controllerVmID` can be any free ID in the tenant's range | S2, S3 |
| Whether tenant owners need to read `Machine` objects of a hosted control plane | S6 |
