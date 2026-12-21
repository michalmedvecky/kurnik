# 0003 Hosted control planes before 0.1, with Kamaji

Status: accepted. Decided by the product owner on 2026-12-09. Fallback amended by [0015](0015-hosted-fallback.md).

## Context

Hosted control planes (control plane as pods in the management cluster) make clusters cheap and fast to create. Candidates: Kamaji and k0smotron (spec section 4a). Kamaji publishes only weekly edge builds for free; stable builds are sold.

## Decision

Class `hosted` ships before 0.1 and uses Kamaji, consumed as pinned edge releases that passed our end-to-end suite. Depending on a vendor that sells its stable builds is accepted. If the spike S6 fails, decision 0015 applies.

## Consequences

- A kurnik release pins one Kamaji edge version by digest and mirrors the image.
- The management cluster carries every hosted API server: its backup, restore and upgrade are tested as hard as the product.
- S6 must pass on a supported Cluster API core with both CAPMOX and the Kamaji provider (decision 0013).
- S6 passed on 2026-12-21 ([report](../spikes/reports/s6-2026-12-21.md)) with Kamaji 26.12.4-edge and its Cluster API provider v0.22.0 on Cluster API 1.15.0: the versions class `hosted` starts from.
