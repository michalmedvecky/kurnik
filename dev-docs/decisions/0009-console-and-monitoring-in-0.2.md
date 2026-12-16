# 0009 Web console and managed monitoring are part of the product, in 0.2

Status: accepted. Decided by the product owner on 2026-12-09. Amended by
[decision 0024](0024-console-built-alongside-0.1.md): the console's base is
Headlamp, chosen during 0.1 without a spike.

## Context

The first design listed a graphical console as a non-goal and left monitoring
to the user beyond collecting metrics and shipping operator dashboards. The
product is meant for customers who expect a modern console with dashboards and
monitoring of their clusters.

## Decision

A customer-oriented web console and managed monitoring per tenant are part of
the product. They ship in 0.2, the release after 0.1; the scope of 0.1 does
not change (spec section 13a).

## Consequences

- The console is a client of the Kubernetes API with the user's own rights;
  it never becomes a second way to change things.
- 0.1 keeps three rules so that 0.2 needs no migration: state in object
  status, per-tenant metrics with usable labels, tenant owners from an
  identity provider.
- Base for the console and the metrics backend are chosen by spikes at the
  start of 0.2; the effort of 4 to 7 person-months is a guess until then.
