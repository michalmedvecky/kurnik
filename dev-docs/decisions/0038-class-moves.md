# 0038 A running cluster moves to a newer class release

Status: accepted. Decided by the product owner on 2026-12-22 (all three points of the decision). It
replaces the refusal in decision [0033](0033-class-releases-never-change.md).

## Context

A cluster keeps the class release it was made with, so it never gets newer add-ons or node settings
(issue 101). Changing the class of a running cluster was refused, because the add-on provider uninstalls
the charts of a cluster that leaves its add-on set. An add-on hand-over avoids that; it was tried in CI.
[Proposal 0004](../proposals/0004-class-moves.md) has the facts, the sequence and the alternatives.

## Decision

- **Running clusters can move** to another release of their class family, in 0.3. The operator hands the
  add-ons over and upgrades them in place, then every node is replaced once, control plane first.
- **Forward only.** A move can be cancelled, by putting the old class name back, until the add-ons begin
  to change. After that the way out of a problem is a fixed newer release.
- **The cluster's owner starts it,** by changing `spec.topology.classRef.name`; an administrator can too.
  Nothing moves on its own, also not when a new version of kurnik is installed.

## Consequences

- Class releases still never change (decision 0033). New rules for a release are in section 5 of the
  proposal: its add-ons must work on nodes of the release before it, chart names stay, and it changes only
  what Cluster API lets change on a running control plane.
- A move and a change of the Kubernetes version are two steps, never one edit.
- Until the move is released, the webhook refuses it as before (`[ClassChange]`).
