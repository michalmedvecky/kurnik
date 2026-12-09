# 0006 A network per tenant from 0.1

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

Tenants could share one network and be separated by firewall only, or each get their own. The first is less work; the second is needed for tenants that do not trust each other.

## Decision

Each tenant gets its own network in 0.1: the operator creates an SDN vnet and subnet in the zone of the `ProxmoxEnvironment`, with firewall rules, and grants the tenant token that vnet only. A network prepared by the administrator can be named instead (spec section 7).

## Consequences

- Routing between tenant networks, the management network and the outside is the site's job, not kurnik's; the installer checks reachability.
- The spike S8 settles the privileges, the firewall level and how CAPMOX uses a new vnet.
- Adds about 1 to 1.5 person-months to phase P2.
