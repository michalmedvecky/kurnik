# 0024 The web console is built alongside 0.1 and ships in 0.2

Status: accepted. Decided by the product owner on 2026-12-16 (parallel work and
English with localisation). The product owner also decided the contract's
open points the same day (section 9 of the contract).
Amends [decision 0009](0009-console-and-monitoring-in-0.2.md): the console's
base is chosen now, without a spike.

## Context

[Decision 0009](0009-console-and-monitoring-in-0.2.md) puts the web console
in 0.2 and leaves its work packages until two spikes at the start of 0.2. A
concept of the console now exists (screens for tenant owners and platform
administrators, a create-cluster wizard, node pools, upgrades), and it
showed what the 0.1 API lacks for it: usage in `Tenant.status`, refusals a
tenant owner can read, node capacity, one list of offered classes and
versions, and a quota check on growth.

The console is a client of the management cluster's API only (spec 13a). It
touches the core of kurnik in one place: what the core exposes in its
objects.

## Decision

1. Work on the console starts now, in parallel with 0.1. It still ships in
   0.2 and is not a gate of any 0.1 phase.
2. The interface between the two is the contract
   [console-api.md](../contracts/console-api.md). Once it is approved, 0.1
   implements its additions (work packages W25 and W8, phase P2). They also
   serve `kubectl`, the CLI and metrics.
3. The console never duplicates a rule the platform enforces. It asks the
   API server with a server-side dry run, so quota, classes and versions are
   decided only by the webhook and the grant.
4. The console is developed and tested without Proxmox: fixtures and Cluster
   API's Docker provider on kind. The Proxmox lab is for the release run.
5. The console is in English and localisable from the first line: all its
   strings in a message catalogue; platform messages are translated by
   their stable reason.
6. The base is Headlamp with a kurnik plugin (decided by the product owner
   on 2026-12-16). No spike for the base; the plugin's first milestone
   shows where Headlamp falls short.

## Consequences

- Team 4 owns the console (the Headlamp plugin), its fixtures and its CI.
- Team 2 adds C1 to C4, C6 and C7 to the tenant operator in 0.1; team 1
  adds C5 to the classes and C8 with the class `hosted`. Both keep the
  contract's fields stable.
- Order of console work: the plugin skeleton with sign-in; read-only screens (they rest on Cluster
  API types); the wizard and node pools once the cluster class contract
  ([pull request 16](https://github.com/michalmedvecky/kurnik/pull/16)) is
  approved; the administrator screens once the `kurnik.run` API contract
  ([pull request 15](https://github.com/michalmedvecky/kurnik/pull/15)) is
  approved.
- C4 and C5 widen what a tenant owner can read (own `Tenant`, cluster
  classes); approved by the product owner on 2026-12-16.
