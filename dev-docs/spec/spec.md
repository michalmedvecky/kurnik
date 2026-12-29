# An open source Kubernetes platform for Proxmox VE, built on Cluster API: design

Status: accepted by the product owner as the starting design, 2026-12-09, and amended the same day after a review
(decisions 0010-0017 in `dev-docs/decisions/`, reasoning in `dev-docs/proposals/0001-spec-gaps.md`). Nothing is built. Facts checked against primary sources on that day are listed in
section 16; everything that needs a running system is marked **(unverified)**. Estimates are estimates.

This document is written for a **new, independent open source project**. It assumes nothing about any particular Proxmox
installation: its only inputs are the API endpoint of one or more Proxmox VE clusters and credentials for them.

Name: **kurnik** (Czech for henhouse: the place where clusters hatch; decided 2026-12-09, checks in section 15, Q1).

## 1. What it is

A platform that turns a Proxmox VE cluster into a place where Kubernetes clusters are ordinary API objects:

```bash
kubectl apply -f cluster.yaml      # a new Kubernetes cluster exists a few minutes later
```

- **Declarative:** every cluster, node pool, tenant and quota is a Kubernetes resource in a management cluster, reconciled
  continuously. Git and a GitOps tool on top are the normal way to use it, but not required.
- **Elastic:** node pools scale between a minimum and a maximum by themselves, including from zero.
- **Multi-tenant with limits:** a tenant gets its own slice of Proxmox (pool, API token, ID range, addresses) and a hard
  quota that the platform enforces before anything is created.
- **Storage included:** persistent volumes are Proxmox disks on whatever storage the Proxmox cluster has, including shared
  LVM on an iSCSI or Fibre Channel SAN, Ceph, NFS and local disks.
- **Works without internet** (from 0.3, decision 0041): one bundle carries every image, chart and binary;
  the user brings the node images.

### Principles

1. **Standards before inventions.** Cluster API is the cluster API. No private `Cluster` schema, no private node
   bootstrapper, no private VM provider. New code only where nothing exists.
2. **Upstream first.** A missing feature in a component we use is contributed there. A fork is a temporary patch with an
   open pull request, never a home.
3. **One tested set.** A release pins every component version that passed the end-to-end suite together. Users upgrade
   releases, not parts.
4. **Least privilege at every boundary.** Tenants never hold platform credentials; workload clusters never hold management
   credentials; each Proxmox token can touch only its own pool.
5. **Observable by default.** Every object reports conditions and events; every controller exports metrics; a failed
   reconcile explains itself.
6. **Boring to operate.** Few components, immutable nodes, upgrades by replacement, the same path online and offline.

### Non-goals

- Installing or configuring Proxmox VE itself, its storage (iSCSI sessions, multipath, volume groups), its network or its
  HA stack. The platform consumes a working Proxmox cluster and checks the prerequisites (section 12).
- Other hypervisors or clouds. (The tenant and quota model is Proxmox-specific on purpose.)
- A graphical console in 0.1. There `kubectl`, GitOps and Grafana dashboards are the interface; a customer-oriented web
  console and managed monitoring are the scope of 0.2 (section 13a).
- Application delivery for tenants, service mesh, policy engines, secret managers: add-ons a user may layer on.
- A new Kubernetes distribution.

## 2. Architecture

```
                        management cluster (in kind in 0.1, section 11)
 ┌────────────────────────────────────────────────────────────────────────────────────────────────┐
 │  Cluster API core ── kubeadm bootstrap + control plane providers ── CAPMOX (Proxmox provider)  │
 │  in-cluster IPAM ── Helm add-on provider (CAAPH)                                               │
 │  per workload cluster: autoscaler, Proxmox cloud controller, CSI controller, volume guard      │
 │  kurnik tenant operator  ◄── NEW ──►  admission webhooks (quota, policy)                       │
 │  ClusterClasses, Tenants, Clusters, quotas, per-tenant Proxmox token Secrets (never leave here)│
 └───────────────┬───────────────────────────────────────────────────────────────┬────────────────┘
                 │ Proxmox API (per-tenant token, privilege separated)           │ kube API of each workload cluster
                 ▼                                                               ▼
        Proxmox VE cluster(s)                                    workload clusters (one or more per tenant)
        pools, VMs, disks, HA rules                              Cilium, kube-vip, CSI node plugin, metrics;
        storage: shared LVM / Ceph / NFS / local                 tenant workloads; no Proxmox credential
```

- **Region = one Proxmox cluster, zone = one Proxmox node.** This is the convention the Proxmox cloud controller and CSI
  plugin already use; the platform keeps it everywhere.
- **Several Proxmox clusters** are several `ProxmoxEnvironment` objects (endpoint, credentials, defaults). One management
  cluster can serve all of them.

### 2.1 Reused components

| Need | Component | Notes from verification (section 16) |
|---|---|---|
| Cluster lifecycle | Cluster API core, `Cluster` with managed topology (ClusterClass) | ClusterClass is beta and on by default in CAPI 1.15, not GA. kurnik pins the newest supported core release that passes its suite with every provider (section 14) |
| VMs on Proxmox | CAPMOX (`ionos-cloud/cluster-api-provider-proxmox`) v0.9 | implements the v1beta2 contract; states CAPI 1.11 and 1.12 only, both end of life; credentials per cluster (`credentialsRef`); has pool, VMID range, tags, ClusterClass templates; **no HA registration, no anti-affinity, no capacity status** |
| Node bootstrap and control plane | kubeadm providers (CABPK, KCP), in CAPI core | the reference path, best tested with ClusterClass and the autoscaler |
| Node images | `kubernetes-sigs/image-builder`, Proxmox builder | Ubuntu 24.04/26.04, Rocky, Flatcar. Ubuntu LTS first, Flatcar as the default from 0.4 (Q2) |
| Addresses | `cluster-api-ipam-provider-in-cluster` v1.1 | what CAPMOX uses |
| Add-ons into new clusters | Cluster API Add-on Provider Helm (CAAPH) v0.6 | installs CNI, the CSI node plugin and metrics before any GitOps tool can run |
| Autoscaling | `cluster-autoscaler`, Cluster API provider | min/max and capacity annotations on node pools |
| Node ↔ VM integration | `proxmox-cloud-controller-manager` | provider ID, region and zone labels, node cleanup; runs in the management cluster (section 6) |
| Persistent volumes | `proxmox-csi-plugin` | shared storage is region-scoped; expansion supported; snapshots need `root@pam` and are not in 0.1; shared LVM not documented, see section 6. Controller in the management cluster, node plugin in the workload cluster |
| Pod network, LoadBalancer | Cilium (CNI, LB IPAM), MetalLB (L2 announcements) | MetalLB announces because it goes on without the cluster's API (decision 0043) |
| API server address | kube-vip | static pod on control-plane nodes |
| Offline bundle | Hauler; `clusterctl` with a local provider repository | |

Deliberately **not** used, and why:

- **Talos via Cluster API.** Sidero Labs moved its Cluster API providers to community maintenance in August 2026 and
  recommends Omni. Too risky as a default. It can return as a community flavour.
- **Karpenter for Cluster API.** Its README calls it an experimental proof of concept.
- **A direct-to-array CSI driver.** The only driver that lists Dell ME4/ME5-class arrays (Seagate Exos X CSI) was archived
  in August 2026, and such drivers need guest access to the SAN. Volumes go through Proxmox instead, which works for any
  storage Proxmox supports.

### 2.2 New components

Only five things are written by this project.

| Component | What it is | Size |
|---|---|---|
| **Tenant operator** | Go, kubebuilder. CRDs `ProxmoxEnvironment`, `Tenant`; quota and policy admission webhooks; runs the cloud controller and the CSI controller of every workload cluster in the management cluster | the main new code |
| **Volume guard** | a small CSI proxy in front of each CSI controller: refuses a volume beyond the tenant's disk quota and any volume that is not the tenant's (section 6) | small |
| **ClusterClasses and add-on set** | YAML: tested classes (`standard`, `hosted`; `standard-ha` after 0.1), CAAPH `HelmChartProxy` objects, default values | small, but most of the testing |
| **Installer CLI** | `kurnik init`: installs the management cluster, in kind in 0.1, later on Proxmox (section 11); `kurnik bundle` / `load` for offline use, from 0.3; `kurnik image` to build and upload node images | thin wrapper over `clusterctl`, image-builder, Hauler |
| **End-to-end suite** | creates, scales, upgrades, breaks and deletes clusters on a real Proxmox, per release | large, and the real product |

Plus **upstream contributions**, which are part of the plan, not a side effort:

| To | Contribution | Why |
|---|---|---|
| CAPMOX | register machines as Proxmox HA resources; spread control-plane VMs with Proxmox 9 HA resource affinity rules | a control plane must survive a host failure and must not sit on one host |
| CAPMOX | capacity in the machine template status | scale-from-zero without hand-written annotations |
| CAPMOX | support for current Cluster API versions; a stated Proxmox VE 9 test matrix | CAPMOX 0.9 states CAPI 1.11-1.12, end of life since 2026-12-08 and limited to Kubernetes 1.35 |
| proxmox-csi-plugin | conformance tests and fixes for shared LVM (iSCSI/FC) | shared LVM is not documented; an issue about its disk names with snapshots is open |
| proxmox-csi-plugin | an option that restricts the controller to volumes of its own `controllerVMID`; snapshots without `root@pam` (after 0.1) | upstream: "the controller does not enforce tenant ownership"; the volume guard does it until then |
| proxmox-csi-plugin, cloud controller | chart options to run the controller outside the cluster it serves | the charts assume in-cluster |
| cluster-autoscaler docs | a Proxmox example | none exists |

## 3. The API

### 3.1 Tenant

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environmentName: main                 # a ProxmoxEnvironment
  quota: { vcpus: 64, memoryGiB: 256, diskGiB: 2000, clusters: 3, etcdBackups: { storageGiB: 10 } }
  network:                              # one network per tenant (decided 2026-12-09)
    subnets:                            # exactly one, IPv4, in 0.1 (decision 0042)
      - cidr: 10.20.30.0/24             # the operator creates an SDN vnet for it in the environment's zone
        gateway: 10.20.30.1             # the site's router; kurnik does not route
        addresses: [10.20.30.100-10.20.30.199]             # nodes and API server addresses of all the tenant's clusters
        loadBalancerAddresses: [10.20.30.200-10.20.30.249] # Services of type LoadBalancer
    # existingVnet: tenant-a            # use a vnet or bridge the Proxmox administrator prepared
  storage: [san, local-lvm]             # Proxmox storage IDs this tenant may use
  owners: [group:team-a-admins]         # subjects that may manage clusters in the tenant namespace
```

The operator reconciles a tenant into:

- on Proxmox: a pool, a user, three API tokens with privilege separation (one each for CAPMOX, the CSI controller and
  the cloud controller, each with its own role), ACLs on the pool, the allowed storage, the bootstrap storage, the
  template pool and the tenant's vnet only, a reserved VMID range, and an SDN vnet with its subnet and firewall rules
  (tag taken from the range of the `ProxmoxEnvironment`);
- in the management cluster: a namespace `tenant-team-a`, RBAC for the owners (they may write `Cluster` objects, not
  provider objects such as `ProxmoxCluster`), `Secret`s with the tokens (readable by the controllers only), two
  `InClusterIPPool`s (addresses, load balancer addresses), and a status with current usage.

Addresses are never sliced per cluster in advance: every node, API server and load balancer address is claimed from
the tenant's pools when it is needed and returned when it is freed.

Once the management cluster runs on Proxmox, it belongs to a built-in system tenant with its own pool, tokens, quota
and network (section 11).

Deleting a tenant is refused while it owns clusters or volumes.

### 3.2 Cluster

A cluster is a plain Cluster API object. Nothing kurnik-specific is required to understand it.

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: prod
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.6.0, namespace: kurnik-system }
    version: v1.36.8
    controlPlane: { replicas: 3 }
    variables:
      - { name: controlPlaneSize, value: { vcpus: 4, memoryGiB: 8, diskGiB: 50 } }
      - { name: oidc, value: { issuerURL: https://idp.example, clientID: kubernetes, groupsClaim: groups } }
    workers:
      machineDeployments:
        - class: worker
          name: general
          metadata:
            annotations:
              cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size: "2"
              cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size: "10"
          variables:
            overrides:
              - { name: workerSize, value: { vcpus: 8, memoryGiB: 16, diskGiB: 80 } }
```

The name of a class carries a release number, and a released class never changes: a cluster gets a newer one when its
owner or an administrator changes `classRef` (decisions 0018, 0033 and 0038).

The class fills in everything else: image template, pool, VMID range and addresses from the tenant, kube-vip, hardening
settings, the add-on set and a `MachineHealthCheck`. The tenant operator adds the capacity annotations the autoscaler
needs for scale-from-zero (section 5).

**Why no `Cluster` CRD of our own.** A second schema would have to be kept in step with Cluster API for ever, and every
tool that understands Cluster API (GitOps health checks, dashboards, Rancher Turtles, k0rdent) would stop understanding our
clusters. The price is that ClusterClass is still beta upstream.

### 3.3 Quota and policy

Proxmox has no hard quota on a pool. So the limit is enforced where requests enter:

1. A validating webhook on `Cluster`, `MachineDeployment` and `MachinePool` in a tenant namespace computes the worst case
   (control plane + every pool at its **maximum** size, plus rollout surge) and rejects what exceeds the tenant quota.
2. The same webhook rejects a class, storage ID, network or Kubernetes version outside what the tenant or the release
   allows, a `Cluster` without a managed topology, and any provider object in a tenant namespace whose credentials
   reference points to another namespace.
3. Disk for persistent volumes is bounded by the **volume guard** in the management cluster (section 6): it refuses to
   create or expand a volume beyond what is left of the tenant's `diskGiB`. The tenant cannot reach or reconfigure it.
   A `ResourceQuota` on claims inside each workload cluster stays as a convenience that fails early with a readable
   message; it is not the enforcement, because a tenant who administers the cluster can change it.
4. The Proxmox tokens are the backstop: they can act only on the tenant's pool, storage and VMID range. They live only
   in the management cluster, for every class: no component that holds one runs in a workload cluster.
5. The operator measures what each tenant really uses on Proxmox and reports the difference to the admitted amounts.
6. Growth of a running cluster is checked at admission. Two growths admitted at the same moment may together exceed the
   quota; this is accepted and bounded: the tenant's `WithinQuota` condition turns `False` and every further growth is
   refused until the sum is back under the quota (decided 2026-12-16, console contract C6).

Tenant status shows used and reserved amounts; the same numbers are Prometheus metrics.

## 4. Lifecycle

| Operation | How | What happens |
|---|---|---|
| Create | apply a `Cluster` | webhook checks quota; CAPMOX clones VMs from the image template; kubeadm initialises and joins; the operator starts the cloud controller and the CSI controller for it in the management cluster; CAAPH installs Cilium, the CSI node plugin, metrics; the cluster reports `Available` |
| Scale by hand | change `replicas` | machines are added or drained and removed |
| Autoscale | set min/max annotations | section 5 |
| Upgrade Kubernetes | change `topology.version` | rolling replacement: new machine from the new image joins, old one is drained and deleted; control plane first, then pools; one minor version per step |
| Upgrade the node OS or add-ons | move the cluster to a new release of the class | add-ons first, by Helm upgrade in place, then the same rolling replacement; only to a newer release, started by the cluster's owner or an administrator, never by itself (decided 2026-12-22, decision 0038). Moving to another class family, such as the management cluster to `standard-ha` (section 11), is not covered yet |
| Repair | automatic | `MachineHealthCheck` replaces a node that stays unhealthy; after 0.1, Proxmox HA restarts VMs of a failed host first |
| Back up etcd | automatic for every cluster with control-plane machines, if the installation has a store; every 6 hours, kept for a week; the owner can change both | the operator takes the snapshot from the management cluster, encrypts it and writes it to the store the installation uses for metrics; it is listed as a read-only `EtcdSnapshot`; a tenant's snapshots are bounded by its quota (decided 2026-12-22, decision 0039) |
| Restore etcd | `kurnik cluster restore`, by the cluster's owner or an administrator | the control plane is made again from a snapshot of the same cluster; address, certificates, workers and volumes stay, objects go back in time. kurnik first shows what will be lost and asks for a confirmation. Needs a class release with the restore hook (decision 0039) |
| Delete | delete the `Cluster` | volumes are deleted or retained according to their reclaim policy; the webhook refuses while retained volumes exist unless an explicit annotation is set. Each volume that stays becomes a `RetainedVolume` in the tenant's namespace, which counts against the quota; its owner can give it to another cluster of the tenant, and deleting it deletes the disk (decision 0045) |

Nodes are immutable: nothing is patched in place, nobody logs in. Cluster API's in-place update feature (added in 1.12) is
watched but not used until it is stable.

## 4a. Hosted control planes (decided 2026-12-09: before 0.1)

The class `hosted` runs a cluster's control plane (API server, controller manager, scheduler, its datastore) as pods in
the management cluster. Only the workers are VMs in the tenant's pool.

**What it buys**
- A small cluster costs zero control-plane VMs instead of three, and is ready in about the time a worker takes to boot.
- The control plane is upgraded like a Deployment, in seconds, separately from the nodes.
- The Proxmox cloud controller, the CSI controller and the autoscaler run beside the hosted control plane, as they do
  in the management cluster for every other class (section 6): no Proxmox token ever enters a tenant's cluster.
- Control-plane availability no longer depends on spreading three VMs over Proxmox hosts per cluster; it is solved once,
  in the management cluster.

**What it costs**
- The management cluster becomes a data plane: it carries every hosted API server. Its failure now stops the API of all
  hosted clusters (their workloads keep running). It needs real sizing, three control-plane nodes, dedicated worker nodes
  for tenant control planes, persistent storage for the datastores, and tested backup and restore (section 11). In 0.1
  all of it runs on the one machine of the management cluster.
- One reachable address per hosted cluster, taken from the range `hostedControlPlaneAddresses` of the
  `ProxmoxEnvironment` and served from the management cluster (LoadBalancer through Cilium LB IPAM). While the
  management cluster runs in kind, two ports per cluster on the management host's address instead (decided
  2026-12-22, decision 0037). One shared
  address with routing by server name is "Later". And a tunnel from API server to kubelets (konnectivity), because workers and control plane are in different networks.
- Tenant control planes share nodes: they need network policies, resource limits and Pod Security between tenants.
- The datastore: one etcd per cluster with persistent volumes (isolation, more moving parts) or a shared one (cheaper,
  noisy neighbours). Assumed: one etcd per cluster.

**Which implementation.** Checked against primary sources on 2026-12-09; the spike S6 confirms it on a real system.

| | Kamaji (CLASTIX) | k0smotron (k0s project, Mirantis) |
|---|---|---|
| Control plane | upstream components as pods | k0s as pods |
| Workers | "standard kubeadm commands"; with Cluster API the kubeadm bootstrap provider, so node images, hardening and add-ons of `standard` are reused | not stated in the docs; the repository has a kubeadm-node integration test **(unverified)** |
| Proxmox with Cluster API | documented: the control plane provider lists "Proxmox by IONOS Cloud" (CAPMOX) from v0.6.0; how well tested is not stated | not documented |
| Licence | Apache-2.0, no CLA. Open core at the edges: paid closed-source add-ons exist (the first is an Ingress add-on); core features are not reported as paid-only | Apache-2.0 |
| Releases | since July 2024 no public stable artefacts. Public: weekly "edge" releases (`26.12.2-edge`, 2026-12-07) with images on Docker Hub. Stable images and charts "on a subscription basis". The last public stable tag is v1.0.0 (2024-06-28) | regular public releases (v2.3.3, 2026-12-04) |
| Is edge fit for production | the project contradicts itself: the versioning page says edge releases are "generally considered production ready", each release note says "for testing and evaluation purposes only" | n/a |
| Governance | one vendor; not a CNCF project (its sibling Capsule is). Active: about 180 commits in six months, about 20 listed adopters; Cozystack (CNCF Sandbox) bundles it | its site says CNCF Sandbox **(not checked in the CNCF tracker)** |
| Datastore | etcd shared or dedicated per tenant; PostgreSQL or MySQL through kine; NATS experimental. Defaults "not production grade" | k0s options |
| Cluster API provider | v0.22.0 (2026-11-04), built against CAPI 1.13; same edge model | part of k0smotron |

**Decided 2026-12-09: Kamaji, consumed as pinned edge releases that pass our own end-to-end suite.** Depending on a
vendor that sells its stable builds is accepted. If the spike S6 fails (amended 2026-12-09, decision 0015): first
another combination of Kamaji edge release and Cluster API core; then a Kamaji built by us from a pinned commit with
our fix, offered upstream; then the class `hosted` moves to 0.2. k0smotron is evaluated only at that point: it runs k0s
control planes, its kubeadm workers are unverified and Proxmox is not documented, so it is not a quick replacement.
- It is the only candidate that documents both kubeadm workers and the Proxmox provider, so one node flavour serves both
  classes.
- The release model is a cost, not a blocker. There is no vendor-blessed stable version for free users, so *our* release
  process is the stabiliser: a kurnik release pins one edge version by digest after it passed the suite, and mirrors
  the image. Building from the pinned commit ourselves stays possible under Apache-2.0 (the Makefile builds with `ko`);
  a self-built binary must not be passed off under the vendor's name beyond stating what it is (Apache-2.0 section 6).
- The risks to accept: a single vendor that monetises stability can tighten further (the 2024 change is the precedent);
  the code stays Apache-2.0 at the pinned commit whatever happens.
- Version currency to check in S6: the newest published support row is tenant Kubernetes 1.30-1.35 for `26.3.2-edge`;
  the main branch builds against Kubernetes 1.37 libraries; the row for the current release was not found. The
  provider's Proxmox example is old (v1beta1 objects, Kubernetes 1.29), so the pairing is documented but stale.
- Datastore: one dedicated etcd per cluster by default, shared etcd as an option for small clusters.

`standard` and, after 0.1, `standard-ha` (dedicated control-plane VMs) stay: for clusters that must not share
anything, and for the management cluster itself. The quota charges a hosted cluster a fixed amount for its control plane:
1 vCPU, 2 GiB of memory and 10 GiB of disk (decided 2026-12-22, decision 0037).

## 5. Autoscaling

- One `cluster-autoscaler` per workload cluster, running **in the management cluster** (beside the control plane for the class `hosted`), so a workload cluster never holds
  credentials for the management cluster or Proxmox.
- Bounds are the two standard annotations on a node pool. Scale-from-zero uses the capacity annotations
  (`capacity.cluster-autoscaler.kubernetes.io/cpu`, `.../memory`), which the tenant operator derives from `workerSize` and
  writes on the pool's `MachineDeployment` (a class cannot, decision 0035), until CAPMOX reports capacity itself.
- Three limits apply, in this order: the pool's maximum; the tenant quota (already checked against the maximum at
  admission, so the autoscaler can never be surprised at run time); the Proxmox token's scope.
- Placement: CAPMOX's scheduler picks a Proxmox node by free memory among `allowedNodes`. Spreading a pool across zones
  is done with one machine deployment per zone, the standard autoscaler pattern.
- **Out of scope:** scaling the Proxmox hosts themselves.

## 6. Storage

- The storage driver is `proxmox-csi-plugin`: a persistent volume is a Proxmox disk, hot-plugged into the node VM.
- The platform ships one `StorageClass` per Proxmox storage ID the tenant is allowed, named after it.
- **Topology.** Local storage pins a volume to one zone (one Proxmox node). Shared storage (Ceph, NFS, and by intent
  shared LVM on iSCSI/FC) is region-scoped: the volume follows the pod to any node.
- **Shared LVM over iSCSI or FC** is the case this project must make first-class, because it is what a classic SAN gives
  and what nobody documents. Known state: the plugin's README does not mention it; issues about shared-storage volumes
  (delete, expand, optional zone label) were fixed in 2026; one about volume names with "snapshots as volume chains" is
  open. **(All of this must be proven by the spike S2; it decides part of the plan.)**
- **Snapshots are not part of 0.1** (decided 2026-12-09, decision 0016). The plugin's `VolumeSnapshot` support is
  experimental, needs `root@pam`, makes a full copy and does not work on shared storage, so it cannot run with a
  tenant-scoped token. Proxmox VE 9.3 made volume-chain snapshots production-ready for thick LVM; using them from the
  plugin is a candidate upstream contribution after 0.1. S2 records what it observes.
- **Where the controllers run** (decided 2026-12-09, decision 0010). For every class the CSI controller and the cloud
  controller of a workload cluster run in the tenant's namespace of the management cluster and reach the workload API
  with its kubeconfig; the tenant operator creates them. Only the CSI node plugin, which holds no Proxmox credential,
  runs in the workload cluster. The CSI controller has a `--kubeconfig` option for this; the cloud controller is
  expected to **(unverified, S3)**. Each uses its own tenant token with its own role.
- **The volume guard** (decided 2026-12-09, decision 0011). Proxmox has no storage quota and the plugin states that it
  "does not enforce tenant ownership": the boundary is the token's ACL. Two things follow. A tenant holding the token
  could allocate without limit, which is why the token stays out of reach. And a tenant can still ask the controller,
  through a hand-written `PersistentVolume`, for a volume that is not its own; where several tenants share one Proxmox
  storage ID the token's `Datastore.Allocate` is expected to allow that **(unverified, S3)**. So a small CSI proxy sits
  between the provisioner, attacher and resizer sidecars and the plugin. It refuses to create or expand a volume beyond
  the tenant's remaining `diskGiB`, and refuses to publish or delete a volume whose name does not carry the tenant's
  `controllerVMID`. A retained volume (section 4) keeps the VMID of its deleted cluster; for it, the `RetainedVolume`'s
  status says which cluster of the tenant may use it (decision 0045). The guard is in the provisioning path only, never in the I/O path. The ownership check is offered to the
  plugin upstream first.
- **A storage entry per tenant** (a Ceph RBD namespace, an NFS directory) is the stronger isolation the plugin's own
  multi-tenancy guide describes, and is documented for sites that can provide it. It is not required, because a
  shared-LVM SAN cannot give it without a volume group per tenant.
- Backup of volumes (Velero with file-system backup in 0.1; CSI snapshots when they exist) is an optional add-on.

## 7. Network

- Node addresses come from the tenant's `InClusterIPPool`. One more address per cluster with its own control-plane
  VMs is the API server's (kube-vip); the operator claims it from the same pool when the cluster is admitted.
- Services of type LoadBalancer get addresses through Cilium LB IPAM; MetalLB announces them (layer 2). A cluster asks for a number
  of them (a class variable with a small default); the operator claims that many from the tenant's
  `loadBalancerAddresses` and renders the pools of both from the claimed addresses. Nothing is sliced in advance.
- The API server of a hosted cluster has an address from the environment's `hostedControlPlaneAddresses`, in the
  management network, or two ports on the management host's address while the management cluster runs in kind
  (section 4a, decision 0037).
- Cilium runs in tunnel mode (VXLAN) by default, so every packet a node sends carries the node's own address and the
  Proxmox IP filter can hold each node VM to its tenant's subnet. Native routing, which avoids a tunnel inside a tunnel
  on Proxmox SDN (VXLAN) networks, is the class variable `nativeRouting`; it turns the IP filter off, so a tenant may
  use it only when an admin allows it on the `Tenant` (decided 2026-12-16, decision 0026).
- **One network per tenant, from 0.1** (decided 2026-12-09). The `ProxmoxEnvironment` names an SDN zone (VLAN or VXLAN)
  and a tag range; for each tenant the operator creates a vnet and subnet in it, applies the SDN configuration, and
  grants the tenant token use of that vnet and no other. Default firewall policy: tenants cannot reach each other or the
  Proxmox hosts; allowed are the tenant's gateway, the management cluster's API and hosted control plane addresses (or ports),
  the monitoring gateway's address and port (0.2, decision 0031), and what the tenant spec opens. Nothing in a
  tenant network needs the Proxmox API, because every component that calls it runs in the management cluster
  (section 6). A network prepared by the administrator can be named instead (`existingVnet`).
- Paths the platform needs: management cluster to the Proxmox API; management cluster to the API server of every
  workload cluster; tenant nodes to the hosted control plane addresses or ports.
- Not kurnik's job: routing between tenant networks, the management network and the outside. The site provides the
  gateway; the prerequisites check (section 12) tests that the management cluster and a tenant network reach each other.
- Open until the spike S8: which SDN privileges the operator and a tenant token need, whether vnet-level firewall rules
  are enough or rules per VM are needed, and how CAPMOX places a VM on a vnet created after it started.

## 8. Security

- **Credentials:** one platform token per Proxmox cluster (creates pools, users, tokens, ACLs; used only by the tenant
  operator) and three tokens per tenant, one each for CAPMOX, the cloud controller and the CSI controller, each with its
  own role. None of them leaves the management cluster. The required privileges are published as role definitions and
  applied by the operator, starting from the documented least-privilege setups of the three projects.
- **Bootstrap data** reaches a VM as an ISO that CAPMOX uploads; CAPMOX needs to administer the storage that holds it.
  The `ProxmoxEnvironment` names that storage (`bootstrapStorage`). The ISOs hold join secrets, so S3 decides whether
  tenants may share it or each needs its own directory.
- **Access to workload clusters:** OIDC settings are class variables; any issuer works. The admin kubeconfig that
  Cluster API generates stays in the tenant namespace for break-glass use.
- **Hardening:** kubeadm settings aligned with the CIS benchmark, Pod Security Admission `baseline` by default, audit
  logging on, no SSH keys in node images unless a class variable adds one.
- **Supply chain:** release artefacts signed with cosign, SBOMs and build provenance published, images pinned by digest,
  OpenSSF Scorecard and dependency updates in CI.

## 9. Observability

- Conditions and events on every object, following Cluster API conventions; `clusterctl describe cluster` works.
- Metrics: controller-runtime metrics of the operator, Cluster API state metrics, quota usage per tenant.
- Shipped Grafana dashboards: fleet (clusters, versions, health), tenant usage against quota, autoscaler activity.
- Workload clusters get metrics-server, node-exporter and kube-state-metrics; where the metrics go is the user's choice
  (a remote-write URL as a class variable).

## 10. Running without internet

Planned for 0.3 (decided 2026-12-23, decision 0041); before that an installation needs internet access. From then on
the offline path is tested in every release, not a special mode.

1. `kurnik bundle --release X` builds one archive: provider manifests, all images by digest, charts, the CLI. Node images are
   not handed out for now (decision 0041): the user builds them with internet access and carries them over.
2. `kurnik load` verifies signatures and pushes images and charts to any OCI registry the user names, and writes the
   `clusterctl` local repository.
3. Node images contain the Kubernetes images for their version, so a node needs the registry only for add-ons. Classes
   take a registry mirror variable; containerd is configured from it.

## 11. The management cluster

**In 0.1** it runs in kind, on one Linux machine or in the appliance VM, with backups off that machine (decided
2026-12-23, decision 0041). Losing the machine means a restore from the backup. The rest of this section is the design
of the management cluster on Proxmox, which comes in a later release.

- Created by `kurnik init`: a temporary local cluster (kind) installs Cluster API, creates the management cluster on
  Proxmox from an ordinary class, then moves all objects into it (`clusterctl move`). From then on it manages itself
  and upgrades like any other cluster.
- It grows in steps (decided 2026-12-09, decision 0012; all of them after 0.1, decision 0041).
  First: class `standard` with three control-plane nodes,
  without HA registration and anti-affinity; the installer creates its pool and scoped tokens itself and says what is
  missing. Second: that pool and those tokens are adopted as the built-in **system tenant**, so the management cluster has
  a quota and a network like everyone else and the platform token stays with the tenant operator alone. Third: the
  cluster is moved to `standard-ha`; that move is an end-to-end test.
- It needs a backup: etcd snapshots off the cluster, plus the objects in git when GitOps is used. Losing it does not stop
  workloads, but it stops changes, autoscaling and repair, **and the API servers of all hosted clusters**, until it is
  restored. With hosted control planes it also holds their datastores: those are backed up per cluster, and restore is
  part of the end-to-end suite.
- Sizing: three control-plane nodes and a separate, autoscaled node pool that runs only tenant control planes.
- **Hosts.** Three control-plane VMs want three Proxmox nodes. On two nodes plus a quorum device the platform still works,
  but one host carries two of the three etcd members, and its failure stops the Kubernetes API until Proxmox HA has
  restarted them. The installer warns; the docs say it plainly.

## 12. Prerequisites the installer checks

A Proxmox VE 9 cluster with quorum; an API token with the platform role; a storage ID for VM disks; for shared LVM, the
volume group visible on every node with the shared flag set; an SDN zone with a tag range for tenant networks (or prepared vnets), a gateway that routes between them and the
management network, and a free address range; a storage for bootstrap ISOs; for hosted control planes an address range in
the management network (none while the management cluster runs in kind, decision 0037); the three paths of section 7 open; a node image
template (or permission to upload one); time synchronised. Each failed check names what is missing.

## 13. Phases

Each phase ends with the end-to-end suite green on a real Proxmox and a second reconcile that changes nothing. What
needs several Proxmox nodes with shared LVM does not hold back 0.1: it is tested before 1.0, and until then the user docs
call it untested (decided 2026-12-23, decision 0041).

| Phase | Result | Exit criteria |
|---|---|---|
| **P0 spikes** | the unknowns answered | S1 CAPMOX 0.9 creates a kubeadm cluster on Proxmox VE 9 with a supported Cluster API core: 1.15, 1.14 and 1.13 are tried newest first, the first that passes is pinned; S2 proxmox-csi on shared LVM: provision, attach, pod moves to another Proxmox node, expand, delete, and the same across a live migration and an HA restart; S3a, run first: CAPMOX keeps tenants' credentials apart (two clusters in two namespaces with their own tokens are created, scaled and deleted at the same time and each token's log shows only its own pool; `credentialsRef` set by the class without a namespace resolves to the cluster's namespace; a rotated token is picked up without recreating the cluster; a missing or wrong Secret fails with a clear condition and never falls back to the controller's own credentials); S3 tenant-scoped tokens can do everything CAPMOX, the cloud controller and the CSI controller need, and nothing outside the tenant's pool; both controllers work from the management cluster against a remote workload cluster; whether one tenant's token can touch another's volumes on a shared storage ID; whether tenants may share the bootstrap storage; S4 autoscaler from zero with capacity annotations; S5 kube-vip and Cilium L2 on a bridge and on an SDN vnet; S6 Kamaji runs a hosted control plane with CAPMOX kubeadm workers: a pinned edge release, the Kubernetes versions it supports, on the Cluster API core that S1 pinned or the next one down (both providers implement the v1beta2 contract; the Kamaji provider v0.22.0 is built against CAPI 1.13, CAPMOX v0.9.2 against 1.12); if it fails, the order of section 4a applies; S7 Flatcar as the node OS: image-builder builds it for Proxmox, CAPMOX boots it with Ignition bootstrap data, iSCSI and the guest agent work, it needs no SSH key, and it joins a Kamaji control plane; not on the critical path, P1 starts on Ubuntu LTS; S8 a vnet per tenant: created, firewalled and deleted through the Proxmox API with the privileges of section 8, two tenants cannot reach each other |
| **P1 cluster by apply** | ClusterClass `standard` (one or three control-plane nodes) on Ubuntu LTS, add-on set, `kurnik init` with a management cluster in kind, node image build; Flatcar track starts | `kubectl apply` of one file gives a conformant cluster (sonobuoy); upgrade one minor version under load; delete leaves nothing on Proxmox |
| **P2 tenants and quota** | tenant operator, webhooks, per-tenant tokens, a network per tenant with firewall, cloud controller and CSI controller in the management cluster for every class, volume guard | two tenants cannot see, reach or exhaust each other; no Proxmox credential exists inside any workload cluster; a claim beyond the disk quota and a hand-written volume of another tenant are refused; every over-quota request is refused with a clear message; fuzzed admission tests |
| **P3 elastic and resilient** | autoscaling, MachineHealthCheck | a load test scales 0→N→0 inside quota; a node VM is lost and its cluster recovers without a person |
| **P4 hosted control planes** | class `hosted`, per-cluster datastore with backup and restore, an address per cluster (ports while the management cluster runs in kind, decision 0037), the controllers of P2 reused, tenant isolation in the management cluster | a hosted cluster is ready in under 5 minutes; no Proxmox credential exists inside it; the management cluster is destroyed and restored with every hosted cluster's API back; one tenant's control plane cannot reach another's |
| **P5 releases** | signed releases, docs site | open: it was the release N-1 → N upgrade job, which is in 0.4 now (decision 0041) |
| **P6 public 0.1** | governance files, contribution guide, security policy, example GitOps repository, dashboards | an outsider installs it from the docs on their own Proxmox |
| **0.2** | customer-oriented web console, managed monitoring per tenant (section 13a) | a tenant user who has never used `kubectl` creates a cluster, sees its health and gets an alert |
| **0.3 to 1.0** | Offline bundle (0.3, decision 0041); release N-1 → N upgrade job in CI and Flatcar as the default node OS (0.4, decision 0041); Day-2 features, a stable API and the criteria for 1.0, as planned in `dev-docs/roadmap.md` (decided 2026-12-21); import into Rancher moves there from "Later", with Rancher outside the management cluster (decision 0044) | install and upgrade with egress blocked (0.3); the suite passes on several Proxmox nodes with shared LVM, which makes that a supported storage (before 1.0); see the roadmap |
| **After 0.1, release not chosen** | the management cluster on Proxmox as system tenant; `standard-ha` with HA registration and anti-affinity (in CAPMOX upstream or as a carried patch) (decision 0041) | the management cluster changes class without an API outage; a Proxmox host is powered off and every cluster recovers without a person |
| **Later** | volume snapshots, one shared address for hosted API servers, RKE2 flavour (CAPRKE2; names of classes and add-on sets leave room for it), k0rdent integration | on demand |

### Effort (rough estimate)

Made on 2026-12-09; the parts of P1 to P5 that decision 0041 moved behind 0.1 are still counted here.

| Phase | Person-months |
|---|---|
| P0 | 1-1.5 (two more spikes: Flatcar, tenant networks) |
| P1 | 1.5-2 |
| P2 | 4-6 (a network per tenant adds 1-1.5; the volume guard 0.5-1; the controllers in the management cluster 0.5, moved from P4) |
| P3 | 2-3 |
| P4 hosted control planes | 1.5-2.5 |
| P5 | 1.5-2 |
| P6 | 1-1.5 |
| **Total to a public 0.1** | **12.5-18.5** |
| **Afterwards** | the work of about one person permanently, done by one part-time human maintainer with AI agents (Q7): three Kubernetes minor releases a year, Cluster API and Proxmox releases, CVEs, issues and reviews of a public project |

### Test environment

The project needs a real Proxmox VE 9 cluster to test against: at least two nodes (three to test control-plane spreading
properly), shared storage of the kinds it claims to support (at least shared LVM over iSCSI and one of Ceph or NFS), an API
token, a routable address range, and a CI runner that reaches the Proxmox API. A nested Proxmox in CI covers API-level
tests on every pull request; the hardware run covers storage, HA and performance per release. Its part that
needs several nodes with shared LVM starts before 1.0; 0.1 does not wait for it (decision 0041).

## 13a. Release 0.2: console and managed monitoring

Decided 2026-12-09: both are part of the product, in the release after 0.1. This section fixes the intent and what 0.1
must not block. The console is built alongside 0.1 (decision 0024); monitoring is designed when 0.1 is close. Nothing here was verified against a running system and the
candidates named are **(unverified)**.

**Web console**
- For the tenant's people first, not for the platform operator: sign in, see my clusters and my quota, create, scale,
  upgrade and delete a cluster, get a kubeconfig, read what is wrong in plain words.
- A client of the management cluster's Kubernetes API and nothing else. It has no state and no privileges of its own: a
  user can do in the console exactly what their RBAC allows with `kubectl`, and every action is the same `Cluster` or
  `Tenant` object a GitOps repository would hold (shown to the user, so the console teaches the API).
- Sign-in through OIDC, mapped to tenant owners.
- Dashboards inside the console: cluster health, node pools and autoscaling, usage against quota, storage.
- An operator view comes second: fleet, versions, tenants, capacity of the Proxmox clusters.
- Base: Headlamp with a kurnik plugin (decision 0024).
- In English, localisable: every string in a message catalogue; platform messages are translated by their stable reason.

**Managed monitoring**
- Each tenant gets metrics, alerts and dashboards for its clusters without installing anything: collection is part of
  the cluster class, storage and alerting run in or beside the management cluster, isolated per tenant.
- Default alerts for what the platform is responsible for (nodes, control plane, storage, autoscaling at its limit,
  quota nearly used); tenants choose where notifications go. Alert rules of
  their own come after 0.2 (decided 2026-12-29, decision 0047).
- Logs are not in 0.2; they come in a later release (decided 2026-12-18, decision 0031).
- Retention and volume count against a tenant quota, like everything else.
- Still possible: send metrics elsewhere (the remote-write variable of 0.1) and use no managed monitoring at all.
- The storage backend is Grafana Mimir behind a gateway that sets the tenant from the caller's credential (decided
  2026-12-17/18, decision 0031). Its S3-compatible object store is one kurnik deploys by default, or the site's own
  when the installation names one. The Tenant quota gets a metrics part set by the administrator.

**What 0.1 must already do for this**
- Everything the console needs is in object status and conditions, never only in logs or metrics.
- The additions of the console contract (`dev-docs/contracts/console-api.md`, decision 0024).
- Quota usage and cluster state are exposed per tenant (section 9), with labels that a multi-tenant backend can use.
- Tenant owners are subjects of an identity provider from the start (section 3.1), so OIDC sign-in needs no migration.

**Effort**: a first guess of 4-7 person-months for both, on top of the total for 0.1; to be replaced by an estimate
when the two spikes are done.

## 14. How the project is run

Apache-2.0. Go, kubebuilder, controller-runtime. APIs start at `v1alpha1` with conversion webhooks planned before `v1beta1`.
Architecture decision records in the repository. DCO sign-off, a security policy with private
reporting, and a code of conduct before the first public release (decision 0041).
A new Kubernetes minor is supported within about four weeks **after the last pinned component supports it** (Cluster API
core, Kamaji for the class `hosted`, the add-ons), per class, so `standard` does not wait for Kamaji; a target, not a
guarantee. A published compatibility matrix (Kubernetes × Cluster API × CAPMOX × Proxmox VE × add-ons) names exact versions.
**Cluster API core** (decided 2026-12-09, decision 0013): a release pins the newest supported core release on which the
end-to-end suite passes with every provider. Where CAPMOX has not yet stated support for it, kurnik's own suite is the
evidence, the version bump is contributed to CAPMOX, and it is carried as a patch under the rule below if it stalls. CNCF conformance results published per release. No feature without an end-to-end test.

**Patches against other projects (decided 2026-12-09): upstream first, at most two of our releases.** A patch against
CAPMOX, the CSI plugin, Kamaji or any other dependency is carried only after its upstream pull request is open, and it is
listed in `PATCHES.md` with that link and the release it first shipped in. If upstream has not merged it after two kurnik
releases (about half a year), the maintainer decides explicitly and records it: drop the feature, or own a fork with
everything that means.

**People (decided 2026-12-09): one human maintainer, part time, with AI agents.** The human decides, reviews and
approves; agents implement, test and do routine releases. Consequences: the phase table is held strictly, the project
promises no response times on issues, every routine task (release, dependency bump, compatibility matrix) is a pipeline
an agent can run, and the bus factor of one is a stated risk until a second maintainer joins.

## 15. Risks and open questions

**Risks**
1. **CAPMOX is the foundation and it lags.** It states Cluster API 1.11-1.12, both end of life, while 1.15 is current, is
   pre-1.0, and its governance beyond one company is not documented. Mitigation: run it on a supported core proven by our
   own suite (section 14), contribute early (P0 opens the
   conversation with its maintainers), and keep our own code independent of its internals. If upstream stalls, a fork
   becomes a real cost.
2. **Proxmox VE 9 support in CAPMOX is not stated anywhere.** S1 answers it.
3. **Shared LVM in the CSI plugin is unproven**, and the plugin and the cloud controller have essentially one maintainer.
4. **ClusterClass is beta.** Its API may still change; our classes would follow.
5. **No hard quotas in Proxmox.** Enforcement is admission, the volume guard and token scope, and it holds only while
   tenant tokens stay in the management cluster. Anyone with the platform token bypasses it.
6. **The management cluster is a new critical system**, and with hosted control planes a shared one: its outage is an
   API outage for every hosted cluster. Backup, restore and upgrade of it must be tested as hard as the product itself.
7. **Scope.** "Cloud native, with everything" grows without bound. The phase table is the scope; additions go to "Later".
8. **Sustaining a public project** costs more than building it: issues, reviews, releases, security reports.

**Open questions**
- **Q1 Name, licence, home: closed** (2026-12-09). Name **kurnik**, licence Apache-2.0, home: the founder's personal
  GitHub account at first; a move to an organisation later changes image and Go module paths, so do it before 0.1 if at
  all. Name checks on 2026-12-09: no Kubernetes or infrastructure project of that name found on GitHub; `kurnik.pl` was a
  Polish online games site (another field); the GitHub account name `kurnik` is taken (not needed while the project
  lives in a personal account); `kurnik.io` and `kurnik.dev` are registered by others. API group and domain: **`kurnik.run`** (decided
  2026-12-09); the registry's RDAP answered "not found" for it on that day and it has no DNS records **(price, registrar
  and trademarks not checked)**. It must be registered before the first public commit, because an API group cannot be
  renamed later without migrating every object.
- **Q2 Default node OS: closed** (2026-12-09). **Flatcar Container Linux**: immutable, no package manager, nodes are
  replaced, never patched. What it costs: bootstrap data is Ignition, which in the kubeadm bootstrap provider is an alpha
  feature behind a gate (section 16), and Flatcar lists Proxmox VE as a community platform without release tests. The
  spike S7 proves the path; if it fails, Ubuntu LTS is the fallback for 0.1 and Flatcar moves to "Later".
  Amended 2026-12-09 (decision 0014): P1 to P3 are built on Ubuntu LTS, the reference path of image-builder, kubeadm and
  CAPMOX. Flatcar runs as a parallel track against the same suite and becomes the default before 0.1 when it is green.
  Ubuntu LTS stays a supported node OS in 0.1 either way.
  Amended 2026-12-23 (decision 0041): Ubuntu LTS is the default in 0.1 and Flatcar a choice; Flatcar becomes the default
  in 0.4.
- **Q3 Kubernetes flavour: closed** (2026-12-09). kubeadm only until 0.1; RKE2 is "Later", on demand.
- **Q4 Tenancy depth for 0.1: closed** (2026-12-09). Pool, token, quota and a network per tenant (section 7, spike S8).
- **Q5 Fork policy: closed** (2026-12-09). Upstream first, at most two of our releases (section 14).
- **Q6 Hosted control planes: closed.** Decided 2026-12-09: before 0.1, with Kamaji on pinned edge releases. If S6
  fails and Kamaji cannot be made to work, `hosted` moves to 0.2; k0smotron is evaluated then (section 4a).
- **Q7 People: closed** (2026-12-09). One human maintainer, part time, with AI agents (section 14).

## 16. Facts checked on 2026-12-09

| Subject | Finding |
|---|---|
| Cluster API | v1.15.0 (2026-12-08). Supported: 1.15, 1.14; 1.13 in maintenance until 1.16; 1.12 end of life since 2026-12-08. Kubernetes 1.36 needs CAPI 1.13.1 or newer, 1.37 needs 1.13.6 or 1.14.1; 1.12 ends at Kubernetes 1.35. v1beta1 deprecated since 1.11, removed in 1.16 (April 2027). ClusterClass beta, on by default. In-place updates exist since 1.12, maturity not verified. MachinePool GA not verified |
| CAPMOX | v0.9.2 (2026-11-03), five releases in 2026. v1beta2 contract; CAPI 1.11 and 1.12 stated, `go.mod` pins 1.12.11. `ProxmoxCluster.spec.credentialsRef` (a Secret reference that may name another namespace; without it the controller's own credentials are used), flavour `external-creds`. Bootstrap data as an ISO on a storage it administers. ClusterClass templates shipped. Fields: `pool`, `vmIDRange`, `tags`, `allowedNodes`, memory-based scheduler. No HA registration, no anti-affinity, no capacity status. Documented least-privilege roles. Proxmox VE 9 support, governance and roadmap: not verified |
| IPAM in-cluster provider | v1.1.1 (2026-09-16) |
| CAAPH | v0.6.6 (2026-11-18) |
| image-builder | has a Proxmox builder (Ubuntu 22.04/24.04/26.04, Rocky 9, CentOS 9/10, Flatcar); `make build-proxmox-flatcar` is documented, metadata source `proxmoxve` |
| Flatcar with CAPMOX | CAPMOX v0.6.0: "This release adds support for Flatcar"; `templates/cluster-template-flatcar.yaml` uses `format: ignition`. The machine API has no Ignition field and the docs do not say how the data reaches the VM **(mechanism not verified)** |
| Ignition in the kubeadm bootstrap provider | "Experimental Feature: Ignition Bootstrap Config (alpha)", gate `KubeadmBootstrapFormatIgnition` (`EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true`); Ignition v2, "tested with Flatcar Container Linux only". Checked in the 1.11 and 1.13 docs, 1.12 not checked |
| Flatcar on Proxmox VE | Flatcar docs: "not an officially supported platform at this time because the release tests don't run for it"; config is Ignition in the `user-data` of a snippet, not usable together with cloud-init. Whether the image ships `iscsid` and the QEMU guest agent: **not verified** |
| Flatcar workers with Kamaji | nothing stated by the Kamaji provider; expected to follow from the bootstrap provider **(not verified)** |
| cluster-autoscaler, Cluster API provider | annotations `cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size` / `-max-size`; scale-from-zero by `capacity.cluster-autoscaler.kubernetes.io/cpu` and `/memory`, or capacity in the template status |
| proxmox-csi-plugin | v0.23.0 (2026-11-30). Expansion supported. Snapshots: experimental, `root@pam` only, full copy, not on shared storage. Controller takes `--kubeconfig` to run outside the cluster; the node plugin takes no Proxmox configuration. Multi-tenancy guide: no ownership check in the controller, no quota, one storage entry per tenant. Zone label optional on shared-only storage; shared volumes are region-scoped. Shared LVM/iSCSI not in the README; shared-storage issues #564, #589, #635 closed in 2026; #619 (LVM with volume-chain snapshots) open. Privilege list not verified |
| proxmox-cloud-controller-manager | v0.16.1 (2026-09-28). Documented privileges `VM.Audit VM.GuestAgent.Audit Sys.Audit` on `/`; running it outside the cluster it serves: not verified |
| Proxmox VE | 9.3 (2026-11-25, one source). HA resource affinity rules since 9.0. Snapshots as volume chains on thick LVM: preview in 9.0, production-ready in 9.3 |
| Talos Cluster API providers | community maintenance since 2026-08-19; vendor recommends Omni |
| Karpenter for Cluster API | v0.3.0, "experimental proof of concept" |
| Seagate Exos X CSI (lists Dell ME4/ME5) | archived 2026-08-18 |
| Kamaji and its Cluster API provider | provider carries the v1beta2 contract label, built against CAPI 1.13.4; Proxmox example uses v1beta1 objects and Kubernetes 1.29.7; Kamaji main branch builds against Kubernetes 1.37.3 libraries |
| k0smotron | v2.3.3 (2026-12-04), Apache-2.0. Works with any infrastructure provider for workers: not verified |
| Kubernetes | 1.37.4; end of life 1.35 on 2027-02-28, 1.36 on 2027-06-28, 1.37 on 2027-10-28 |
| Cilium, kube-vip, Hauler | v1.20.5, v1.3.2, v2.1.2 |
| Similar platforms | Gardener: no Proxmox extension found. k0rdent: no native Proxmox provider. Kubermatic: experimental Proxmox support in machine-controller only. Claudie: none. Rancher Turtles: CAPMOX not on the certified list. Cozystack (CNCF Sandbox): runs on bare metal; Proxmox not verified. Omni's Proxmox provider is not Cluster API |

Not verified and marked in the text: everything in the spike list, including how CAPMOX behaves with credentials per
cluster (the field exists; the per-tenant token model depends on its behaviour, spike S3a) and running the cloud
controller and the CSI controller outside the workload cluster (S3).
