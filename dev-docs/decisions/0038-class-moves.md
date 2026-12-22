# 0038 A running cluster moves to a newer class release

Status: accepted. Decided by the product owner on 2026-12-22 (all three points of the decision). It
replaces the refusal in decision [0033](0033-class-releases-never-change.md).

## Context

A cluster keeps the class release it was made with, so it never gets newer add-ons or node settings
(issue 101). Changing the class of a running cluster was refused, because the add-on provider uninstalls
the charts of a cluster that leaves its add-on set. An add-on hand-over avoids that; it was tried in CI.
[Proposal 0004](../proposals/0004-class-moves.md) has the facts, the sequence and the alternatives.

## Decision

- **Running clusters can move** to a newer class release, in 0.3. The cluster is upgraded in place and
  every node is replaced once.
- **Forward only.** A move can be cancelled, by putting the old class name back, until the add-ons begin
  to change. After that the way out of a problem is a fixed newer release.
- **The cluster's owner starts it,** by changing `spec.topology.classRef.name`; an administrator can too.
  Nothing moves on its own, also not when a new version of kurnik is installed.

## Consequences

- The design is the team's, not part of the decision: the operator hands the add-ons over and upgrades
  them first, then replaces the control plane, then the workers.
- Class releases still never change (decision 0033). Each release names the releases a cluster may come
  from, and its add-ons must work on nodes of every one of them. The other new rules for a release are in
  section 5 of the proposal.
- This covers releases of one class family, for families with control-plane machines. Two things stay
  open: moving the management cluster from `standard` to `standard-ha` (spec section 11), and moves of
  class `hosted`.
- A move and a change of the Kubernetes version are two steps, never one edit.
- Until the move is released, the webhook refuses it as before (`[ClassChange]`).
