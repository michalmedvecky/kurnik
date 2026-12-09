# 0008 One human maintainer, part time, with AI agents

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

Maintaining a public project is about the work of one person permanently (spec section 13).

## Decision

One human, the product owner, decides, reviews and approves, part time. AI agents implement, test and do routine releases, organised as in `AGENTS.md`.

## Consequences

- The phase table is held strictly; additions go to "Later".
- The project promises no response times on issues.
- Every routine task (release, dependency bump, compatibility matrix) is a pipeline an agent can run.
- A bus factor of one is a stated risk until a second maintainer joins.
