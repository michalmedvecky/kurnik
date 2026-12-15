# 0019 CAPMOX runs without global credentials

Status: proposed by team 3 from spike S3a, 2026-12-15.

## Context

Decision 0010 keeps every Proxmox credential in the management cluster and
gives each tenant its own token. CAPMOX reads a `ProxmoxCluster.spec.credentialsRef`
Secret per cluster, but spike S3a showed that it does so only when the
controller has no global credentials (`PROXMOX_URL`, `PROXMOX_TOKEN`,
`PROXMOX_SECRET`). If global credentials are set, they win for every cluster
and `credentialsRef` is ignored without a warning.

## Decision

The CAPMOX controller is installed with empty global credentials. Every
cluster names its tenant's Secret through `credentialsRef`, which the
`standard` class fills in. A cluster without `credentialsRef` cannot
provision, which is the intended failure.

## Consequences

- A tenant's machines are created, changed and deleted with that tenant's
  token only; the Proxmox task log shows the tenant user as the actor.
- `kurnik init` must not set the CAPMOX global credential variables. The
  end-to-end suite should check that they are empty; the PoC's does not yet.
- `credentialsRef.namespace` lets a cluster point at a Secret in another
  namespace. The cluster admission webhook must refuse any namespace other
  than the cluster's own.
