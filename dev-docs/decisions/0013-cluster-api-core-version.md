# 0013 Pin the newest supported Cluster API core that passes our suite

Status: accepted. Decided by the product owner on 2026-12-09. Amends [0002](0002-cluster-api-foundation.md).

## Context

CAPMOX v0.9 states support for Cluster API 1.11 and 1.12. Both are end of life (1.12 since 2026-12-08) and stop at Kubernetes 1.35. CAPMOX and the Kamaji provider both implement the v1beta2 contract, so newer core releases accept them; what is missing is a test ([proposal 0001](../proposals/0001-spec-gaps.md), gap 5).

## Decision

A kurnik release pins the newest supported Cluster API core release on which the end-to-end suite passes with every provider. Where CAPMOX has not stated support, our suite is the evidence; the version bump is contributed to CAPMOX and carried under decision 0007 if it stalls. A new Kubernetes minor is supported within about four weeks after the last pinned component supports it, per class; a target, not a guarantee.

## Consequences

- The spikes S1 and S6 try core 1.15, 1.14 and 1.13, newest first.
- This replaces "kurnik follows the versions CAPMOX supports" in decision 0002.
- kurnik writes only `v1beta2` Cluster API objects.
- The class `standard` may support a Kubernetes minor before `hosted` does.
