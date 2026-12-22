# 0037 Hosted clusters: two ports per cluster while the management cluster is kind; a fixed quota amount

Status: accepted. Decided by the product owner on 2026-12-22 (both points of the decision).

## Context

Decision [0017](0017-addresses-by-claim.md) gives each hosted cluster an address of its own, served by the
management cluster. While that runs in kind, on one VM, nothing in it can announce an address on the network
outside. The spec also charges a hosted cluster "a fixed amount" of quota without naming it.
[Proposal 0003](../proposals/0003-class-hosted.md) has the alternatives and the trial.

## Decision

- **While the management cluster is kind,** each hosted cluster gets two ports on the management host's
  address, one for its API server and one for Konnectivity, from a fixed range that kind publishes. Once
  the management cluster runs on Proxmox, new hosted clusters get an address each, as decided in 0017.
- **The quota amount** is 1 vCPU, 2 GiB of memory and 10 GiB of disk for each hosted cluster, instead of
  control-plane VMs.

## Consequences

- Team 1's design, not part of the decision: the network policies that keep a tenant's API server away from
  the management cluster ship with the class, and the quota amount is the same in every installation.
- Tenant networks reach the port range of the management host, and nothing else new there.
- A restart of the management host stops the API servers of all hosted clusters; their workloads go on.
- A hosted cluster keeps the endpoint it was made with. One made on a port stays on it.
- The range is fixed when kind is created. An existing installation gets it by backup and restore,
  which makes a new kind, with a kurnik release that has the range.
- `ProxmoxEnvironment.spec.hostedControlPlaneAddresses` (0017) is not in the API yet and is not needed for
  this step.
- The amount is charged against the tenant's quota, not taken from its Proxmox pool: the pods run in the
  management cluster, which must be sized for them.
