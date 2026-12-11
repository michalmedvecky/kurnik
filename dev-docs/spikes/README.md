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
| S3a | #5 | 2 with 3 | [CAPMOX keeps tenants' credentials apart](s3a-capmox-credentials.md) | W1 |
| S1 | #6 | 1 with 3 | [CAPMOX with a supported Cluster API core](s1-capmox-cluster-api-core.md) | W1 |
| S2 | #7 | 3 with 5 | [Proxmox CSI on shared LVM](s2-csi-shared-lvm.md) | S1 |
| S3 | #8 | 2 with 3 | [What tenant tokens can and cannot do](s3-tenant-tokens.md) | S3a, S1 |
| S4 | #9 | 1 | [Autoscaler from zero](s4-autoscaler-from-zero.md) | S1 |
| S5 | #10 | 1 with 2 | [kube-vip and Cilium L2](s5-kube-vip-cilium-l2.md) | S1 |
| S6 | #11 | 1 with 3 | [Kamaji with CAPMOX workers](s6-kamaji-hosted.md) | S1 |
| S7 | #12 | 1 with 3 | [Flatcar as node OS](s7-flatcar.md) | S1; S6 for its last step |
| S8 | #13 | 2 with 1 | [A vnet per tenant](s8-vnet-per-tenant.md) | S1 |

S3a is run first: a failure stops P0. It needs one working combination of
Cluster API and CAPMOX; use the one CAPMOX is built against (its `go.mod`)
and do not wait for S1 to pin a version.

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
4. **Leave nothing behind.** The last step removes everything the spike
   created and checks that the pool is empty and gone. What cannot be
   removed is listed in the report.
5. **Record versions.** Proxmox VE, Kubernetes, Cluster API core and every
   provider and component, each with its exact version or digest.
6. **A criterion is passed, failed or not run.** Nothing in between. A
   criterion that passed only after a change says which change.
7. **Problems in other projects** become an upstream issue, searched for
   first and linked in the report (decision 0007).

## Environment

The runbooks assume these variables, set from where `resources.md` says the
values are kept:

| Variable | Meaning |
| --- | --- |
| `PROXMOX_URL` | API endpoint, `https://<host>:8006/api2/json` |
| `PROXMOX_TOKEN`, `PROXMOX_SECRET` | an administrator's token for setting up and for checking |
| `SPIKE_POOL` | the pool of this run |
| `SPIKE_VMID_START`, `SPIKE_VMID_END` | the VMID range of this run |
| `SPIKE_BRIDGE` | bridge or vnet for the VMs |
| `SPIKE_ADDRESSES`, `SPIKE_GATEWAY`, `SPIKE_PREFIX` | addresses for nodes and API servers |
| `SPIKE_TEMPLATE_NODE`, `SPIKE_TEMPLATE_VMID` | where the node image template is |

`pveum` and `pvesh` commands run on a Proxmox node as an administrator; the
same calls can be made through the API.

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
