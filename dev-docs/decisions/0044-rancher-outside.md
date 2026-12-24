# 0044 Rancher stays outside the management cluster

Status: accepted. Decided by the product owner on 2026-12-23.

## Context

The roadmap planned for 0.4 that Rancher imports kurnik clusters through Rancher Turtles
([issue 120](https://github.com/michalmedvecky/kurnik/issues/120)). Spike S11
([pull request 245](https://github.com/michalmedvecky/kurnik/pull/245)) tried it with Rancher 2.16.0:

- Turtles needs Rancher inside kurnik's management cluster. Its defaults replace kurnik's Cluster API by an older
  one, new tenants are refused until the operator gets one more right, the deletion of an imported cluster can hang, and
  Rancher's administrators become administrators of every tenant.
- A Rancher in a cluster of its own imports a kurnik cluster with its generic import. Nothing in kurnik changes.

## Decision

kurnik supports and tests Rancher **outside** the management cluster, with the generic import. Rancher in the
management cluster, and so Rancher Turtles, is not supported in 0.4.

## Consequences

- A cluster is imported by applying one manifest in it, by whoever administers the cluster, not by a label on the `Cluster`.
- The operator gets no rights for Rancher.
- The user docs tell not to install Rancher in the management cluster, and how to repair Cluster API if someone did.
