# Proposal 0001: closing the gaps found in the spec review

Status: **accepted** by the product owner on 2026-12-09. Every recommendation
below was taken, and volume snapshots were dropped from 0.1. The outcome is
recorded in decisions 0010 to 0017 and in the spec and the plan; this document
keeps the reasoning and the options that were not taken.

| Gap | Chosen | Record |
| --- | --- | --- |
| 1, 2 | Controllers always in the management cluster | [0010](../decisions/0010-proxmox-credentials-stay-in-management-cluster.md) |
| 3 | Volume guard | [0011](../decisions/0011-volume-guard.md) |
| 4, 8 | Management cluster grows in steps, as a system tenant | [0012](../decisions/0012-management-cluster-grows-in-steps.md) |
| 5 | Newest supported Cluster API core that passes our suite | [0013](../decisions/0013-cluster-api-core-version.md) |
| 6 | Spike S3a, run first | spec section 13 |
| 7 | Ubuntu LTS first, Flatcar as a parallel track | [0014](../decisions/0014-ubuntu-first-flatcar-track.md) |
| 7 | Fix Kamaji, else `hosted` in 0.2 | [0015](../decisions/0015-hosted-fallback.md) |
| N1 | No volume snapshots in 0.1 | [0016](../decisions/0016-no-volume-snapshots-in-0.1.md) |
| 8 | Addresses by claim, one address per hosted cluster | [0017](../decisions/0017-addresses-by-claim.md) |

Date: 2026-12-09. Scope: the eight gaps reported in the review of
[spec.md](../spec/spec.md) and [plan.md](../plan.md).

## 1. What was checked first

Read on 2026-12-09 from the upstream repositories (default branches). Nothing
was run: there is no test Proxmox yet. "Unverified" below means "needs a
spike".

| Subject | Finding | Source |
| --- | --- | --- |
| CAPMOX credentials per cluster | `ProxmoxCluster.spec.credentialsRef` exists in `v1alpha2` ("If not supplied then the credentials of the controller will be used"); flavour `external-creds` documents it. It is a `SecretReference`, so it **may name another namespace** | `api/v1alpha2/proxmoxcluster_types.go`, `docs/Usage.md` |
| CAPMOX and Cluster API | `go.mod` on `main` pins Cluster API v1.12.11; the README matrix still ends at 1.12 | `go.mod`, `README.md` |
| Cluster API support | v1.12 is **EOL since 2026-12-08**; v1.13 is in maintenance mode and goes EOL when v1.16 ships (April 2027); v1.14 and v1.15 are supported | `docs/book/src/reference/releases/releases.md` |
| Cluster API and Kubernetes | v1.12 ends at Kubernetes 1.35. Kubernetes 1.36 needs CAPI >= 1.13.1, Kubernetes 1.37 needs >= 1.13.6 or >= 1.14.1 | `versions.md` on `release-1.12` and `main` |
| Contracts | CAPMOX `v1alpha2` and the Kamaji control plane provider both carry the **v1beta2** contract label. The removal of v1beta1 in CAPI 1.16 touches neither | CAPMOX README; Kamaji provider `config/crd/kustomization.yaml` |
| Kamaji provider | built against Cluster API v1.13.4. Its Proxmox example still uses `cluster.x-k8s.io/v1beta1`, `ProxmoxCluster` `v1alpha1` and Kubernetes 1.29.7, so the pairing is documented but stale | `go.mod`, `docs/providers-proxmox.md` |
| Kamaji and Kubernetes | `master` builds against `k8s.io/kubernetes` v1.37.3. The published support row is old (26.3.2-edge: tenant 1.30 to 1.35). The row for the current edge release: unverified | `go.mod`, `docs/content/reference/versioning.md` |
| CSI controller outside the cluster | the controller binary has `--kubeconfig` ("if the provisioner is being run out of cluster"). The node plugin takes no Proxmox configuration at all | `cmd/controller/main.go`, `cmd/node/main.go` |
| CSI and tenants | upstream says it plainly: "The controller does not enforce tenant ownership", "the security boundary is the Proxmox ACL of that token", and "No per-tenant quota": a tenant token allocated a 1 TiB image in a pool with 182 GiB free. Its tenant model needs **one storage entry per tenant** | `docs/multi-tenancy.md` |
| CSI snapshots | "experimental", "requires root access to Proxmox API (root@pam)", a full copy, and not supported on shared storage | `docs/volumesnapshot.md`, `docs/multi-tenancy.md` |
| Cloud controller privileges | `VM.Audit VM.GuestAgent.Audit Sys.Audit`, documented on `/` | `docs/install.md` |
| CAPMOX least privilege | needs `PVEDataStoreAdmin` on a storage "suitable for ISO images for cloud-init", `Sys.Audit` on `/` and `/nodes`, and `PVESDNUser` on one vnet path. Bootstrap data travels as an ISO, not as a snippet | `docs/advanced-setups.md` |
| CAPMOX Flatcar flavour | `format: ignition`; "Make sure to define at least one ssh key ... or the cluster will fail to provision" | `docs/Usage.md`, `templates/cluster-template-flatcar.yaml` |

Three of these are new problems, not in the review:

- **N1.** The spec promises snapshots (sections 2.1, 6, spike S2). With a
  tenant-scoped token they cannot work today.
- **N2.** The spec lets several tenants use the same Proxmox storage ID
  (`storage: [san, local-lvm]`). The CSI role needs `Datastore.Allocate`,
  which on a shared storage ID is expected to give one tenant's token access
  to every volume in it (unverified; reading of the Proxmox access check).
  Upstream avoids this with one storage entry per tenant, which a shared-LVM
  SAN cannot give without one volume group per tenant.
- **N3.** `credentialsRef` can point into another namespace. A tenant allowed
  to write `ProxmoxCluster` objects could borrow another tenant's token.

## 2. Gap 1: the Proxmox token ends up inside workload clusters

Section 3.3 says the token "lives only in the management cluster"; section 6
puts it into every `standard` cluster for the CSI controller and the cloud
controller. A tenant who is cluster-admin reads it and can then talk to
Proxmox directly: create VMs (no quota check), allocate disks (no cap, see
the table) and, by N2, possibly touch other tenants' volumes.

| Option | What it means | Cost |
| --- | --- | --- |
| A. Accept it | Correct section 3.3 to match section 6 | Quota becomes advisory for any tenant willing to use the token. Contradicts principle 4 |
| B. One narrow token per component, still in the cluster | CSI token without `VM.Allocate`, cloud controller token read-only | Closes the VM bypass, not the disk bypass and not N2 |
| **C. Controllers always in the management cluster** | For every class, the cloud controller and the CSI controller run in the tenant's namespace of the management cluster and reach the workload API through its kubeconfig. Only the CSI node plugin, which holds no Proxmox credential, runs in the workload cluster | Two small pods per cluster in the management cluster. The upstream charts assume in-cluster, so kurnik ships its own manifests and offers the option upstream. CAAPH cannot install them (it installs into the workload cluster), so the tenant operator creates them. This is the work package W15, moved from P4 to P2 |

**Recommendation: C, with the tokens of B.** It makes section 3.3 true, it is
work P4 needs anyway, and `hosted` and `standard` then differ only in where
the API server runs. Each tenant gets three tokens (CAPMOX, CSI, cloud
controller), each with its own role, all in the management cluster only.

To prove in S3: the cloud controller runs with `--kubeconfig` against a remote
cluster (expected, it is the standard cloud-provider framework; unverified),
and what the cloud controller's `Sys.Audit` needs when the token is scoped.

## 3. Gap 2: the tenant firewall blocks what the in-cluster controllers need

Follows from gap 1.

| Option | Cost |
| --- | --- |
| A. Open the Proxmox API (8006) from tenant networks | Every tenant workload can reach the hypervisor API, with a token at hand |
| **B. Nothing in a tenant network talks to Proxmox** (follows from 1C) | None beyond 1C |

**Recommendation: B.** Section 7 stays as written. Needed paths become:
management cluster to Proxmox API; management cluster to each workload API
(already needed by Cluster API and the autoscaler); tenant nodes to hosted
control plane addresses. The prerequisites check tests exactly these.

## 4. Gap 3: the tenant can edit the disk quota

The `ResourceQuota` on claims lives in the tenant's own cluster, where the
tenant is cluster-admin. Proxmox has no storage quota to fall back on
(upstream points to Proxmox bugzilla #7625, open).

| Option | What it means | Cost |
| --- | --- | --- |
| A. Keep it, call disk quota "soft" | Document that `diskGiB` is honoured only by cooperative tenants | Contradicts "a hard quota" in section 1 |
| B. Measure and react | The operator sums real volume sizes per tenant from Proxmox and refuses new clusters and scale-ups while over quota | Detects, does not prevent: the disk is already full |
| **C. A volume guard in front of the CSI controller** | With 1C the CSI controller runs where the tenant cannot reach it. A small CSI proxy between the provisioner/resizer sidecars and the plugin checks `CreateVolume` and `ControllerExpandVolume` against the tenant's remaining `diskGiB`, and checks on publish and delete that the volume belongs to the tenant (volume names carry a per-tenant `controllerVmID`) | New code, about 0.5 to 1 person-month, in the provisioning path only (not the I/O path). The ownership check also closes N2 |
| D. One storage entry per tenant | Upstream's model | Works for Ceph RBD namespaces and NFS directories; not for shared LVM without a volume group per tenant. No quota either |

**Recommendation: C, plus B as the accounting behind tenant status.** The
in-cluster `ResourceQuota` stays as a convenience that fails early with a
readable message. The ownership check is offered upstream first (decision
0007); the quota check needs kurnik's tenant accounting and stays ours. D is
documented as the stronger isolation for sites that can afford it.

If C is too much for 0.1, the honest alternative is A plus B and the word
"soft" in the spec.

## 5. Gap 4: phase order

`kurnik init` (P1) creates the management cluster from `standard-ha`, which
arrives in P3, and gives it a pool and a token, which arrive with tenants in
P2.

| Option | Cost |
| --- | --- |
| A. Move `kurnik init` to P3 | P1 and P2 run on a throwaway kind cluster; the self-managed path is tested late |
| B. Pull HA registration and anti-affinity into P1 | P1 then waits for CAPMOX upstream work |
| **C. Grow the management cluster in steps** | P1: `standard` accepts 1 or 3 control-plane replicas; `kurnik init` uses 3, without HA registration or anti-affinity, and warns. It creates the pool and a scoped token itself, with the same library the operator uses later. P2: that pool and token are adopted as a built-in system tenant. P3: the management cluster is rebased onto `standard-ha`; the rebase is an end-to-end test |

**Recommendation: C.** Each phase ends with a management cluster that manages
itself, and the upgrade path of the most critical cluster is exercised twice
before 0.1.

## 6. Gap 5: the version knot

What section 1 changes: the knot is looser than the spec says, but the pin
the spec implies is dead.

- Both providers implement the v1beta2 contract, so any Cluster API core
  from 1.11 on accepts both, and the removal of v1beta1 is not our problem as
  long as kurnik writes `v1beta2` objects.
- The only core releases CAPMOX states as tested (1.11, 1.12) are EOL and
  stop at Kubernetes 1.35, itself EOL on 2027-02-28. The spec's example
  `v1.36.8` cannot be created on them.

| Option | Cost |
| --- | --- |
| A. Pin CAPI 1.12 as CAPMOX states | Unsupported core, Kubernetes 1.35 at most. Not viable |
| **B. Run a supported core, tested by us** | kurnik pins the newest supported Cluster API core on which the end-to-end suite passes with CAPMOX and the Kamaji provider. CAPMOX is then "not tested upstream, tested by kurnik". The bump goes upstream; if it stalls it is a carried patch under decision 0007 |
| C. Wait for CAPMOX | No date exists |

**Recommendation: B.** S1 and S6 change from "find one version both accept"
to a matrix: core 1.15, 1.14, 1.13 against CAPMOX v0.9.2 and the Kamaji
provider, newest first, stop at the first green.

Kubernetes versions: the example stays `v1.36.x` only if B holds; the release
matrix, not the spec, names exact versions. The promise in section 14
("within about four weeks") becomes: **a new Kubernetes minor within about
four weeks after the last pinned component supports it**, per class, so
`standard` need not wait for Kamaji. Stated as a target, not a guarantee.

## 7. Gap 6: per-cluster credentials

No longer unverified on paper: the field exists and is documented (section
1). What remains is behaviour, and N3.

**Recommendation:** keep it an explicit spike, run first because everything
in P2 rests on it, as **S3a** with these exit criteria:

1. Two clusters in two namespaces, each with its own token, created,
   scaled and deleted at the same time; each token's audit log shows only
   its own pool.
2. `credentialsRef` set by the ClusterClass with a name and no namespace
   resolves to the cluster's namespace.
3. Rotating a token (new Secret content) is picked up without recreating the
   cluster.
4. A cluster whose Secret is missing or wrong fails with a clear condition
   and never falls back to the controller's own credentials. If it does fall
   back, CAPMOX runs with no credentials of its own.

For N3: tenant owners get RBAC for `Cluster` only, not for CAPMOX objects;
the webhook refuses a `Cluster` without a managed topology and any
`ProxmoxCluster` in a tenant namespace whose `credentialsRef` names another
namespace.

## 8. Gap 7: stacked risk

Flatcar (Ignition is alpha in the kubeadm bootstrap provider), Kamaji (edge
builds only) and the bootstrap storage are all on the critical path at once.

| Item | Proposal |
| --- | --- |
| Flatcar | **Build P1 to P3 on Ubuntu LTS**, the reference path of image-builder, kubeadm and CAPMOX. Flatcar runs as a parallel track against the same suite and becomes the default when it is green, before 0.1. Decision 0004 keeps its goal (Flatcar is the 0.1 default) but stops blocking P1. Cost: two images in CI for a while; gain: Ubuntu as second OS comes for free instead of "Later". S7 adds: does the Flatcar flavour really need an SSH key (section 8 of the spec forbids one) |
| Kamaji fallback | k0smotron is a weak fallback: k0s control planes, kubeadm workers unverified, Proxmox undocumented. Proposed order if S6 fails: another Kamaji edge and core combination; then a self-built Kamaji from a pinned commit with our fix (allowed, section 4a); then **`hosted` moves to 0.2**. k0smotron is evaluated only at that point. With 1C the standard classes already keep tokens out of tenant clusters, so 0.1 without `hosted` loses cost savings, not security |
| Bootstrap storage | Not snippets: CAPMOX uploads an ISO and needs `PVEDataStoreAdmin` on that storage. Add `bootstrapStorage` to `ProxmoxEnvironment`. Bootstrap ISOs hold join secrets, so S3 answers whether tenants may share that storage or need a directory each. How Ignition data is delivered stays in S7 |
| Snapshots (N1) | Remove `VolumeSnapshot` from the 0.1 promise and from the exit criteria of S2; keep it as an observation in S2 and a candidate upstream contribution |

**Recommendation:** all four. The first is a change to how decision 0004 is
carried out, so it needs the product owner explicitly.

## 9. Gap 8: open details

**The management cluster's own pool and token.** A built-in system tenant
(gap 4, option C): own pool, own scoped tokens, own quota, own network. The
platform token stays with the tenant operator only, as section 8 says.

**A tenant's addresses across its clusters.** No slicing. Two ranges in the
tenant spec and allocation by claim:

- `addresses`: one `InClusterIPPool` for all node addresses of all the
  tenant's clusters, plus one address per `standard` cluster for the API
  server, claimed by the operator when the cluster is admitted.
- `loadBalancerAddresses`: a second pool. A cluster asks for a number of
  addresses (class variable, small default); the operator claims them and
  renders the Cilium pool from the claimed addresses.

Alternative: a fixed CIDR slice per cluster. Simpler to read, but it wastes
addresses and caps the cluster count by arithmetic rather than by quota.

**API addresses of hosted clusters.**

| Option | Cost |
| --- | --- |
| **A. One address per hosted cluster** from a range in `ProxmoxEnvironment` (`hostedControlPlaneAddresses`), served by Cilium LB IPAM in the management cluster | One address per cluster in the management network; the tenant firewall allows that range |
| B. One shared address with routing by server name | Saves addresses; konnectivity and the API both have to pass through it; unverified with Kamaji |

**Recommendation: A for 0.1**, B as "Later" for sites short of addresses.

## 10. What changes if accepted

| Item | Spec | Plan | Decisions |
| --- | --- | --- | --- |
| 1C, 2B | sections 2 (diagram), 3.3, 4a, 6, 7, 8 | W15 moves to P2 and serves all classes; S3 extended | new record |
| 3C | sections 2.2 (a fifth new component), 3.3, 6; effort +0.5 to 1 | new package for team 3 in P2 | new record |
| 4C | sections 11, 13 | W21 and W10 reworded; system tenant in W7 | none |
| 5B | sections 2.1, 13 (S1, S6), 14, 15 (risk 1), 16 | S1, S6 | amend 0002, 0003 |
| 6 | sections 3.1, 13 (S3a), 16 | S3a first, team 2 with 3 | none |
| 7 | sections 6, 13, 15 (Q2, Q6) | W4, W5 on Ubuntu first; Flatcar track | amend 0003, 0004 |
| 8 | sections 3.1, 4a, 7, 11 | W6, W7, W13 | none |

Rough effect on effort: +0.5 to 1 person-month for the volume guard; the
rest moves work between phases rather than adding it.
