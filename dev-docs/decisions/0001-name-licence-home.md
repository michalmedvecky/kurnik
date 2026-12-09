# 0001 Name, licence and home

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

The project needs a name, a licence and a place before any identifier exists; an API group cannot be renamed later without migrating every object.

## Decision

Name **kurnik**. Licence Apache-2.0, as everything it builds on. Home: `github.com/michalmedvecky/kurnik`, private until the product owner publishes it. API group and domain: `kurnik.run`.

## Consequences

- The domain `kurnik.run` must be registered by the product owner before the first public commit (spec section 15, Q1, lists what was checked).
- A move to a GitHub organisation changes image and Go module paths; if it happens, it happens before 0.1.
- CLI `kurnik`, namespace `kurnik-system`.
