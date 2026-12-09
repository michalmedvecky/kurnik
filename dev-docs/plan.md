# Work plan and team split

Status: proposal for the product owner's review. Nothing in this plan starts
until the product owner says so.

This plan turns the [specification](spec/spec.md) into work packages per team
and an order of work. Phases `P0`-`P6`, their exit criteria and the spikes
`S1`-`S8` are the spec's (section 13); they are not repeated here. Teams and
rules are in [AGENTS.md](../AGENTS.md).

## 1. Summary

- Seven phases to a public `v0.1.0`, each ending in a gate with the exit
  criteria of the spec. Pace is set by gates, not dates.
- P0 comes first and alone: eight spikes on a real Proxmox VE 9 cluster
  answer what the design could not verify. Several decisions have a written
  fallback that a failed spike triggers (decisions 0003, 0004).
- Nothing can be tested before a test cluster is listed in
  [resources.md](resources.md). That is the first thing needed from the
  product owner (section 5).
- Teams 1, 2 and 3 build the product; team 5 builds the ground they stand on
  (CI, end-to-end suite, releases); team 4 owns the first-run experience and
  the docs.

## 2. Work packages per team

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
| W16 | Releases | P5 | 4 | Signed releases, dependencies pinned by digest, compatibility matrix, release N-1 to N upgrade job |
| W19 | Docs-only installation test | P6 | 4 | A tester installs from `docs/` on a fresh Proxmox; every gap is an issue |

### Team 1: Clusters

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S1 | Spike: CAPMOX with Cluster API on Proxmox VE 9 | P0 | 3 | Report and decision record |
| S4 | Spike: autoscaler from zero | P0 | | Report |
| S5 | Spike: kube-vip and Cilium L2 on a bridge and a vnet | P0 | 2 | Report |
| S6 | Spike: Kamaji with CAPMOX kubeadm workers | P0 | 3 | Report; pinned versions; decision 0003 confirmed or superseded |
| S7 | Spike: Flatcar as node OS | P0 | 3 | Report; decision 0004 confirmed or superseded |
| W4 | Node image build | P1 | 5 | `kurnik image`: reproducible Flatcar image per Kubernetes version |
| W5 | Class `standard` and the add-on set | P1 | 2, 3 | Cluster class contract; conformant cluster from one file |
| W10 | Class `standard-ha`, autoscaling, health checks | P3 | 3 | Scale 0 to N to 0 inside quota; recovery from a lost host |
| W13 | Class `hosted` | P4 | 2, 3 | Kamaji control planes with datastore backup and restore; no Proxmox credential in the workload cluster |

### Team 2: Tenancy

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S3 | Spike: what a tenant-scoped token can and cannot do | P0 | 3 | Privilege list per component |
| S8 | Spike: a vnet per tenant | P0 | 1 | Report: privileges, firewall level, CAPMOX on a new vnet |
| W6 | APIs `ProxmoxEnvironment` and `Tenant` | P2 | 1, 4 | `kurnik.run/v1alpha1` contract in `contracts/` |
| W7 | Tenant operator | P2 | 3 | Pool, user, token, ACLs, VMID range, namespace, RBAC, address pool, usage status |
| W8 | Quota and policy webhooks | P2 | 1 | Every over-quota request refused with a clear message; fuzzed |
| W9 | Tenant networks | P2 | 3 | Vnet, subnet and firewall per tenant; two tenants cannot reach each other |
| W14 | Tenant isolation in the management cluster | P4 | 1 | Network policies, limits and Pod Security between hosted control planes |

### Team 3: Providers and storage

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| S2 | Spike: Proxmox CSI on shared LVM | P0 | 5 | Report across live migration and HA restart; upstream issues opened |
| W11 | HA registration and anti-affinity | P3 | 1 | In CAPMOX upstream, or carried under decision 0007 |
| W12 | Shared-LVM storage as a supported class | P3 | 1 | Storage class with the tests of S2 in the suite |
| W15 | Cloud controller, CSI controller and autoscaler beside a hosted control plane | P4 | 1 | Controllers run in the management cluster with tenant credentials |

### Team 4: Experience

| ID | Package | Phase | With | Deliverable |
| --- | --- | --- | --- | --- |
| W20 | Naming and UX conventions | P1 | all | `dev-docs/conventions.md` |
| W21 | `kurnik init` | P1 | 1, 5 | Management cluster from an empty Proxmox; prerequisites check with messages that say what to do |
| W17 | `kurnik bundle` and `load` | P5 | 5 | Install and upgrade with egress blocked |
| W18 | User docs and docs site | P5-P6 | all | Default path first; example GitOps repository; dashboards |
| W22 | Governance files | P6 | | Contribution guide, code of conduct, security policy reviewed for a public project |

## 3. Contracts and their order

| Contract | Owner | Consumers | Needed by |
| --- | --- | --- | --- |
| Cluster class contract (classes, variables, guarantees) | 1 | 2, 3, 4 | P1 |
| `kurnik.run` API (`ProxmoxEnvironment`, `Tenant`) | 2 | 1, 3, 4 | start of P2 |
| Proxmox privileges per component | 2 | 1, 3 | end of P0 |
| Bundle format | 4 | 5 | P5 |
| Compatibility matrix | 5 | all | P1, updated per release |

## 4. Order of work

1. W0 and W1 (team 5), then the spikes S1-S8 in parallel where the test
   cluster allows. P0 ends with a report per spike and a go from the product
   owner; a failed spike comes with a proposal.
2. P1: teams 1, 4 and 5. Team 2 writes its API contract meanwhile.
3. P2 (team 2) and P3 (teams 1 and 3) overlap once class `standard` works.
4. P4 needs P2 (tenant credentials) and P3 (storage for datastores).
5. P5 and P6 close: releases, offline bundle, docs, the outsider test.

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
[decision 0009](decisions/0009-console-and-monitoring-in-0.2.md). No work
packages yet: they are written after two spikes at the start of 0.2. During
0.1 every team keeps the three rules of "What 0.1 must already do for this".

## 7. Risks

The spec lists them (section 15). For the plan the three that matter most:
the test cluster is a single shared resource, so hardware runs queue; three
decisions rest on spikes that may fail (Kamaji with CAPMOX, Flatcar, tenant
networks); and one part-time human approves everything, so review is the
bottleneck. Small pull requests are how the plan stays moving.
