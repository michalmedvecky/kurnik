# 0018 Cluster class names carry the release

Status: accepted. Decided by the product owner on 2026-12-10.

Note of 2026-12-23, when this record moved here from the closed pull request
[16](https://github.com/michalmedvecky/kurnik/pull/16). The code differs from the text below in three points:

- Classes are numbered on their own: `standard-v0.6.0` exists before kurnik 0.1. Decision
  [0033](0033-class-releases-never-change.md) has the rules for a class release, decision
  [0038](0038-class-moves.md) those for moving a cluster. The window of accepted classes would have to be
  rewritten for these numbers; no code checks it.
- Clusters on an older class are shown since 2026-12-23: `class` and `newerClass` in the status of the `Tenant`, and the
  operator's metric `kurnik_clusters` ([#236](https://github.com/michalmedvecky/kurnik/issues/236)).
- An administrator can start the move of a cluster too (decision 0038).

## Context

Cluster API rolls every cluster of a class when the class object changes. With one mutable class per family (`standard`), upgrading the platform would replace the machines of every tenant cluster at once, at a time no tenant chose.

## Decision

Class objects are named `<class>-v<release>` (for example `standard-v0.1.0`), where the release is the kurnik release in which that class last changed. A released class object never changes. A cluster moves to a newer class when its owner changes `classRef`.

Amended on 2026-12-10 after an independent review, before the first merge, and confirmed by the product owner the same day:

- A class object is never removed while a cluster refers to it (Cluster API cannot reconcile a cluster without its class).
- The name carries the release in which the class last changed, not every platform release: a patch release that does not touch a class adds no new name and asks nobody to edit `classRef`.
- A kurnik release accepts the classes of its own minor line and of the minor line before it. A window counted in releases would close after two patch releases.

## Consequences

- Users type a release in `classRef`; the spec's example changes accordingly.
- Each cluster is upgraded on its owner's schedule, one at a time.
- Clusters on a class older than the accepted window keep running and can be scaled and deleted, but must move to an accepted class before any other change of class or version (a rule about a field is checked only when that field changes; scaling down and deleting always work).
- A fix to a released class is a new class object, never an edit.
- The platform administrator loses the lever to push a security fix in a node image or an add-on: it reaches a cluster only when its owner changes `classRef`. So 0.1 must at least show the lag: `Tenant` status lists each cluster's class and whether a newer one exists, and a metric counts clusters per class.
