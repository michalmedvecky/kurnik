# 0021 Node addresses come from the tenant's shared pool

Status: proposed by team 2 from spike S3a, 2026-12-15.

## Context

Decision 0017 claims every address from the tenant range as needed. CAPMOX
v0.9 requires `ProxmoxCluster.spec.ipv4Config` and creates a pool per cluster
from it, which would cut the tenant range into per-cluster slices.

## Decision

The `standard` class sets a placeholder `ipv4Config` (a single
documentation address that is never used) and points every NIC at the
tenant's `InClusterIPPool` with `ipPoolRef`, with `defaultIPv4: false` and an
explicit default route.

## Consequences

- All clusters of a tenant draw node addresses from one pool, as decision
  0017 wants.
- The workaround depends on CAPMOX behaviour; team 3 opens an upstream issue
  to make `ipv4Config` optional when every NIC has a pool.
