# 0003 Hosted control planes before 0.1, with Kamaji

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

Hosted control planes (control plane as pods in the management cluster) make clusters cheap and fast to create. Candidates: Kamaji and k0smotron (spec section 4a). Kamaji publishes only weekly edge builds for free; stable builds are sold.

## Decision

Class `hosted` ships before 0.1 and uses Kamaji, consumed as pinned edge releases that passed our end-to-end suite. Depending on a vendor that sells its stable builds is accepted. k0smotron is the fallback if the spike S6 fails.

## Consequences

- A kurnik release pins one Kamaji edge version by digest and mirrors the image.
- The management cluster carries every hosted API server: its backup, restore and upgrade are tested as hard as the product.
- S6 must find one Cluster API version that both CAPMOX and the Kamaji provider accept.
