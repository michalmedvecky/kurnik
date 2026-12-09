# 0010 Proxmox credentials never enter a workload cluster

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

The spec said the tenant token lives only in the management cluster, yet put it into every `standard` cluster for the CSI controller and the cloud controller. A tenant who administers its cluster could read it and talk to Proxmox directly, past every quota, and the tenant firewall blocked the Proxmox hosts those controllers needed ([proposal 0001](../proposals/0001-spec-gaps.md), gaps 1 and 2).

## Decision

For every class, the cloud controller and the CSI controller of a workload cluster run in the tenant's namespace of the management cluster and reach the workload API with its kubeconfig. Only the CSI node plugin, which holds no Proxmox credential, runs in the workload cluster. Each tenant has three tokens (CAPMOX, CSI controller, cloud controller), each with its own role.

## Consequences

- Nothing in a tenant network needs the Proxmox API; the firewall default of spec section 7 stands.
- The tenant operator creates and upgrades these controllers; CAAPH installs only what runs inside the workload cluster.
- Work package W15 moves from P4 to P2 and serves all classes. Chart options for running outside the cluster are offered upstream.
- Tenant owners may write `Cluster` objects only; the webhook refuses a credentials reference into another namespace.
- The spike S3 proves that both controllers work from outside the cluster they serve.
