# 0018 Cluster class names carry the release

Status: accepted. Decided by the product owner on 2026-12-10.

## Context

Cluster API rolls every cluster of a class when the class object changes. With one mutable class per family (`standard`), upgrading the platform would replace the machines of every tenant cluster at once, at a time no tenant chose.

## Decision

Class objects are named `<class>-v<release>` (for example `standard-v0.1.0`) and never change once released. A platform upgrade adds the classes of the new release. A cluster moves to a newer release when its owner changes `classRef`. A release accepts its own classes and those of the release before it.

## Consequences

- Users type the release in `classRef`; the spec's example changes accordingly.
- Each cluster is upgraded on its owner's schedule, one at a time.
- Old class objects stay installed for one release; clusters left on an older class keep working and can be scaled and deleted, but must move to an accepted class before any other change of class or version (the ratchet rule of the `kurnik.run` API contract).
- A fix to a released class is a new release, never an edit.
- Users need a way to see that a newer class exists (open point in the cluster class contract).
