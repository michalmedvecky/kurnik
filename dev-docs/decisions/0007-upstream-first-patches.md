# 0007 Patches against other projects: upstream first, at most two releases

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

kurnik depends on projects it does not control (CAPMOX, the CSI plugin, Kamaji). A temporary patch becomes a permanent fork silently unless there is a rule.

## Decision

A patch is carried only after its upstream pull request is open, and is listed in `PATCHES.md` with that link and the release it first shipped in. If upstream has not merged it after two kurnik releases (about half a year), the product owner decides and records it: drop the feature, or own a fork.

## Consequences

- Team 3 owns `PATCHES.md` and brings every patch that reaches the limit to the product owner.
- A release with a carried patch says so in its notes.
