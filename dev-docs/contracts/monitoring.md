# Contract: managed monitoring

Status: **draft**. Owner: team 2 (tenant operator, gateway credentials).
Consumers: team 1 (the collector in the class and add-on set), team 4
(`kurnik init`, the console's read proxy), team 5 (end-to-end checks).
Follows [decision 0031](../decisions/0031-managed-monitoring-backend.md) and
spec section 13a. Becomes binding when the leads of teams 1, 2, 4 and 5
approve it.

Grafana Mimir stores each tenant's metrics; the monitoring gateway is the
only way in for tenants. Everything below lives in the management cluster
namespace `kurnik-monitoring` unless stated. Without that namespace managed
monitoring is not installed, and the operator writes nothing for it.

## 1. Tenant id

A tenant's id in Mimir (the `X-Scope-OrgID` the gateway sets) is
`<tenant name>_<tenant UID>`. Tenant names are DNS labels, so the
underscore cannot occur in a name and ids cannot collide. The UID keeps a
tenant made again under an old name apart from the old one's metrics.

## 2. Limits

`Tenant.spec.quota.metrics`, set by the administrator, defaulted by the API:

| Field | Default | Mimir limit |
| --- | --- | --- |
| `activeSeries` | 100000 | `max_global_series_per_user`; `0` = no managed monitoring for the tenant |
| `samplesPerSecond` | 20000 | `ingestion_rate`; `ingestion_burst_size` is 20 times it, at least 10000 |
| `retentionDays` | 30 | `compactor_blocks_retention_period`, in hours |

The operator writes all tenants' limits into ConfigMap
`kurnik-mimir-limits`, key `runtime.yaml`, which Mimir reads as its runtime
configuration (`runtime_config.file`). The operator owns the file and
writes over any other change. Mimir's global limits, for ids not in the
file, are the platform's to keep small; the gateway never sets such an id.

## 3. Credentials per cluster (proposed; gateway PR)

For each granted Cluster of a tenant with managed monitoring, the operator
issues one write-only token: 32 random bytes, base64url.

- The gateway's copy: Secret `kurnik-monitoring/cred-<hash>`, labelled
  `kurnik.run/monitoring-credential: "true"`, with keys `sha256` (hex of the
  token), `tenantID` and `role` (`write`). The token itself is not kept
  there. `<hash>` is derived from the tenant and cluster names.
- The cluster's copy: delivered into the workload cluster as Secret
  `kurnik-monitoring/kurnik-monitoring` with keys `token`, `url` (the
  gateway's remote-write base URL) and `ca.crt` (the CA of the gateway's
  certificate), through a ClusterResourceSet in the tenant namespace that
  selects only that Cluster.
- Revoked, both copies, when the Cluster is deleted or the tenant's
  `activeSeries` becomes 0.

Tenant owners may read the cluster's copy: it only writes their own
tenant's metrics, which their cluster does anyway.

## 4. Gateway (proposed; gateway PR)

- Serves HTTPS on Service `kurnik-monitoring-gateway`. Its address as seen
  from tenant networks is the installation's `monitoringURL`; the default
  firewall policy lets tenant networks reach that address and port and
  nothing else of the management cluster (spec section 7).
- Authenticates every request by `Authorization: Bearer <token>`, sets
  `X-Scope-OrgID` from the credential, replacing any the caller sent, and
  drops `X-Mimir-Ruler-Override-Namespace-Protection`.
- A `write` credential may only `POST /api/v1/push` and
  `POST /otlp/v1/metrics`. A `read` credential (the console's read proxy,
  later) may use the per-tenant query, rules and Alertmanager paths of the
  spike's allow-list. Every other path is refused with 403; paths with
  encoded slashes, dots or backslashes or dot segments with 400.
- Mimir and the object store are reachable only from the gateway and the
  platform (network policy).

## 5. Collector in the class (proposed; collector PR)

- The class variable `managedMonitoring` (boolean, default true) lets a
  cluster's owner opt out; `metricsRemoteWrite` (`url`) sends metrics to
  the user's own endpoint as well or instead (spec section 9).
- The collector reads the Secret of section 3 from its namespace and
  remote-writes to `url` with the token as a bearer credential.

## 6. Data of a deleted tenant (proposed)

When a Tenant is deleted the operator removes its limits and asks Mimir to
delete the tenant's blocks (`POST /compactor/delete_tenant`, from the
platform, not through the gateway).
