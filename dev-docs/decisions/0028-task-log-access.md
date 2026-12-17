# 0028 Task log: only CAPMOX keeps Sys.Audit

Status: accepted. The product owner accepted on 2026-12-17 that CAPMOX's token keeps `Sys.Audit`
(decision 0023, item 3).

## Context

Proxmox shows a user every task in the cluster task log (`/cluster/tasks`) with `Sys.Audit` on
`/`, and every task of a node (`/nodes/<node>/tasks`) with `Sys.Audit` on that node. Without it, a
user sees only its own tasks. Each tenant's tokens had kurnik's audit role (`Sys.Audit`) on `/` and
`/nodes`, so they saw the tasks of every tenant and of the platform: users, task types and VMIDs.

Measured with a token holding only a tenant's pool and storage grants:

| Call | Without Sys.Audit |
| --- | --- |
| `/nodes/<node>/status` | refused |
| `/cluster/status` | refused |
| `/cluster/ha/groups`, `/cluster/ha/resources` | refused |
| `/nodes`, `/cluster/resources`, VM status and config, storage status and content | allowed |

- The CSI controller makes none of the refused calls.
- The cloud controller reads HA groups. When it cannot, it logs the error and sets no HA group
  label. kurnik uses no HA group label.
- CAPMOX reads node status (`/nodes/<node>/status`) on every reconcile of a VM (`GetVM`) and for
  scheduling (`GetReservableMemoryBytes`). It also reads `/cluster/status` to find a VM.

## Decision

- The CSI and cloud controller tokens get no `Sys.Audit`. The tenant operator removes the grant
  from the tokens of existing tenants.
- CAPMOX's token keeps `Sys.Audit` on `/` and `/nodes`, so it still sees the whole task log. The
  token is held only by the CAPMOX controller in the management cluster, and tenant owners cannot
  read it. Closing this needs changes to CAPMOX: to find VMs without node status, and to schedule
  without it.

## Consequences

- The cloud controller logs an error each time it cannot read HA groups. Its feature `ha_group`
  (the zone taken from the HA group) would fail without `Sys.Audit`; kurnik must not turn it on.
- The end-to-end test checks that a tenant's CSI and cloud controller tokens see only the tenant's
  own tasks.
- CAPMOX's token sees the whole task log. This is a known limit, accepted by the product owner.
  A CAPMOX change that removes the need for `Sys.Audit` (finding VMs and scheduling without node
  status) would close it; it is not planned.
