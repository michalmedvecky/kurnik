# Work plan and team split

Status: proposal for the product owner's review. Nothing in this plan starts
until the product owner says so.

This plan turns the [specification](spec/spec.md) into work packages per team
and an order of work. Phases `P0`-`P6`, their exit criteria and the spikes
`S1`-`S8` with `S3a` are the spec's (section 13); they are not repeated here. Teams and
rules are in [AGENTS.md](../AGENTS.md).

## 1. Summary

- Seven phases to a public `v0.1.0`, each ending in a gate with the exit
  criteria of the spec. Pace is set by gates, not dates.
- P0 comes first and alone: nine spikes on a real Proxmox VE 9 cluster
  answer what the design could not verify. S3a goes first, because the whole
  tenant model rests on it. Several decisions have a written fallback that a
  failed spike triggers (decisions 0003 with 0015, 0004 with 0014).
- Nothing can be tested before a test cluster is listed in
  [resources.md](resources.md). That is the first thing needed from the
  product owner (section 5).
- Teams 1, 2 and 3 build the product; team 5 builds the ground they stand on
  (CI, end-to-end suite, releases); team 4 owns the first-run experience and
  the docs.

## 2. Work packages per team

Changed on 2026-12-23 ([decision 0041](decisions/0041-scope-of-0.1.md)): 0.1
no longer waits for W11, W12 and W17, for `standard-ha` in W10, for a management
cluster on Proxmox in W7, W13 and W21, for the upgrade job in W16, or for
Flatcar as the default in W24. The column "Phase" shows
where they went.

Owner is the team that delivers and answers for it; "with" teams review or
contribute a part. Every package becomes one or more issues labelled
`team:<n>` and ends in pull requests that state which exit criteria they meet.

### Team 5: DevOps and test

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| W0 | Repository bootstrap | P0 | 1, 2 | Go module, kubebuilder layout, `scripts/check`, CI (lint, test, licence, vulnerabilities), CONTRIBUTING updated |
| W1 | Test cluster onboarding | P0 | | `resources.md` lists the Proxmox test cluster, its storage, address ranges and where credentials are kept |
| W2 | End-to-end harness | P1 | 1 | A suite that creates, checks, upgrades and deletes a cluster and proves nothing is left on Proxmox; runs per release on hardware |
| W3 | Nested Proxmox in CI | P2 | | API-level tests on every pull request |
| W16 | Releases | P5; upgrade job 0.4 | 4 | Signed releases, dependencies pinned by digest, compatibility matrix; the release N-1 to N upgrade job is in 0.4 (decision 0041) |
| W19 | Docs-only installation test | P6 | 4 | A tester installs from `docs/` on a fresh Proxmox; every gap is an issue |

### Team 1: Clusters

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S1 | Spike: CAPMOX with a supported Cluster API core on Proxmox VE 9 | P0 | 3 | Report; the core version pinned (1.15, 1.14, 1.13 tried newest first); decision record |
| S4 | Spike: autoscaler from zero | P0 | | Report |
| S5 | Spike: kube-vip and Cilium L2 on a bridge and a vnet | P0 | 2 | Report |
| S6 | Spike: Kamaji with CAPMOX kubeadm workers | P0 | 3 | Report; pinned versions; decision 0003 confirmed, or the order of decision 0015 started |
| S7 | Spike: Flatcar as node OS | P0 | 3 | Report, including whether an SSH key is needed; starts the Flatcar track (decision 0014); does not block P1 |
| W4 | Node image build | P1 | 5 | `kurnik image`: reproducible Ubuntu LTS image per Kubernetes version; the Flatcar image is built by the same command as its track advances |
| W24 | Flatcar track | P1-P4; default 0.4 | 5 | The suite runs on Flatcar beside Ubuntu LTS; Flatcar becomes the default node OS in 0.4 (decision 0041) |
| W5 | Class `standard` and the add-on set | P1 | 2, 3 | Cluster class contract; one or three control-plane nodes; conformant cluster from one file |
| W10 | Class `standard-ha`, autoscaling, health checks | P3; `standard-ha` after 0.1 | 3, 4 | Scale 0 to N to 0 inside quota; recovery from a lost host; the management cluster moved from `standard` to `standard-ha` without an API outage |
| W13 | Class `hosted` | P4 | 2, 3 | Kamaji control planes with datastore backup and restore; an address per cluster from the environment's range, or ports while the management cluster runs in kind (decision 0037); the controllers of W15 reused |

### Team 2: Tenancy

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S3a | Spike: CAPMOX keeps tenants' credentials apart | P0, first | 3 | Report against the four exit criteria of the spec; a failure stops P0 with a proposal |
| S3 | Spike: what tenant-scoped tokens can and cannot do | P0 | 3 | Privilege list per component (CAPMOX, CSI controller, cloud controller); both controllers run from the management cluster; answers on shared storage IDs and on the bootstrap storage |
| S8 | Spike: a vnet per tenant | P0 | 1 | Report: privileges, firewall level, CAPMOX on a new vnet |
| W6 | APIs `ProxmoxEnvironment` and `Tenant` | P2 | 1, 4 | `kurnik.run/v1alpha1` contract in `contracts/` |
| W7 | Tenant operator | P2 | 3, 4 | Pool, user, three tokens, ACLs, VMID range, namespace, RBAC (owners write `Cluster` only), address pools with claims per cluster, usage status; the management cluster adopted as the system tenant (after 0.1) |
| W8 | Quota and policy webhooks | P2 | 1 | Every over-quota request refused with a clear message; growth checked at admission and warnings on create (C6 of the console contract); clusters without a managed topology and foreign credential references refused; fuzzed |
| W25 | Console API additions | P2 | 1, 4 | C1 to C4 and C7 of the [console contract](contracts/console-api.md): usage and cluster entries in `Tenant` status, node resources of an environment, owners read their own `Tenant`, an access `ConfigMap` per cluster |
| W9 | Tenant networks | P2 | 3 | Vnet, subnet and firewall per tenant; two tenants cannot reach each other |
| W14 | Tenant isolation in the management cluster | P4 | 1 | Network policies, limits and Pod Security between hosted control planes |

### Team 3: Providers and storage

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S2 | Spike: Proxmox CSI on shared LVM | P0 | 5 | Report across live migration and HA restart; upstream issues opened |
| W11 | HA registration and anti-affinity | after 0.1 | 1 | In CAPMOX upstream, or carried under decision 0007 |
| W12 | Shared-LVM storage as a supported class | after 0.1 | 1 | Storage class with the tests of S2 in the suite |
| W15 | Cloud controller and CSI controller in the management cluster, for every class | P2 | 1, 2 | The operator runs both per workload cluster with tenant tokens; no Proxmox credential in any workload cluster; chart options offered upstream |
| W23 | Volume guard | P2 | 2 | CSI proxy that enforces the tenant's disk quota and volume ownership; ownership check offered to the CSI plugin upstream |

### Team 4: Experience

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| W20 | Naming and UX conventions | P1 | all | `dev-docs/conventions.md` |
| W21 | `kurnik init` | P1 in kind; on Proxmox after 0.1 | 1, 2, 5 | In kind on one machine first; then a management cluster from an empty Proxmox: class `standard`, three control-plane nodes, its own pool and scoped tokens; prerequisites check with messages that say what to do |
| W17 | `kurnik bundle` and `load` | 0.3 | 5 | Install and upgrade with egress blocked |
| W18 | User docs and docs site | P5-P6 | all | Default path first; example GitOps repository; dashboards |
| W26 | Web console | from P2; ships in 0.2 | 1, 2, 5 | Headlamp plugin, fixtures on kind, read-only screens, then the create-cluster wizard and node pools against the [console contract](contracts/console-api.md); in English, localisable ([decision 0024](decisions/0024-console-built-alongside-0.1.md)) |
| W22 | Governance files | P6 | | Contribution guide, code of conduct (#237), security policy reviewed for a public project |

## 3. Contracts and their order

The first two contracts were written as pull requests and then built without
being merged; [cluster-classes.md](contracts/cluster-classes.md) and
[kurnik-api.md](contracts/kurnik-api.md) say where each part lives now.

| Contract | Owner | Consumers | Needed by |
| --- | --- | --- | --- |
| Cluster class contract (classes, variables, guarantees) | 1 | 2, 3, 4 | P1 |
| `kurnik.run` API (`ProxmoxEnvironment`, `Tenant`) | 2 | 1, 3, 4 | start of P2 |
| Proxmox privileges per component | 2 | 1, 3 | end of P0 |
| Console API (`console-api.md`) | 4 | 1, 2 | start of P2 |
| Bundle format | 4 | 5 | 0.3 |
| Compatibility matrix | 5 | all | P1, updated per release |

## 4. Order of work

1. W0 and W1 (team 5), then S3a, then the other spikes in parallel where the
   test cluster allows. P0 ends with a report per spike and a go from the product
   owner; a failed spike comes with a proposal.
2. P1: teams 1, 4 and 5, on Ubuntu LTS. Team 2 writes its API contract
   meanwhile and gives team 4 the library that creates a pool and tokens.
3. P2 (team 2) and P3 (teams 1 and 3) overlap once class `standard` works.
4. P4 needs P2 (tenant credentials, the controllers in the management
   cluster) and P3 (storage for datastores).
5. P5 and P6 close: releases, docs, the outsider test.

## 5. Needed from the product owner

- A Proxmox VE 9 test cluster as the spec describes (section 13, "Test
  environment"), with a token and address ranges, and permission to use it.
- The domain `kurnik.run` registered before the repository becomes public.
- A go at the end of each phase, and a decision whenever a spike fails or a
  carried patch reaches its limit.

## 6. After 0.1

Release 0.2 adds the customer-oriented web console (team 4, with 2 for sign-in
and RBAC) and managed monitoring per tenant (team 1, with 2 for isolation and
quota, 5 for the test suite); see spec section 13a and
[decision 0009](decisions/0009-console-and-monitoring-in-0.2.md). The
console is built alongside 0.1 and ships in 0.2
([decision 0024](decisions/0024-console-built-alongside-0.1.md)): its base is
Headlamp with a plugin, and 0.1 implements the additions of the
[console contract](contracts/console-api.md). Work packages for monitoring
are written after its spike at the start of 0.2. During 0.1 every team keeps
the rules of "What 0.1 must already do for this".

Releases after 0.2, up to 1.0, are in the [roadmap](roadmap.md).

## 7. Risks

The spec lists them (section 15). For the plan the three that matter most:
the test cluster is a single shared resource, so hardware runs queue; the
tenant model rests on S3a, and three decisions rest on spikes that may fail
(Kamaji with CAPMOX, Flatcar, tenant networks); Flatcar no longer blocks
P1 (decision 0014); and one part-time human approves everything, so review is the
bottleneck. Small pull requests are how the plan stays moving.
