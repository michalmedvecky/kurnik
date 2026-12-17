# Managed monitoring: metrics backend and design, 2026-12-17

Result: **Grafana Mimir is recommended; the choice is the product owner's** (draft
[decision 0031](../../decisions/0031-managed-monitoring-backend.md)). A prototype of Mimir behind a
gateway passed 21 isolation checks: two tenants cannot read, overwrite or exhaust each other's
metrics, rules or alerting configuration, and cannot change the platform's default alerts.
Run by: Claude, spike thread for spec section 13a, on a local machine; the same checks run on kind
in CI (`.github/workflows/monitoring-spike.yml`).
Versions: Grafana Mimir 3.2.7 (monolithic, filesystem storage), nginx 1.29 as the gateway. Compared
on paper: Thanos v0.42.5, VictoriaMetrics v1.158.0 (open source cluster version), Cortex v1.22.0.

## The question

Spec section 13a: each tenant gets metrics, alerts and dashboards for its clusters without
installing anything. Collection is part of the cluster class; storage and alerting run in or beside
the management cluster, isolated per tenant. Default alerts cover nodes, control plane, storage,
autoscaling at its limit and quota nearly used; tenants add their own alerts and choose where
notifications go. Retention and volume count against the tenant's quota. The remote-write variable
of 0.1 stays, and a tenant may use no managed monitoring at all.

So the backend must, in its open source edition:

1. keep tenants apart on write, read, rules and alerting, with one tenant id per request that a
   gateway can set from a credential;
2. enforce per-tenant limits (series, ingestion rate) and per-tenant retention, so both can come
   from the Tenant's quota;
3. evaluate rules and route alerts per tenant, with receivers the tenant chooses;
4. run small (one or two management nodes) and grow without a redesign;
5. fit an Apache-2.0 product and an offline install.

## Candidates

What each one offers in its open source edition. "Docs" means read in the project's documentation
on 2026-12-17; "run" means shown by the prototype.

| Need | Mimir 3.2 (AGPL-3.0) | VictoriaMetrics cluster (Apache-2.0) | Thanos 0.42 (Apache-2.0) |
| --- | --- | --- | --- |
| Tenant per request | `X-Scope-OrgID` header on every API (run) | tenant in the URL path, `/insert/<accountID>/…` (docs) | tenant header on Receive; querier enforces a tenant label with `--query.enforce-tenancy`, only in the first querier (docs) |
| Per-tenant series and rate limits | yes, runtime overrides per tenant, reloaded live (run) | not found in the open source docs; per-tenant statistics are Enterprise (docs) | Receive limits per tenant (docs) |
| Per-tenant retention | yes, `compactor_blocks_retention_period` per tenant (configured; expiry not observed in a short run) | Enterprise only (retention filters); open source needs a storage group per retention (docs) | one retention per compactor and bucket; per tenant needs a compactor per tenant (docs) |
| Rules per tenant | multi-tenant ruler with an API per tenant (run) | vmalert per tenant; `-clusterMode` with a tenant per rule group is Enterprise (docs) | one ruler per tenant (docs) |
| Alertmanager per tenant | multi-tenant Alertmanager, configuration per tenant over the API (run) | none; a separate Alertmanager per tenant (docs) | none; a separate Alertmanager per tenant |
| Default rules a tenant cannot change | protected rule namespaces, experimental (run) | rules kept outside the tenant's reach, in vmalert config | same as VictoriaMetrics |
| Storage | object store (S3 or compatible) for production; local filesystem only for development | local disks (block volumes) only | object store |
| Small footprint | monolithic mode, one process | smallest: three small binaries, local disk | several components (receive, store, query, compact, rule) |
| Logs later with the same tenancy | Loki: same header and gateway | VictoriaLogs: same tenant model | none in the project |

Cortex v1.22 (Apache-2.0, CNCF) is the project Mimir grew from and has the same tenant model
(multi-tenant ruler and Alertmanager, per-tenant limits and retention, object store). It was not
tried; it is the fallback if the AGPL licence of Mimir is not acceptable.

## Recommendation: Mimir

- It is the only candidate whose open source edition already has every per-tenant feature that
  section 13a asks for: limits, retention, ruler, Alertmanager, all switched by one header. With
  VictoriaMetrics, kurnik would run a vmalert and an Alertmanager per tenant and a storage group
  per retention class, or buy the Enterprise edition. With Thanos, it would run a ruler, an
  Alertmanager and a compactor per tenant.
- Everything a tenant may change is reachable through one API per tenant, so the tenant operator
  writes limits and default rules, and the gateway is the only place that decides who is which
  tenant.
- Loki, if logs are added, uses the same header and the same gateway.

What it costs:

- **An object store.** Mimir needs S3-compatible storage in production. A Proxmox site often has
  none. kurnik either requires one (Ceph RGW, an existing S3) or ships one; which one is open
  (decision 0031). VictoriaMetrics would need only volumes from the Proxmox CSI plugin, which is
  its strongest point.
- **AGPL-3.0.** kurnik ships Mimir as an unmodified container next to its own Apache-2.0 code. The
  AGPL obliges whoever modifies Mimir and offers it over a network to publish the change. kurnik
  does not plan to modify it (patches go upstream, decision 0007), but some users avoid AGPL
  software on principle. Cortex is the Apache-2.0 fallback with the same design.
- **More memory than VictoriaMetrics** for the same series. Not measured; the spike ran a handful
  of series.

## Design

```
 workload cluster (class standard / standard-ha / hosted)          management cluster
 ┌──────────────────────────────────────────┐              ┌─────────────────────────────────────────┐
 │ node-exporter, kube-state-metrics         │              │ tenant operator ─ writes ─┐              │
 │ collector (Prometheus agent or Alloy)  ───┼── write ────►│ gateway ──► Mimir (distributor, ingester,│
 │   token of this cluster, write only       │  token→tenant│   ▲         querier, ruler, Alertmanager)│
 └──────────────────────────────────────────┘              │   │          │                           │
                                                           │ console ─────┘ (read, as the user)        │
                                                           │ collector of the management cluster:      │
                                                           │   hosted control planes, autoscaler,     │
                                                           │   CSI and CCM controllers, quota usage   │
                                                           └──────────────┬──────────────────────────┘
                                                                          ▼ object store (S3)
```

**Collection, in the cluster class.** Spec section 9 already puts node-exporter and
kube-state-metrics in every workload cluster. The class adds a collector that remote-writes to the
managed endpoint when managed monitoring is on, and to the user's remote-write URL when that is set;
both can be on. The collector is Prometheus in agent mode or Grafana Alloy (both Apache-2.0); Alloy
can also sync `PrometheusRule` objects from the workload cluster into the tenant's ruler, which would
let tenants keep their alerts in their own cluster (not tried). The choice is team 1's, in the
class contract.

**What the management cluster collects for tenants.** Several things the default alerts need run
in the management cluster, not in the workload cluster: hosted control planes (Kamaji), the cluster
autoscaler, the CSI and cloud controllers, and the operator's quota metrics. Mimir takes one tenant
per write request, so the management cluster's collector needs one remote-write per tenant that
keeps only that tenant's series (by namespace). The tenant operator generates that configuration.

**Write credential.** The tenant operator issues one token per workload cluster, write only, and
delivers it with the cluster's add-ons; deleting the cluster revokes it. The gateway maps token to
tenant and replaces any tenant header the caller sent. The prototype uses basic auth with user name
= tenant; the real gateway is an implementation choice (nginx with a token map written by the
operator, or an existing proxy that validates tokens). The gateway is the security boundary:
the prototype shows what it must do, and the end-to-end suite must test it.

**Network.** Workload clusters must reach the gateway. Today a tenant's VMs reach nothing of the
management cluster: the operator's firewall rules (decisions 0023, 0029) would need an allowed
destination, the gateway's address and port, for every tenant subnet. That changes what a tenant
can reach, so it is in decision 0031 for the product owner.

**Reading: the console and dashboards.** The console is a client of the Kubernetes API and nothing
else (section 13a). Two ways to keep that:

- *A read proxy per tenant behind the Kubernetes API.* The operator runs a small proxy in each
  tenant namespace, fixed to that tenant, and owners get `services/proxy` on it through RBAC. The
  console queries `…/namespaces/<tenant>/services/metrics:http/proxy/prometheus/api/v1/query`. No
  separate sign-in, isolation is the tenant RBAC that exists already. Cost: one small pod per
  tenant, and the API server carries query traffic.
- *The gateway accepts OIDC tokens too* and maps the user's group to the tenant. One component, but
  the console then talks to something besides the Kubernetes API, and the group-to-tenant mapping
  is a second copy of what tenant RBAC says.

The first fits the spec as written; it is recommended, not tried.

**Default alerts.** The operator writes them into the rule namespace `kurnik-platform` of every
tenant, which Mimir protects (`ruler_protected_namespaces`): tenants read but cannot change or
delete it, even when they send the override header, because the gateway drops it (shown by the
prototype). The first set, from upstream mixins where they exist:

| Area | Alerts | Source |
| --- | --- | --- |
| Nodes | node not ready, disk or memory pressure, filesystem nearly full, node-exporter down | kubernetes-mixin, node-mixin |
| Control plane | API server down or erroring, etcd without leader or members, certificates expiring | kubernetes-mixin, etcd mixin; for hosted control planes, Kamaji's metrics in the management cluster |
| Storage | volume nearly full, attach or provisioning failing | kubernetes-mixin (kubelet volume stats), CSI controller metrics |
| Autoscaling at its limit | a node pool at its maximum with pods unschedulable | cluster-autoscaler metrics, management cluster |
| Quota nearly used | a quota dimension above 90 % | tenant operator metrics, management cluster |

Notifications go to the tenant's Alertmanager configuration, which the tenant sets (through the
console, or an object the operator syncs; open). A tenant with no configuration gets the alerts in
the console only.

**Quota.** The Tenant's quota gets a metrics part: retention (days), active series and ingestion
rate. The operator writes them into Mimir's runtime overrides; Mimir enforces them (series limit
shown by the prototype; the overrides file is reread on a period, 10 s in the prototype, but a
change while running was not tried). Storage volume is not limited in
bytes by Mimir; it follows from series × retention, and the quota is stated in those two. Adding
these fields changes the `kurnik.run` API contract (team 2, product owner).

**Opting out.** A class variable turns managed monitoring off for a cluster; the remote-write
variable of 0.1 is unchanged.

**Logs.** Not in this spike. If 0.2 adds them, Loki has the same tenant header and gateway.

## Prototype

`test/monitoring-spike/`: Mimir 3.2.7 in monolithic mode with multitenancy on and tenant federation
off, an nginx gateway, and `check.sh`. Writes use OTLP over HTTP (JSON), so the check needs only
`curl` and `jq`.

Checks (all passed locally; CI runs the same on kind):

| Area | Check |
| --- | --- |
| Writes | each tenant writes; a write that names another tenant in `X-Scope-OrgID` lands in the writer's own tenant |
| Reads | each tenant sees only its own series; naming another tenant in the header, or both tenants (`a|b`, federation), still returns only its own; label values do not leak |
| Authentication | no credential: 401; another tenant's password: 401 |
| Rules and alerting | a tenant's rule groups and Alertmanager configuration are invisible to the other |
| Default rules | the platform writes a protected rule group; the tenant reads it but cannot change or delete it, even with the override header |
| Limits | a tenant over its series limit is refused with a clear message (`per-user series limit of 20 exceeded`); the other tenant is unaffected |

A negative control: the same checks against an nginx that authenticates but passes the client's
headers through fail at once, so they do test the gateway.

Deviations:

- kind does not start in the spike's sandbox (the container runtime may not lower a process's
  OOM score, so no pod starts). The checks ran against the same Mimir binary (taken from the
  `grafana/mimir:3.2.7` image) and nginx on the host; `kind.sh` and the CI workflow run them on
  kind.
- Filesystem storage, one replica: fine for isolation, says nothing about capacity or HA.
- Per-tenant retention was configured but not observed expiring; that takes days.

Findings:

- OTLP writes over the series limit answer **200** with `partial_success` naming the rejected
  points, not 4xx. A collector may count that as success; an alert on rejected samples belongs in the default set.
- Mimir accepts any tenant id it is given and creates the tenant on first write. Nothing but the
  gateway stops a caller who reaches Mimir directly from choosing a tenant: Mimir's own port must
  be reachable only by the gateway and the platform (network policy), and the end-to-end suite
  must check that.

## Open points

1. Backend: Mimir (recommended), VictoriaMetrics or Cortex (decision 0031, product owner).
2. Object store: required from the site, or shipped with kurnik, and which (decision 0031).
3. Tenant networks reach the gateway: a new allowed destination (decision 0031, product owner).
4. Metrics part of the Tenant quota (API contract, team 2).
5. Console read path: read proxy per tenant behind the Kubernetes API (recommended) or OIDC at
   the gateway (console contract, team 4).
6. Collector: Prometheus agent or Alloy (class contract, team 1).
7. Sizing: memory and object store per 1,000 series and day, measured on the lab before 0.2.
