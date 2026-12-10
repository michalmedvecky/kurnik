# Contract: the `kurnik.run` API

Status: **draft**. Not approved, and not to be approved as binding before the
spikes S3a and S1 have reported: several points below rest on them. Owner:
team 2. Consumers: teams 1, 3, 4. Becomes binding when the leads of the
consuming teams approve it; the product owner approves it too, because it is
a public API ([AGENTS.md](../../AGENTS.md)). Needed by the start of P2
([plan](../plan.md), section 3).

This contract fixes what other teams build against: the kinds, their fields,
what the tenant operator creates from them and under which names, and what
admission refuses. It follows the [spec](../spec/spec.md), sections 3, 6, 7, 8
and 11, and decisions 0010, 0011, 0012 and 0017. It does not describe how the
operator is built.

Everything that a spike can still change is listed in section 12, and marked
**(open)** where it appears. Section 13 lists where this draft departs from
the spec's wording or adds to it, and needs the product owner.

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
- **Network fields are lists** (decided 2026-12-10), so that IPv6 and dual
  stack fit the API without changing its shape. 0.1 implements and tests
  IPv4 only: exactly one subnet per tenant, and it must be IPv4. Anything
  else is refused with a message that says so.

## 2. The installation

A kurnik installation is one management cluster. `kurnik init` generates an
**installation ID** (five lower-case letters and digits) and stores it in the
ConfigMap `kurnik-installation` in `kurnik-system`.

- Every Proxmox object kurnik creates carries the ID in its name and in its
  comment: pool `kurnik-<id>-<tenant>`, user and tokens likewise.
- The operator adopts a Proxmox object only if it carries its own ID.
  Anything else with a colliding name makes the tenant not Ready, with a
  condition that names the object. Nothing foreign is ever adopted or
  changed.
- Two installations (production and test, or two end-to-end runs) can
  therefore share one Proxmox cluster, given VMID ranges that do not overlap.

## 3. ProxmoxEnvironment

One Proxmox VE cluster. It is the region of every cluster created in it; its
Proxmox nodes are the zones.

```yaml
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: dc1                              # also the region name
spec:
  endpoint:
    urls:                                # any member of the same Proxmox cluster
      - https://pve1.example.com:8006
      - https://pve2.example.com:8006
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
    reservedCIDRs: [192.0.2.0/24]        # the management network and anything else nothing may overlap
  hostedControlPlaneAddresses: [192.0.2.200-192.0.2.239]
  vmidRange: { start: 100000, end: 999999 }   # tenant VMID ranges are cut from this
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `endpoint.urls` | yes, at least one | no | The operator records the Proxmox cluster's name and fingerprint in status at first contact and refuses URLs that lead to another cluster. One URL is a single point of failure for everything that calls Proxmox |
| `endpoint.caBundle` | no | no | There is no "skip verification" field |
| `credentialsRef.name` | yes | no | Secret in `kurnik-system` with keys `token` and `secret`. Used by the tenant operator only |
| `nodes` | no | no | Removing a node stops new machines from being placed there; machines already on it stay until they are replaced. This is how a failing host is taken out |
| `templatePool` | yes | no | Tenant tokens get read access to it |
| `storage` | yes | no | Removing an ID that a tenant uses is refused. Status reports which IDs are shared |
| `bootstrapStorage` | yes | no | Shared between tenants or a directory each: **(open, S3)** |
| `network.zone`, `network.tagRange` | yes, unless every tenant names an `existingVnet` | zone yes | Shrinking the range below what is used is refused |
| `network.dnsServers` | yes | no | Given to nodes; the tenant firewall allows them |
| `network.reservedCIDRs` | yes | no | Must contain the management cluster's network. Tenant networks and pod and service ranges must not overlap it |
| `hostedControlPlaneAddresses` | only for the class `hosted` | no | In the management network; one address per hosted cluster |
| `vmidRange` | yes | no | Shrinking below what is used is refused. No VM that kurnik did not create may exist in it, and Proxmox's own range for automatic IDs must not overlap it; both are checked as prerequisites and again periodically |

Status:

```yaml
status:
  conditions:
    - type: Ready               # summary
    - type: CredentialsValid    # the platform token works and has the platform role
    - type: PrerequisitesMet    # the checks of spec section 12; the message names what is missing
    - type: VMIDRangeClean      # False when a foreign VM sits in vmidRange; names it
  proxmoxCluster: { name: dc1, fingerprint: "..." }   # identity, set at first contact
  proxmoxVersion: "9.3"
  nodes: [pve1, pve2, pve3]     # nodes in use, as seen
  storage:
    - { id: san, shared: true }
    - { id: local-lvm, shared: false }
  tenants: 4
  hostedControlPlaneAddresses: { total: 40, reserved: 7, used: 7 }
```

## 4. Tenant

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environment: dc1
  quota: { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3 }
  network:
    subnets:                            # exactly one, IPv4, in 0.1
      - cidr: 198.51.100.0/24
        gateway: 198.51.100.1
        addresses: [198.51.100.100-198.51.100.199]
        loadBalancerAddresses: [198.51.100.200-198.51.100.249]
    # dnsServers: [198.51.100.53]       # instead of the environment's
    # existingVnet: tenant-a            # instead of letting the operator create a vnet
  storage: [san, local-lvm]
  owners: [group:team-a-admins]
  tokenMaxAge: 2160h                    # tokens are rotated when older; default 90 days
```

| Field | Required | Immutable | Notes |
| --- | --- | --- | --- |
| `environment` | yes | yes | |
| `quota.vcpus`, `memoryGiB`, `diskGiB`, `clusters` | yes | no | Lowering below what is reserved is refused, with the numbers in the message |
| `network.subnets[].cidr`, `.gateway` | yes | yes | Must not overlap the `cidr` of any other tenant in **any** environment, nor any `reservedCIDRs`: the management cluster reaches every workload cluster. With `existingVnet` they describe the prepared network (section 13) |
| `network.subnets[].addresses` | yes | no | Inside `cidr`; ranges can be added; removing a range with reserved addresses is refused |
| `network.subnets[].loadBalancerAddresses` | no | no | Same rules. Without it clusters get no LoadBalancer addresses |
| `network.dnsServers` | no | no | |
| `network.existingVnet` | no | yes | A vnet or bridge the Proxmox administrator prepared. The operator then creates no vnet and no firewall rules: isolation is the site's job, and the condition `NetworkReady` says so with the reason `IsolationNotManaged`. Two tenants of one environment cannot name the same one |
| `storage` | yes, at least one | no | Each ID must be in the environment's `storage`; the first is the default. Removing an ID with volumes or disks is refused |
| `owners` | yes | no | `group:<name>` or `user:<name>`, as the identity provider of the management cluster presents them |
| `tokenMaxAge` | no | no | The operator replaces each token before it reaches this age and removes the old one once every consumer uses the new one (needs S3a, criterion 3) |

Reserved name: the tenant `system` is created by `kurnik init` and holds the
management cluster (decision 0012). It cannot be deleted. It also pays for
what hosted control planes really consume (section 7).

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
    pool: kurnik-x7k2p-team-a
    vnet: kta0a1               # generated; Proxmox limits vnet names to 8 characters
    vmidRange: { start: 104000, end: 104999 }
    machineVMIDs: { start: 104000, end: 104899 }      # handed to clusters for machines
    controllerVMIDs: { start: 104900, end: 104999 }   # one per cluster; never a VM
    tokens:
      - { for: capmox, createdAt: "2026-12-10T09:00:00Z" }
      - { for: csi,    createdAt: "2026-12-10T09:00:00Z" }
      - { for: ccm,    createdAt: "2026-12-10T09:00:00Z" }
  quota:                       # same four keys in each block
    hard:     { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3 }
    reserved: { vcpus: 40, memoryGiB: 160, diskGiB: 900,  clusters: 2 }   # granted worst case
    used:     { vcpus: 22, memoryGiB: 88,  diskGiB: 610,  clusters: 2 }   # measured on Proxmox
  clusters:
    - { name: prod, class: standard-v0.1.0, newerClass: standard-v0.2.0, controllerVmID: 104999, granted: true }
  retainedVolumes: { count: 2, diskGiB: 40 }   # volumes that outlived their cluster; part of reserved and used
  addresses:             { total: 100, reserved: 31, used: 17 }
  loadBalancerAddresses: { total: 50,  reserved: 8,  used: 8 }
```

**`controllerVmID` is per cluster**, taken from the top of the tenant's VMID
range. Proxmox names a volume `vm-<controllerVmID>-pvc-*`, so a volume's
cluster can be read from its name even when that cluster's API is gone.
Invariant: an ID in `controllerVMIDs` is never handed to a machine and no VM
with such an ID ever exists; a VM with that ID would own the volumes. An ID
is not given to a new cluster while a `Volume` object still carries it:
otherwise the new cluster would own the retained volumes of a deleted one.

## 5. What the operator creates for a tenant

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
| HelmChartProxy | one set per accepted class release | the add-ons of that release. CAAPH selects clusters only in its own namespace and only by label, so the set must live here; team 1 supplies its content with the release |
| Role, RoleBinding | `kurnik:tenant-owner` | owners: write `Cluster`; read Cluster API objects and events; read and delete `Volume` objects (section 8). No access to provider objects. No access to Secrets through this Role |
| Role, RoleBinding | `kurnik:kubeconfig:<cluster>` | owners: read the one Secret `<cluster>-kubeconfig`. One per cluster, kept by the operator, because RBAC cannot grant Secrets by pattern and listing Secrets would expose the tokens |
| ClusterRole, binding | `kurnik:tenant:<name>` | owners: `get` their own `Tenant`, and `list` and `watch` it when the request selects it by name |
| NetworkPolicy, LimitRange, Pod Security labels | | isolation of what runs in the namespace, section 7 |

Cluster names starting with `kurnik-` or `proxmox-` are refused, so that a
tenant's objects cannot collide with the platform's in this namespace.

On Proxmox: a pool, a user, three tokens with privilege separation and one
role each, ACLs, a VMID range, and (unless `existingVnet`) a vnet with subnet
and firewall rules. The privileges per token are a separate contract
("Proxmox privileges per component", due at the end of P0).

For each `Cluster` in the namespace the operator:

- grants its reservation, claims its addresses and writes its platform values
  (section 6; the [cluster class contract](cluster-classes.md), section 4);
- sets the label that selects the add-on set of the cluster's class release;
- runs, in the same namespace, the cloud controller, the CSI controller with
  the volume guard and the cluster-autoscaler (decisions 0010, 0011; cluster
  class contract, section 7);
- on deletion, removes the cluster's volumes as section 8 says, after its
  machines are gone.

## 6. Quota: accounting and the grant

What is counted:

- **Reserved** is the worst case of everything granted. Per cluster: control
  plane replicas x control-plane size, plus for every node pool its maximum
  size (the autoscaler maximum, or `replicas`, or 1 when both are unset) x
  the pool's size, plus the rollout surge: one extra machine per node pool
  and one per control plane. A hosted cluster is charged a fixed amount for
  its control plane, a value of the release.
- **`diskGiB`** counts the system disks of all machines as above, plus
  persistent volumes at their provisioned size. Volumes are reserved when the
  volume guard admits them.
- **`clusters`** counts `Cluster` objects in the namespace.
- **Addresses** are reserved like a quota: one per machine of the worst case
  plus the API server address in `addresses`; the admitted count in
  `loadBalancerAddresses`. An autoscaler inside its bounds never runs out.
- **Used** is what exists on Proxmox in the tenant's pool: configured vCPUs
  and memory of every VM, running or stopped, and the provisioned size of
  every disk and volume, not the space a thin disk occupies. `WithinQuota`
  is False when used exceeds hard.

How it is enforced. The reservation has **one writer, the tenant operator**,
which handles the clusters of a tenant one at a time. Admission webhooks have
no side effects: they run on dry runs, and another webhook can still refuse
the request after ours. So the webhook is not the gate:

1. The **validating webhook** compares a request with `Tenant.status.quota`
   and refuses what clearly does not fit, with a readable message. It is an
   early error, stateless, and may be wrong by whatever happened in the last
   seconds.
2. The **mutating webhook** sets `spec.paused: true` on a new `Cluster` and
   on any change that raises its worst case. This is a pure function of the
   request. A paused cluster does nothing.
3. The **operator** then grants: it adds the worst case to the reservation
   if it fits, claims addresses, writes the platform values, and unpauses.
   If it does not fit, the cluster stays paused with a condition that gives
   the numbers and says what to lower. Nothing is created on Proxmox for a
   cluster that was not granted.
4. A change that lowers the worst case is never paused; the operator shrinks
   the reservation afterwards.
5. The **volume guard** asks for each volume by writing a `Volume` object
   and waits for the operator to grant it; CSI retries, so a short outage of
   the operator delays a volume and loses nothing. The interface is the
   volume guard contract (`volume-guard.md`, a draft in its own pull
   request).

Owners cannot set `spec.paused` themselves (section 9).

## 7. Hosted control planes in a tenant namespace

- **Who pays.** A tenant is charged the fixed amount. The VMs and disks that
  really carry hosted control planes belong to the tenant `system`; its quota
  must cover them, and its reservation grows with every hosted cluster. For
  a tenant, `used` therefore never contains its hosted control planes; the
  comparison of reserved and used leaves the fixed charge out.
- **What a hosted API server may reach** is a boundary between a tenant and
  the management network, and a P4 exit criterion. Default, enforced by
  NetworkPolicy in the tenant namespace: the cluster's own datastore, DNS,
  the tenant's network (through konnectivity) and the host of the configured
  OIDC issuer. Nothing else in the management cluster or its network, and no
  other tenant's namespace. Webhooks and aggregated APIs that a tenant
  configures in its cluster are reached through konnectivity only, so they
  must run inside the tenant's cluster. Decided by the product owner on
  2026-12-10; S6 and W14 prove that it holds.

## 8. Volumes

Kind `Volume`, namespaced, written only by the platform: `spec` by the
volume guard, `status` by the operator. One object per volume the guard has
asked for or the operator has found on Proxmox. It is the durable record of
what the reservation counts. Its fields, conditions and life cycle are fixed
in the volume guard contract (`volume-guard.md`, a draft in its own pull
request); this is what an owner sees:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Volume
metadata:
  name: vm-104999-pvc-6f0c...      # the name of the disk on Proxmox
  namespace: tenant-team-a
spec:
  clusterName: prod
  storage: san
  sizeGiB: 20
  claim: { namespace: shop, name: data-db-0 }
status:
  phase: Pending | Granted | Bound | Retained | Deleting
  grantedGiB: 20
  reclaimPolicy: Delete
```

- Owners can list them: this is how a tenant sees what its disk quota is
  spent on, per cluster.
- **Deleting a cluster.** After the cluster's machines are gone, the
  operator removes the cluster's volumes whose reclaim policy is `Delete`
  and keeps the others as `Retained`. The operator mirrors the reclaim
  policies while the cluster lives, so the last policy seen decides also
  when the cluster's API cannot be reached; a volume whose policy was never
  seen is kept: losing data is worse than keeping it.
- **Retained volumes** stay reserved and used. An owner deletes a `Retained`
  `Volume` object to delete the volume on Proxmox and free the quota. A
  tenant is deleted only when none are left.
- How a retained volume is attached to a new cluster is not part of 0.1.

## 9. Admission rules

Every refusal names the rule, the numbers and what to do next (principle 4).

**Who is evaluated.** The webhooks' `matchConditions` exempt the service
accounts of the Cluster API controllers, CAPMOX, CAAPH, Kamaji, the
cluster-autoscaler and the tenant operator. The API server evaluates these
conditions itself, so the platform's own controllers keep working when the
webhook is down, including for the management cluster, whose `Cluster` lives
in the namespace of the tenant `system`. Every other request is evaluated,
whoever sends it. `kurnik init` runs as one of the exempt accounts while it
moves objects.

**`Volume` objects.** An owner may only delete one, and only when it is
`Retained`. Each volume guard has its own service account and may create,
change and delete only the objects of its own cluster (`spec.clusterUID`),
and only their `spec`. Only the operator writes `status`.

**When the webhook is unreachable** requests from everyone else are refused
(fail closed): a quota that fails open is not a quota. Running clusters are
not affected. The recovery step for a platform administrator is documented
by team 4.

On `Tenant` and `ProxmoxEnvironment`: the rules in the tables above; a tenant
is not deleted while it owns clusters, volumes or reserved addresses; an
environment is not deleted while it has tenants.

On a `Cluster` in a tenant namespace, **the whole object is under an
allow-list**. A non-exempt request may set:

- `metadata.name` (not starting with `kurnik-` or `proxmox-`);
- labels and annotations outside the prefixes `kurnik.run/`, `x-k8s.io/` and
  its subdomains, with one exception: the annotation
  `kurnik.run/allow-delete-with-retained-volumes`;
- `spec.topology`, within the allow-list of the cluster class contract
  (section 2);
- `spec.clusterNetwork` pod and service ranges, at creation only.

Everything else is refused: `spec.paused`, `spec.controlPlaneEndpoint`,
`spec.infrastructureRef`, `spec.controlPlaneRef`, platform labels (they select
add-ons) and the variable `kurnik`.

At creation a `Cluster` is also refused when:

- its class is not one the release accepts, or its Kubernetes version is not
  in the release matrix;
- a storage variable names an ID outside the tenant's `storage`, or the class
  `standard-ha` is asked for on storage that is not shared;
- `variables.overrides` touch a variable not marked "per pool";
- its pod or service range overlaps the tenant's `cidr` or any
  `reservedCIDRs`;
- its worst case clearly exceeds what is left of the quota or of the
  addresses (the early error of section 6).

**On update the rules ratchet**, so that an existing cluster is never stuck:

- A rule about a field is checked only when that field changes. A cluster on
  a class or version that a newer release no longer accepts can still be
  scaled, changed and deleted; it cannot move to another unaccepted value.
- An update that does not raise the worst case is always admitted, also when
  the tenant is over quota. Scaling down and deleting always work.
- A Kubernetes version may change by one minor at most.

On delete: refused while the cluster has volumes that would be retained,
unless the annotation `kurnik.run/allow-delete-with-retained-volumes: "true"`
is set. The annotation allows the deletion; the volumes stay (section 8).

Other objects in a tenant namespace, for non-exempt requests:

| Object | Refused when |
| --- | --- |
| `MachineDeployment`, `MachinePool`, `HelmChartProxy` | always (owners have no rights to write them; this is the second line of defence) |
| any provider object with a credentials reference | the reference names another namespace |

## 10. Metrics

Per tenant, with the label `tenant`: `kurnik_tenant_quota_hard`,
`kurnik_tenant_quota_reserved`, `kurnik_tenant_quota_used` (label `resource`:
`vcpus`, `memory_bytes`, `disk_bytes`, `clusters`),
`kurnik_tenant_addresses_total`, `_reserved` and `_used` (label `pool`),
`kurnik_tenant_clusters` (label `class`, so that an operator sees how many
clusters sit on which class release) and `kurnik_tenant_token_age_seconds`
(label `for`). The 0.2 console and monitoring read status and these metrics
only (decision 0009).

## 11. Before the operator exists (P1)

None of this API exists in P1. `kurnik init` and the end-to-end harness use
team 2's library to create a pool, tokens and platform values directly
(cluster class contract, section 5). The library names things exactly as
sections 2 and 5 do, installation ID included, so that in P2 the operator
finds what `kurnik init` created, recognises it by the ID and adopts it as
the tenant `system`.

## 12. Open points

| Point | Settled by |
| --- | --- |
| Bootstrap storage: shared, or a directory per tenant, and which field that needs | S3 |
| One Proxmox user per tenant with three tokens, or three users; length limits of pool, user and token names with the installation ID in them | S3 |
| Whether a pool-scoped token can be kept from using VMIDs outside its range | S3 |
| Firewall field for what a tenant may open, and whether rules sit on the vnet or on each VM | S8 |
| Size of a tenant's VMID range and of its controller part (fixed per environment, or fields) | S1, S3 |
| Several clusters of one tenant drawing VMIDs from one range and addresses from one pool at the same time | S3a |
| Token rotation without recreating clusters | S3a |
| Interface between the volume guard and the operator; exact fields of `Volume` | teams 2 and 3, before W23 |
| How the operator removes volumes before Cluster API removes machines (ordering on delete) | teams 2 and 3, before W23 |
| Whether tenant owners need to read `Machine` objects of a hosted control plane | S6 |

## 13. Departures from and additions to the spec

For the product owner to confirm or reject with this contract:

- Spec section 3.1 says `existingVnet` is given "instead of cidr". Here
  `cidr` and `gateway` stay required with it, because the address pools need
  a prefix and a gateway. With `existingVnet` the platform does not enforce
  isolation between tenants; status says so.
- New fields the spec does not have: `network.dnsServers`,
  `network.reservedCIDRs`, `endpoint.urls` as a list, `tokenMaxAge`.
- New kind `Volume`, so that owners can see and remove retained volumes.
- The installation ID in Proxmox names.
- `controllerVmID` per cluster instead of per tenant (decision 0011 says
  "the tenant's").
- Quota is enforced by the operator's grant, with new clusters and growing
  changes created paused for a moment; the webhook is only the early error.
  Spec section 3.3 says the webhook rejects. That the platform writes into
  the user's `Cluster` was decided on 2026-12-10.
- Network fields are lists (decided 2026-12-10); the spec's example shows
  single values. 0.1 accepts exactly one IPv4 subnet.
- Hosted API servers may reach only their tenant's network, their
  datastore, DNS and the OIDC issuer (decided 2026-12-10).
- Tenant network ranges must be unique across all environments of one
  installation.
- The delete annotation of spec section 4 gets a name:
  `kurnik.run/allow-delete-with-retained-volumes`.
