# monitoring-spike

Prototype of the managed-monitoring spike (spec section 13a): Grafana Mimir in
monolithic mode on SeaweedFS (the object store kurnik bundles) behind a
gateway, and a script that checks that two tenants
cannot read, change or exhaust each other's metrics, rules and alerting
configuration. Results and the design are in the
[spike report](../../dev-docs/spikes/reports/monitoring-2026-12-17.md) and the
[object store report](../../dev-docs/spikes/reports/monitoring-object-store-2026-12-18.md).

| File | What it is |
| --- | --- |
| `mimir.yaml`, `overrides.yaml`, `alertmanager-fallback.yaml` | Mimir configuration; `overrides.yaml` holds the per-tenant limits |
| `gateway.conf` | nginx: authenticates the caller, sets the tenant header from the credential, passes only per-tenant APIs |
| `gateway-passthrough.conf` | negative control: trusts the caller's tenant header and passes every path; `kind.sh` requires named checks to fail against it |
| `manifests.yaml` | Deployments and Services for SeaweedFS, Mimir and the gateway |
| `kind.sh` | Deploys to the current kubectl context, creates the bucket, runs `check.sh`, checks each tenant's blocks in the bucket, then the negative control |
| `check.sh` | The isolation checks; needs only `curl` and `jq` |

Run it on a fresh kind cluster:

```sh
kind create cluster --name monitoring
test/monitoring-spike/kind.sh
kind delete cluster --name monitoring
```

CI runs the same on every change to this directory
(`.github/workflows/monitoring-spike.yml`). This is spike code: it is not
part of the product and is removed or replaced when managed monitoring is
built.
