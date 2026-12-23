# 0012 The management cluster grows with the phases, as a system tenant

Status: accepted. Decided by the product owner on 2026-12-09. The phases no longer apply:
the management cluster on Proxmox comes after 0.1 (decision [0041](0041-scope-of-0.1.md)).

## Context

`kurnik init` belongs to P1 but was specified to use the class `standard-ha` (P3) and needs a pool and a token, which arrive with tenants (P2). The spec did not say which pool and token the management cluster itself uses ([proposal 0001](../proposals/0001-spec-gaps.md), gaps 4 and 8).

## Decision

P1: `kurnik init` creates the management cluster from `standard` with three control-plane nodes, without HA registration and anti-affinity, in a pool with scoped tokens that the installer creates. P2: that pool and those tokens are adopted as a built-in system tenant. P3: the cluster is moved to `standard-ha`.

## Consequences

- `standard` accepts one or three control-plane nodes.
- Until P3 two control-plane VMs may share a Proxmox host; the installer says so.
- The move to `standard-ha` is an end-to-end test.
- The platform token is used by the tenant operator only.
- Team 2 provides the library that creates a pool and tokens before the operator exists.
