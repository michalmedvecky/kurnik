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

Everything that a spike can still change is listed in section 9, and marked
**(open)** where it appears. Section 10 lists where this draft departs from
the spec's wording and needs the product owner.

## 1. Group, version, scope

- Group `kurnik.run`, version `v1alpha1`. Fields may change between releases
  until `v1beta1`; a conversion webhook exists before `v1beta1` is served.
- `ProxmoxEnvironment` and `Tenant` are **cluster-scoped**. Only platform
  administrators write them. Tenant owners read their own `Tenant`.
- Names of both kinds: lower-case letters, digits and `-`, starting with a
  letter, at most 32 characters. Names of Proxmox objects are derived from
  them and Proxmox limits their length.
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
  nodes: []                              # Proxmox nodes kurnik may place machines on; empty means all
  templatePool: kurnik-templates         # Proxmox pool that holds the node image templates
  storage: [san, ceph, local-lvm]        # storage IDs that tenants may be granted
  bootstrapStorage: bootstrap            # storage for bootstrap ISOs (spec section 8)
  network:
    zone: tenants                        # SDN zone in which tenant vnets are created
    tagRange: { start: 2000, end: 2999 } # VLAN tags or VXLAN IDs for tenant vnets
    dnsServers: [192.0.2.53]             # default for tenants
  hostedControlPlaneAddresses: [192.0.2.200-192.0.2.239]
  vmidRange: { start: 100000, end: 999999 }   # tenant VMID ranges are cut from this
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `endpoint.url` | yes | yes | Changing the Proxmox cluster means a new environment |
| `endpoint.caBundle` | no | no | There is no "skip verification" field |
| `credentialsRef.name` | yes | no | Secret in `kurnik-system` with keys `token` and `secret`. Used by the tenant operator only |
| `nodes` | no | no | Removing a node stops new machines from being placed there; machines already on it stay until they are replaced. This is how a failing host is taken out |
| `templatePool` | yes | no | Tenant tokens get read access to it |
| `storage` | yes | no | Removing an ID that a tenant uses is refused. Status reports which IDs are shared |
| `bootstrapStorage` | yes | no | Shared between tenants or a directory each: **(open, S3)** |
| `network.zone`, `network.tagRange` | yes, unless every tenant names an `existingVnet` | zone yes | Shrinking the range below what is used is refused |
| `network.dnsServers` | yes | no | Given to nodes; the tenant firewall allows them |
| `hostedControlPlaneAddresses` | only for the class `hosted` | no | In the management network; one address per hosted cluster |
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
  storage:
    - { id: san, shared: true }
    - { id: local-lvm, shared: false }
  tenants: 4
  hostedControlPlaneAddresses: { total: 40, reserved: 7, used: 7 }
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
    # dnsServers: [198.51.100.53]       # instead of the environment's
    # existingVnet: tenant-a            # instead of letting the operator create a vnet
  storage: [san, local-lvm]
  owners: [group:team-a-admins]
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `environment` | yes | yes | |
| `quota.vcpus`, `memoryGiB`, `diskGiB`, `clusters` | yes | no | Lowering below what is reserved is refused, with the numbers in the message |
| `network.cidr`, `network.gateway` | yes | yes | With `existingVnet` they describe the prepared network (section 10) |
| `network.addresses` | yes | no | Inside `cidr`; ranges can be added; removing a range with reserved addresses is refused |
| `network.loadBalancerAddresses` | no | no | Same rules. Without it clusters get no LoadBalancer addresses |
| `network.dnsServers` | no | no | |
| `network.existingVnet` | no | yes | A vnet or bridge the Proxmox administrator prepared. The operator then creates no vnet and no firewall rules: isolation is the site's job, and the condition `NetworkReady` says so with the reason `IsolationNotManaged`. Two tenants of one environment cannot name the same one |
| `storage` | yes, at least one | no | Each ID must be in the environment's `storage`; the first is the default. Removing an ID with volumes or disks is refused |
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
    vmidRange: { start: 104000, end: 104998 }   # for machines
    controllerVmID: 104999     # names the tenant's persistent volumes
  quota:                       # same four keys in each block
    hard:     { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3 }
    reserved: { vcpus: 40, memoryGiB: 160, diskGiB: 900,  clusters: 2 }   # admitted worst case
    used:     { vcpus: 22, memoryGiB: 88,  diskGiB: 610,  clusters: 2 }   # measured on Proxmox
  retainedVolumes: { count: 2, diskGiB: 40 }   # volumes that outlived their cluster; part of reserved and used
  addresses:             { total: 100, reserved: 31, used: 17 }
  loadBalancerAddresses: { total: 50,  reserved: 8,  used: 8 }
```

Invariant: `controllerVmID` is never inside the range handed to machines, and
no VM with that ID ever exists. Proxmox names volumes after it, and a VM with
the same ID would own them.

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
| Role, RoleBinding | `kurnik:tenant-owner` | owners: write `Cluster`; read Cluster API objects and events. No access to provider objects. No access to Secrets through this Role |
| Role, RoleBinding | `kurnik:kubeconfig:<cluster>` | owners: read the one Secret `<cluster>-kubeconfig`. One per cluster, kept by the operator, because RBAC cannot grant Secrets by pattern and listing Secrets would expose the tokens |
| ClusterRole, binding | `kurnik:tenant:<name>` | owners: `get` their own `Tenant`, and `list` and `watch` it when the request selects it by name |
| NetworkPolicy, LimitRange, Pod Security labels | | isolation of what runs in the namespace (W14); the details are P4 work |

On Proxmox: a pool, a user, three tokens with privilege separation and one
role each, ACLs, a VMID range, and (unless `existingVnet`) a vnet with subnet
and firewall rules. The privileges per token are a separate contract
("Proxmox privileges per component", due at the end of P0).

For each `Cluster` in the namespace the operator also runs, in the same
namespace, the cloud controller, the CSI controller with the volume guard and
the cluster-autoscaler (decisions 0010, 0011; the
[cluster class contract](cluster-classes.md), section 7, names who supplies
the manifests). Their object names are internal.

The operator also supplies each cluster with its platform values (cluster
class contract, section 4), and claims its addresses in a controller, never
in a webhook.

## 5. Quota accounting

- **Reserved** is the worst case of everything admitted. Per cluster: control
  plane replicas x control-plane size, plus for every node pool its maximum
  size (the autoscaler maximum, or `replicas`, or 1 when both are unset) x
  the pool's size, plus the rollout surge: one extra machine per node pool
  and one per control plane. A hosted cluster is charged a fixed amount for
  its control plane, a value of the release.
- **`diskGiB`** counts the system disks of all machines as above, plus
  persistent volumes. Volumes are reserved when the volume guard admits them,
  not at cluster admission.
- **`clusters`** counts `Cluster` objects in the namespace.
- **Addresses** are reserved like a quota: one per machine of the worst case
  plus the API server address in `addresses`; the admitted count in
  `loadBalancerAddresses`. An autoscaler inside its bounds never runs out of
  addresses.
- **Used** is measured on Proxmox per tenant pool. `WithinQuota` turns False
  when used exceeds hard; anything that would raise the reservation is then
  refused until it is True again.
- **One writer.** Only the tenant operator changes the reservation, and it
  serialises changes per tenant. The quota webhook and every volume guard ask
  the operator; none of them keeps its own count. The interface between the
  volume guard and the operator is fixed in a contract of its own before W23
  starts **(open)**.
- **Retained volumes.** A volume that outlives its cluster stays reserved and
  used, and appears in `status.retainedVolumes`. How an owner lists and
  removes such volumes once their cluster is gone is **(open)**; until it is
  settled a tenant with retained volumes can be deleted only by a platform
  administrator who removes them on Proxmox.

How the class tells admission the size of a machine is part of the
cluster class contract (section 3).

## 6. Admission rules

Every refusal names the rule, the numbers and what to do next (principle 4).

On `Tenant` and `ProxmoxEnvironment`: the rules in the tables above; address
ranges of two tenants in one environment must not overlap each other or the
hosted control plane range; a tenant is not deleted while it owns clusters,
volumes or reserved addresses; an environment is not deleted while it has
tenants.

On a `Cluster` in a tenant namespace, **at creation**, refused when:

- it has no managed topology, or sets a topology field outside the
  allow-list of the cluster class contract (section 2), or breaks its
  replica rules;
- its class is not one the release accepts, or its Kubernetes version is not
  in the release matrix;
- a storage variable names an ID outside the tenant's `storage`, or the class
  `standard-ha` is asked for on storage that is not shared;
- `variables.overrides` touch a variable not marked "per pool";
- its pod or service range overlaps the tenant's network, the management
  network or the hosted control plane range;
- its worst case exceeds what is left of the quota, or not enough addresses
  are free.

**On update the rules ratchet**, so that an existing cluster is never stuck:

- A rule about a field is checked only when that field changes. A cluster on
  a class or version that a newer release no longer accepts can still be
  scaled, changed and deleted; it cannot move to another unaccepted value.
- An update that does not raise the reservation is always admitted, also
  when the tenant is over quota. Scaling down and deleting always work.
- Updates that leave `spec.topology` unchanged are not evaluated (Cluster
  API's own controllers update the object).
- A Kubernetes version may change by one minor at most.
- A release accepts its own classes and those of the release before it.

On delete: refused while the cluster has volumes that would be retained,
unless the annotation `kurnik.run/allow-delete-with-retained-volumes: "true"`
is set. The annotation allows the deletion; the volumes stay.

Other objects in a tenant namespace:

| Object | Refused when |
| --- | --- |
| `MachineDeployment`, `MachinePool` | it does not belong to a `Cluster` with a managed topology (owners have no rights to write them; this is the second line of defence) |
| any provider object with a credentials reference | the reference names another namespace |

**When the webhook is unreachable** requests that it guards are refused
(fail closed): a quota that fails open is not a quota. The webhook runs with
more than one replica; the `kurnik-system` namespace and the steps of
`kurnik init` that move objects are exempt. The recovery step for a platform
administrator is documented by team 4.

## 7. Metrics

Per tenant, with the label `tenant`: `kurnik_tenant_quota_hard`,
`kurnik_tenant_quota_reserved`, `kurnik_tenant_quota_used` (label `resource`:
`vcpus`, `memory_bytes`, `disk_bytes`, `clusters`), and
`kurnik_tenant_addresses_total`, `_reserved` and `_used` (label `pool`). The
0.2 console and monitoring read status and these metrics only (decision 0009).

## 8. Before the operator exists (P1)

None of this API exists in P1. `kurnik init` and the end-to-end harness use
team 2's library to create a pool, tokens and platform values directly
(cluster class contract, section 5). In P2 the operator adopts what
`kurnik init` created as the tenant `system`; the library therefore names
things exactly as section 4 does.

## 9. Open points

| Point | Settled by |
| --- | --- |
| Bootstrap storage: shared, or a directory per tenant, and which field that needs | S3 |
| One Proxmox user per tenant with three tokens, or three users | S3 |
| Firewall field for what a tenant may open, and whether rules sit on the vnet or on each VM | S8 |
| Size of a tenant's VMID range (fixed per environment, or a field) | S1, S3 |
| Several clusters of one tenant drawing VMIDs from one range and addresses from one pool at the same time | S3a |
| Interface between the volume guard and the operator's reservation | teams 2 and 3, before W23 |
| Listing and removing retained volumes after their cluster is gone | teams 2 and 3, before W23 |
| What hosted API servers may call from the management cluster (OIDC issuers, webhooks chosen by the tenant) | W14 |
| Whether tenant owners need to read `Machine` objects of a hosted control plane | S6 |

## 10. Departures from the spec's wording

For the product owner to confirm or reject with this contract:

- Spec section 3.1 says `existingVnet` is given "instead of cidr". Here
  `cidr` and `gateway` stay required with it, because the address pools need
  a prefix and a gateway.
- With `existingVnet` the platform does not enforce isolation between
  tenants; status says so. The spec does not state this consequence.
- `network.dnsServers` is new, on the environment and optionally on the
  tenant.
- The delete annotation of spec section 4 gets a name:
  `kurnik.run/allow-delete-with-retained-volumes`.
