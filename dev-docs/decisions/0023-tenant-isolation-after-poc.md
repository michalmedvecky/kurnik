# 0023 Tenant isolation after the PoC

Status: accepted. Decided by the product owner on 2026-12-15 from the recommendations of the
[PoC report](../poc-report.md), section "Findings that need a decision".

## Context

The PoC on a Proxmox VE 9 lab ([S2](../spikes/reports/s2-2026-12-15.md),
[S3](../spikes/reports/s3-2026-12-15.md), [S8](../spikes/reports/s8-2026-12-15.md)) found four
places where a tenant can reach beyond its limits, or where closing that needs something from the
site:

1. SDN zones do not isolate tenant vnets: every tenant reaches every other tenant's nodes, API
   servers and services.
2. Tenant vnets reach the Proxmox API, because the vnet gateway is the Proxmox node.
3. A tenant's token reads the cluster-wide task log (users, task types, VMIDs of all tenants and
   of the platform).
4. Deleting a volume needs `Datastore.Allocate` on the whole shared storage, which reaches every
   tenant's volumes, so a deleted claim keeps its disk until the cluster is deleted.

## Decision

1. **Per-VM firewall rules, written by the tenant operator, isolate tenants (P2).** For every VM
   of a tenant the operator turns the VM firewall on and adds rules that drop traffic from other
   tenants' subnets, before the VM first boots. This needs nothing from the site beyond the
   datacenter firewall being on. The vnet firewall of Proxmox VE 9 is an option where the site
   runs the nftables firewall on every node; kurnik does not change node settings.
2. **Blocking tenant networks from the Proxmox API is an installation requirement.** The site adds
   a host firewall rule; `docs/` describes it, and `kurnik init` (and the operator) check that a
   tenant subnet cannot reach the API and warn when it can.
3. **Tenants must not read the cluster-wide task log.** Find the ACL that opens `/cluster/tasks`
   to a tenant token and remove it or replace it with a narrower one. If no tenant ACL can be
   narrowed without breaking a controller, this comes back to the product owner.
4. **The volume guard of decision [0011](0011-volume-guard.md) is built in P2, before 0.1.** Until
   then a deleted claim's volume is deleted with its cluster (as in the PoC).

## Consequences

- Team 2: per-VM rules in the tenant operator (rule set per tenant, applied per VM, kept in step
  with scaling and replacement; tested by the end-to-end suite from another tenant's pod); the
  task-log ACL; the privileges contract updated for both.
- Team 4: the host firewall requirement in `docs/`, and the check in `kurnik init`.
- Team 3: the volume guard as planned in decision 0011, scheduled in P2 before 0.1.
- Team 5: the end-to-end suite checks cross-tenant reachability and API reachability from a tenant
  network, and fails when either is open.
- Proposed, for the product owner: the spec's isolation section names the site's two requirements
  (datacenter firewall on, host rule for the API) as installation prerequisites.
