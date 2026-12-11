# Spike runbooks

The spikes of phase P0 answer the unknowns the design rests on
([specification](../spec/spec.md), section 13). Each runbook here says what
a spike needs, what to do, what counts as passed and what to write down, so
that an agent or a person can run it the day a test cluster exists and two
runs give comparable answers.

**None of these runbooks has been run.** They were written without a
Proxmox cluster. Commands are a starting point; correct the runbook in the
same pull request as the report when a step turns out wrong.

| Spike | Issue | Team | Runbook | Needs first |
| --- | --- | --- | --- | --- |
| S3a | #5 | 2 with 3 | [CAPMOX keeps tenants' credentials apart](s3a-capmox-credentials.md) | W1, the node image |
| S1 | #6 | 1 with 3 | [CAPMOX with a supported Cluster API core](s1-capmox-cluster-api-core.md) | W1, the node image |
| S2 | #7 | 3 with 5 | [Proxmox CSI on shared LVM](s2-csi-shared-lvm.md) | S1 |
| S3 | #8 | 2 with 3 | [What tenant tokens can and cannot do](s3-tenant-tokens.md) | S3a, S1 |
| S4 | #9 | 1 | [Autoscaler from zero](s4-autoscaler-from-zero.md) | S1 |
| S5 | #10 | 1 with 2 | [kube-vip and Cilium L2](s5-kube-vip-cilium-l2.md) | S1 |
| S6 | #11 | 1 with 3 | [Kamaji with CAPMOX workers](s6-kamaji-hosted.md) | S1; S2 and S5 or the stand-ins it names |
| S7 | #12 | 1 with 3 | [Flatcar as node OS](s7-flatcar.md) | S1; S2 and S6 for single steps |
| S8 | #13 | 2 with 1 | [A vnet per tenant](s8-vnet-per-tenant.md) | S1, S5 |

S3a is run first: a failure stops P0. It needs one working combination of
Cluster API and CAPMOX; use the one CAPMOX is built against (its `go.mod`)
and do not wait for S1 to pin a version.

**The node image** is built once, before S3a and S1: an Ubuntu LTS template
for one Kubernetes version, made with image-builder for Proxmox. Whoever
runs first builds it and records the command, the time, the size and the
privileges the build needed (privileges contract, open point 8).

A runbook that needs "a cluster as in S1" creates it from the manifests S1
used, which S1 leaves in `spikes/manifests/` with real values replaced by
variables.

## Rules for every spike

1. **Only listed systems.** Work only on what `dev-docs/resources.md`
   lists. If it is empty, the spike is blocked (issue #4).
2. **No real names in the repository.** Reports, logs and manifests that go
   into the repository or an issue use `pve1`, `pve2`, `pve3`,
   `example.com` and the documentation ranges
   ([conventions](../conventions.md), section 4). Replace real values
   before pasting. Credentials come from the environment and are never
   written down.
3. **A pool and a VMID range of your own.** Every spike creates what it
   needs inside a pool named `spike-<spike>-<run>` and a VMID range agreed
   in `resources.md`, and touches nothing else.
4. **Leave nothing behind.** Everything a spike creates on Proxmox has a
   name that starts with `spike-` (where Proxmox limits the name, a comment
   that does). The last step removes it and then lists, for each kind,
   that nothing with that mark is left: VMs and templates, disks and ISOs
   on every storage, pools, users, tokens, groups, roles, ACLs, vnets,
   subnets, firewall rules and groups, HA resources and rules, storage
   entries. What cannot be removed is listed in the report.
5. **Record versions.** Proxmox VE, Kubernetes, Cluster API core and every
   provider and component, each with its exact version or digest.
6. **A criterion is passed, failed or not run.** Nothing in between. A
   criterion that passed only after a change says which change.
7. **Problems in other projects** become an upstream issue, searched for
   first and linked in the report (decision 0007).
8. **Steps that reach beyond the spike** are marked **(disruptive)**:
   powering off a Proxmox node, applying the SDN configuration, switching a
   firewall on. They run only when `resources.md` says the cluster is
   reserved for it, after recording the state before, and they end by
   putting that state back.
9. **Added criteria are marked.** The criteria come from the
   specification, section 13. Where a runbook checks more, the line says
   "added", and a failure there is reported but does not fail the spike.

## Environment

The runbooks assume these variables, set from where `resources.md` says the
values are kept:

| Variable | Meaning |
| --- | --- |
| `SPIKE_PROXMOX_URL` | the Proxmox API endpoint |
| `SPIKE_ADMIN_TOKEN`, `SPIKE_ADMIN_SECRET` | a Proxmox administrator's token, for setting up and for checking only |
| `SPIKE_POOL` | the pool of this run |
| `SPIKE_VMID_START`, `SPIKE_VMID_END` | the VMID range of this run |
| `SPIKE_BRIDGE` | bridge or vnet for the VMs |
| `SPIKE_ADDRESSES`, `SPIKE_GATEWAY`, `SPIKE_PREFIX` | addresses for nodes and API servers |
| `SPIKE_TEMPLATE_NODE`, `SPIKE_TEMPLATE_VMID` | where the node image template is |

`pveum` and `pvesh` commands run on a Proxmox node as a Proxmox
administrator; the same calls can be made through the API.

**Never give the administrator's token to a component.** `clusterctl init`
reads `PROXMOX_URL`, `PROXMOX_TOKEN` and `PROXMOX_SECRET` as the CAPMOX
controller's own credentials. Each runbook says what they must be; with an
administrator's token there, missing privileges and wrong Secrets go
unnoticed and the spike proves nothing.

**Evidence of who did what** is the request log of the Proxmox API proxy on
every Proxmox node (it names the user or token of each request, refused
ones too), together with the task list of each node filtered by user. The
task list alone shows only tasks that started, never reads or refusals.

## The report

A file `reports/<spike>-<date>.md` in this directory, also summarised in a
comment on the spike's issue:

```markdown
# S<n>: <title>, <YYYY-MM-DD>

Result: passed | failed | passed with changes
Run by: <agent or person>
Versions: Proxmox VE ..., Kubernetes ..., Cluster API ..., <provider> ...

| Criterion | Result | Evidence |
| --- | --- | --- |
| 1 ... | passed | what was seen, in one or two lines |

## What was learned
Facts the contracts need, each with the open point it settles.

## What had to change
Departures from the runbook, with the reason.

## Upstream
Issues opened or found, with links.

## Left behind
Nothing, or the list.
```

A spike that settles an open point of a contract ends with a pull request
that edits the contract and links the report.
