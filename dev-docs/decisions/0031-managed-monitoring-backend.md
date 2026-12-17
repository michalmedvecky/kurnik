# 0031 Managed monitoring: Grafana Mimir behind a tenant gateway

Status: partly accepted. Proposed from the
[managed-monitoring spike](../spikes/reports/monitoring-2026-12-17.md) on 2026-12-17. The product
owner chose Grafana Mimir on 2026-12-17 (item 1, licence included); items 2-5 are still proposals
for the product owner.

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

## For the product owner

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
2. **Object store.** Mimir needs S3-compatible storage. Proposed: the installation names one (Ceph
   RGW, an existing S3 service) and `kurnik init` checks it; kurnik does not ship an object store
   in 0.2. Alternative: ship one, at the cost of another stateful component to operate and upgrade.
3. **What a tenant can reach.** Proposed: add the monitoring gateway's address and port to the
   allowed destinations of the default firewall policy (spec section 7), for every tenant network.
4. **Tenant API.** Proposed: the Tenant's quota gets a metrics part (retention, active series,
   ingestion rate), which the operator writes into Mimir's per-tenant limits. A public API change.
5. **Logs.** Proposed: not in 0.2. Loki would later use the same tenant header, gateway and object
   store.

## Decided by the teams within the above

- The gateway is the only way in for tenants: it authenticates every request (a write-only token
  per workload cluster, issued by the tenant operator), sets the tenant from the credential, passes
  only the per-tenant APIs and refuses every other path. Mimir itself is reachable only from the
  gateway and the platform.
- Default alerts live in a protected rule namespace `kurnik-platform` of every tenant, written by
  the operator; tenants read it but cannot change it. Tenants add their own rules and receivers.
- The console reads metrics through the Kubernetes API, with a read proxy per tenant namespace
  that applies the gateway's rules, so it stays a client of that API only.
- The collector in the class: Prometheus agent or Alloy.

## Consequences

Consequences that depend on items 2-5 wait for those decisions (marked with the item).

- Team 1: a collector in the class and add-on set, writing to the managed endpoint, the user's
  remote-write URL, or both; a class variable to opt out.
- Team 2: tokens per workload cluster; per-tenant Mimir limits and default rules; the firewall
  destination for the gateway (item 3); one remote-write per tenant for what the management cluster
  collects (hosted control planes, autoscaler, CSI and cloud controllers, quota); the metrics part
  of the `kurnik.run` contract (item 4).
- Team 4: the read proxy and the console's dashboards; the object store requirement in `docs/` and
  in `kurnik init` (item 2).
- Team 5: the end-to-end suite runs the spike's isolation checks against the real gateway and
  checks that Mimir is unreachable from tenant networks.
- Effort for managed monitoring alone: about 2.5-3.5 person-months (a guess, spike report).
  Sizing (memory, object store per series and day, query limits) is measured on the lab before 0.2.
