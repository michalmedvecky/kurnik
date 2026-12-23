# 0014 Build on Ubuntu LTS first; Flatcar as a parallel track

Status: accepted. Decided by the product owner on 2026-12-09. Amends [0004](0004-flatcar-node-os.md). Amended by
[0041](0041-scope-of-0.1.md): Flatcar is a choice in 0.1 and becomes the default in 0.4; it does not move to "Later".

## Context

Flatcar needs Ignition bootstrap data, an alpha feature of the kubeadm bootstrap provider, and is a community platform on Proxmox VE. With it on the critical path, P1 stacked that risk on top of CAPMOX and Kamaji ([proposal 0001](../proposals/0001-spec-gaps.md), gap 7).

## Decision

P1 to P3 are built on Ubuntu LTS, the reference path of image-builder, kubeadm and CAPMOX. Flatcar runs as a parallel track against the same end-to-end suite and becomes the default node OS before 0.1 once it is green. Ubuntu LTS is a supported node OS in 0.1 either way.

## Consequences

- The goal of decision 0004 stands: Flatcar is the intended default for 0.1.
- The spike S7 no longer blocks P1. If the Flatcar track is not green by the 0.1 gate, Ubuntu LTS is the default and Flatcar moves to "Later".
- Two node images in CI from P1 on (work package W24).
- "Ubuntu LTS as a second node OS" leaves the "Later" list.
- S7 passed for workers on 2026-12-22 ([report](../spikes/reports/s7-2026-12-22.md)); the rest of the track is in [issue 169](https://github.com/michalmedvecky/kurnik/issues/169). How a cluster picks its node OS: [0036](0036-node-os-variable.md).
