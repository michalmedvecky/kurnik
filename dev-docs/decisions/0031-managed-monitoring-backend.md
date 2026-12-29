# 0031 Managed monitoring: Grafana Mimir behind a tenant gateway

Status: accepted. Proposed from the
[managed-monitoring spike](../spikes/reports/monitoring-2026-12-17.md) on 2026-12-17. The product
owner chose Grafana Mimir on 2026-12-17 (item 1, licence included) and decided items 2-5 on
2026-12-18. The bundled object store of item 2 is chosen in the
[object store spike](../spikes/reports/monitoring-object-store-2026-12-18.md).

## Context

Release 0.2 includes managed monitoring per tenant (spec section 13a, decision 0009): collection in
the cluster class; storage and alerting in or beside the management cluster, isolated per tenant;
default alerts for what the platform is responsible for; retention and volume counted against the
tenant's quota; the remote-write variable of 0.1 and opting out stay possible; logs decided with
the design. The spec named Mimir, Thanos and VictoriaMetrics as candidates.

The spike compared them and ran Mimir behind a gateway: two tenants could not read or overwrite
each other's metrics, rules or Alertmanager configuration, could not exceed their series limit at
the other's cost, could not reach Mimir's admin and cross-tenant endpoints, and could not change
the platform's default rules. Read-side limits (query cost) were configured but not tested.

## Decided by the product owner

1. **Backend and licence. Accepted 2026-12-17: Grafana Mimir (AGPL-3.0).** Proposed by the
   teams: shipped as an unmodified upstream image, monolithic on small installations and split
   into components when it grows. Of
   the three candidates named in the spec, it is the only one whose open source edition has
   per-tenant limits, per-tenant retention, a multi-tenant ruler and a multi-tenant Alertmanager.
   VictoriaMetrics needs no object store but keeps per-tenant retention and multi-tenant alert
   rules in its Enterprise edition; Thanos needs a ruler, an Alertmanager and a compactor per
   tenant. The product owner was offered Mimir, VictoriaMetrics and, in place of Thanos, Cortex
   (Apache-2.0, the project Mimir grew from, same design; not tried) as the alternative without
   AGPL, and chose Mimir.
2. **Object store. Accepted 2026-12-18: both, the bundled one by default.** Mimir needs
   S3-compatible storage. By default kurnik deploys its own, so an installation works without
   preparing one; an installation that already runs one (Ceph RGW, an existing S3 service) names
   it instead, and `kurnik init` checks it. The bundled store is
   [SeaweedFS](../spikes/reports/monitoring-object-store-2026-12-18.md) (Apache-2.0);
   when it is used, kurnik also owns its upgrades and its data's protection.
3. **What a tenant can reach. Accepted 2026-12-18:** the monitoring gateway's address and port
   become an allowed destination of the default firewall policy (spec section 7) for every tenant
   network, and nothing else of the management cluster is added.
   Since 2026-12-22 the gateway also serves an etcd snapshot to a cluster that is being restored
   (decision [0039](0039-workload-etcd-backup.md)).
4. **Tenant API. Accepted 2026-12-18:** the Tenant's quota gets a metrics part, set by the
   administrator (for example active series and retention; the fields are settled in the
   `kurnik.run` contract), which the operator writes into Mimir's per-tenant limits.
5. **Logs. Accepted 2026-12-18:** only metrics in 0.2; logs come in a later release. Loki would
   then use the same tenant header, gateway and object store.

## Decided by the teams within the above

- The gateway is the only way in for tenants: it authenticates every request (a write-only token
  per workload cluster, issued by the tenant operator), sets the tenant from the credential, passes
  only the per-tenant APIs and refuses every other path. Mimir itself is reachable only from the
  gateway and the platform.
- Default alerts live in a protected rule namespace `kurnik-platform` of every tenant, written by
  the operator; tenants read it but cannot change it. Tenants add their own rules and receivers;
  what 0.2 offers them for that is in decision 0047.
- The console reads metrics through the Kubernetes API, with a read proxy per tenant namespace
  that applies the gateway's rules, so it stays a client of that API only.
- The collector in the class: Prometheus agent or Alloy.

## Consequences

- Team 1: a collector in the class and add-on set, writing to the managed endpoint, the user's
  remote-write URL, or both; a class variable to opt out.
- Team 2: tokens per workload cluster; per-tenant Mimir limits and default rules; the firewall
  destination for the gateway; one remote-write per tenant for what the management cluster
  collects (hosted control planes, autoscaler, CSI and cloud controllers, quota); the metrics part
  of the `kurnik.run` contract.
- Team 4: the read proxy and the console's dashboards; the object store in `docs/` and in
  `kurnik init` (deploy the bundled one by default, or check the site's).
- Team 5: the end-to-end suite runs the spike's isolation checks against the real gateway and
  checks that Mimir is unreachable from tenant networks.
- Effort for managed monitoring alone: about 2.5-3.5 person-months (a guess, spike report).
  Sizing (memory, object store per series and day, query limits) is measured on the lab before 0.2.
