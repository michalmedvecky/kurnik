# kurnik proof of concept: report, 2026-12-15

The PoC set out to show, on a real Proxmox VE 9 cluster, that kurnik's design works end to end:
`kurnik init` installs a management cluster, a tenant gets its own pool, tokens and network, one
`kubectl apply` gives a working cluster, and deleting things leaves nothing behind. It does.
This page is the summary for the product owner; the evidence is in the spike reports and the
end-to-end test.

## What works

| Goal | Result | Evidence |
| --- | --- | --- |
| `kurnik init` installs Cluster API, CAPMOX and the tenant operator into kind | done | `cmd/kurnik`; one command on a fresh machine, `Ready` at the end ([quick start](../docs/poc-quickstart.md)) |
| A tenant gets its own pool, tokens, VMID range, ISO storage and SDN vnet | done | tenant operator (`internal/`), S3, S8 |
| One `Cluster` of class `standard` gives Kubernetes with Cilium, a volume and a `LoadBalancer` | done | end-to-end test, S1, S2, S5 |
| The cloud and CSI controllers run in the management cluster; no Proxmox credential in a workload cluster | done | operator (`cluster-controllers`), S2, S3 |
| Quota refuses an over-quota cluster, with the reason | done at creation | end-to-end test (see finding 6) |
| Deleting a cluster or a tenant leaves nothing on Proxmox | done | end-to-end test, S1 criterion 5 |
| Automated end-to-end test against the lab | done, passed (23 min) | `test/lab` |
| Spikes | S1, S3a passed; S2, S3, S5, S8 partly run, passed where run; S4, S6, S7 not run | `dev-docs/spikes/reports/` |

Out of scope as agreed: HA, autoscaler (S4), hosted control planes (S6), offline bundle. Flatcar
(S7) is not on the critical path and was not run.

## Versions

Pinned by decision [0022](decisions/0022-cluster-api-core-1.15.md): Cluster API 1.15.0, CAPMOX
0.9.2 with one carried upstream fix ([#978](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/978),
`PATCHES.md`), Proxmox VE 9.3, Kubernetes 1.36 workload clusters. The full row is in 0022.

## Findings that need a decision

These change what a tenant can reach or what an installation must provide, so they are the
product owner's.

1. **Tenant networks are not isolated by the zone.** Without a firewall every tenant reaches every
   other tenant's nodes, API servers and services (S8). Two ways to close it, both tested or
   understood:
   - **Per-VM firewall rules**, written by the tenant operator for every VM (tested: one rule per
     VM isolates the tenant, S8). Works on any installation; more moving parts.
   - **The vnet firewall** of Proxmox VE 9. Simpler, but needs the nftables firewall on every node,
     a node setting that kurnik must not change, so it becomes an installation requirement.
   Recommendation: per-VM rules in P2 (no requirement on the site), the vnet firewall as an option
   where the site enables it.
2. **Tenant networks reach the Proxmox API.** The vnet gateway is the Proxmox node. Blocking it
   needs a host firewall rule, which is the site's. Workload clusters hold no Proxmox credential,
   so the exposure is a stolen token. Recommendation: document the host rule as a requirement in
   `docs/`; the installer checks it and warns.
3. **Tenants read the cluster-wide task log** (S3): user names, task types and VMIDs of every
   tenant and of the platform. Recommendation: find the ACL that opens it and drop it, or accept
   it in the spec's isolation section.
4. **Deleting a volume needs a privilege on the whole shared storage** (S2), which would reach
   every tenant's volumes. Today a deleted claim keeps its disk until the cluster is deleted.
   Recommendation: the volume guard of decision 0011 in P2, before 0.1.

## Findings fixed in the PoC

Each has a fix in this branch, a decision record or a line in the S-reports.

- CAPMOX uses a cluster's own credentials only when its global credentials are empty
  (decision [0019](decisions/0019-capmox-without-global-credentials.md)).
- CAPMOX garbage-collects a tenant's shared credentials Secret with the last cluster; the operator
  writes it again (S3a).
- Templates must have no network device, or tenants cannot clone them (S3).
- Nodes need `--node-ip`, or the control plane cannot grow past one node (S1, class patch).
- The cloud controller needs `Sys.Audit` on `/`; the CSI controller needs `VM.Config.Disk` on its
  controller VMIDs; the provisioner needs `--enable-capacity` (S2, S3).
- The CSI config key is `controllerVmID`; a wrong key falls back silently to VMID 9999 (S2).
- The worker health check never replaced a dead node in a two-node pool (40% limit); now 100% (S1).
- Clusters refused by quota could not be deleted while paused; the operator unpauses them (e2e).

## Findings still open

5. **API gaps of one lease (15-19 s)** when the node holding the API address fails or is replaced
   during an upgrade (S1, S5). Tune kube-vip's lease or release it before a node goes; decide under
   load in P1.
6. **Quota is checked only when a cluster is created.** Scaling a cluster up is not checked (S1).
   The P2 webhook must check every update that adds capacity.
7. **The IP filter needs every announced address declared per VM** (S5). If the site turns on the
   IP filter, the operator must write each VM's ipset (node, API and service addresses, or simply
   the tenant's subnet).
8. **No condition when CAPMOX cannot authenticate** (S3a, upstream #726): the cause is only in the
   controller log.
9. **The SDN apply is cluster-wide**: it applies everyone's pending changes. The operator refuses
   to apply when anything outside its zone is pending and says so; a site with frequent manual SDN
   changes will see tenants wait.

## Not tested, needs hardware or another node

Moving volumes and VMs between Proxmox nodes, live migration, HA restart (S2, S5), cross-node
vnets (the lab's zone is node-local), `clusterctl move` to a management cluster on Proxmox (S1), a
vnet firewall, sonobuoy conformance, and least privileges for the platform token (the lab's token is
an administrator).

## Proposed next steps

1. Decide findings 1-4 (above); I propose the contract and spec changes once decided.
2. Update the draft contracts (pull requests 15-17, 19) with the spike results: privileges found,
   the Secret owned by the operator, controller VMIDs, the quota-on-update rule.
3. Open upstream issues (CAPMOX: Secret garbage collection, cross-namespace `credentialsRef`,
   destroy race; Proxmox CSI: the `controllerVmID` docs).
4. P1: the management cluster on Proxmox with `clusterctl move`, sonobuoy, upgrade under load.
