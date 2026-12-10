# 0015 If Kamaji fails: fix it, else move `hosted` to 0.2

Status: accepted. Decided by the product owner on 2026-12-09. Amends [0003](0003-hosted-control-planes-kamaji.md).

## Context

Decision 0003 named k0smotron as the fallback. It runs k0s control planes, its kubeadm workers are unverified and Proxmox is not documented for it, so it would mean a second node flavour under time pressure ([proposal 0001](../proposals/0001-spec-gaps.md), gap 7).

## Decision

If the spike S6 fails, in this order: another combination of Kamaji edge release and Cluster API core; a Kamaji built by us from a pinned commit with our fix, offered upstream; then the class `hosted` moves to 0.2. k0smotron is evaluated only at that point.

## Consequences

- Hosted control planes before 0.1 stays the goal of decision 0003.
- With decision 0010 the other classes already keep Proxmox credentials out of tenant clusters, so a 0.1 without `hosted` loses the cost saving, not security.
- Moving `hosted` to 0.2 is a product owner decision when the first two steps have failed.
