# 0004 Flatcar is the default node OS

Status: accepted. Decided by the product owner on 2026-12-09. Carried out as amended by [0014](0014-ubuntu-first-flatcar-track.md).

## Context

Nodes are replaced, never patched. Candidates were Ubuntu LTS (the reference path of image-builder and kubeadm) and Flatcar Container Linux (immutable, no package manager).

## Decision

Flatcar Container Linux is the node OS for 0.1.

## Consequences

- Bootstrap data is Ignition, an alpha feature of the kubeadm bootstrap provider behind a feature gate; Flatcar lists Proxmox VE as a community platform (spec section 16).
- The spike S7 proves the path, including iSCSI and the guest agent. If it fails, Ubuntu LTS is the fallback for 0.1 and this record is superseded.
- Ubuntu LTS is built first and stays supported in 0.1 (decision 0014).
