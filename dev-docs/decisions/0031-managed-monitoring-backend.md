# 0031 Managed monitoring: Grafana Mimir behind a tenant gateway

Status: **draft, for the product owner.** Proposed from the
[managed-monitoring spike](../spikes/reports/monitoring-2026-12-17.md) on 2026-12-17.

## Context

Release 0.2 includes managed monitoring per tenant (spec section 13a, decision 0009): collection in
the cluster class; storage and alerting in or beside the management cluster, isolated per tenant;
default alerts for what the platform is responsible for; retention and volume counted against the
tenant's quota; the remote-write variable of 0.1 and opting out stay possible. The candidates
named were Mimir, Thanos and VictoriaMetrics.

The spike compared them and ran Mimir behind a gateway: two tenants could not read, overwrite or
exhaust each other's metrics, rules or Alertmanager configuration, nor change the platform's
default rules.

## Decision (proposed)

1. **The metrics backend is Grafana Mimir** (AGPL-3.0), shipped as an unmodified upstream image,
   monolithic on small installations and split into components when it grows. It is the only
   candidate whose open source edition has per-tenant limits, per-tenant retention, a
   multi-tenant ruler and a multi-tenant Alertmanager. **Cortex** (Apache-2.0, same design) is the
   fallback if the AGPL licence is not acceptable. VictoriaMetrics needs no object store but keeps
   per-tenant retention and multi-tenant alert rules in its Enterprise edition.
2. **Mimir needs an S3-compatible object store.** Proposed: the installation names one (Ceph RGW,
   an existing S3 service) in the `ProxmoxEnvironment` or install configuration, and `kurnik init`
   checks it; kurnik does not ship its own object store in 0.2. (Alternative: ship one, at the
   cost of another stateful component to operate and upgrade.)
3. **A gateway is the only way in.** It authenticates every request (a write-only token per
   workload cluster, issued by the tenant operator) and sets the tenant from the credential,
   replacing any tenant header the caller sent. Mimir itself is reachable only from the gateway
   and the platform's own components.
4. **Tenant networks may reach the gateway**: the operator's VM firewall rules (decisions 0023,
   0029) allow every tenant subnet to the gateway's address and port, and nothing else of the
   management cluster.
5. **Default alerts** live in a rule namespace `kurnik-platform` of every tenant, written by the
   operator and protected in Mimir, so tenants read but cannot change them. Tenants add their own
   rules and set their own receivers.
6. **The Tenant quota gets a metrics part** (retention, active series, ingestion rate), which the
   operator writes into Mimir's per-tenant limits. The API change goes through the `kurnik.run`
   contract.

## Consequences

- Team 1: a collector in the class and add-on set (Prometheus agent or Alloy), writing to the
  managed endpoint, the user's remote-write URL, or both; a class variable to opt out.
- Team 2: tokens per workload cluster; per-tenant Mimir limits and default rules; the firewall
  destination for the gateway; one remote-write per tenant for what the management cluster
  collects (hosted control planes, autoscaler, CSI and cloud controllers, quota).
- Team 4: the console reads metrics through the Kubernetes API (a read proxy per tenant namespace,
  reached with `services/proxy` under tenant RBAC), so it stays a client of that API only; the
  object store requirement in `docs/` and in `kurnik init`.
- Team 5: the end-to-end suite runs the isolation checks of the spike against the real gateway,
  and checks that Mimir is unreachable from tenant networks.
- Sizing (memory, object store per series and day) is measured on the lab before 0.2.
