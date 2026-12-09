# 0002 Cluster API is the foundation

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

A platform that creates clusters by applying an object could define its own cluster API and controllers, or build on Cluster API and its Proxmox provider (CAPMOX).

## Decision

Build on Cluster API. A cluster is a plain `Cluster` with a managed topology (ClusterClass); kurnik defines no cluster API of its own. New code is only what is missing: tenancy, classes and add-ons, installer, tests (spec section 2).

## Consequences

- kurnik follows the versions CAPMOX supports and contributes there what it lacks.
- ClusterClass is beta upstream; our classes follow its changes.
- No own machine controller, no own hosted control plane implementation.
