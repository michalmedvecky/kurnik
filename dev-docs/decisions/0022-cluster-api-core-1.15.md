# 0022 Pin Cluster API core 1.15

Status: accepted. Decided in the PoC on 2026-12-15 under the rule of [0013](0013-cluster-api-core-version.md).

## Context

Decision 0013 pins the newest supported Cluster API core release on which our suite passes with
every provider, trying 1.15, 1.14 and 1.13 newest first. Spike S1
([report](../spikes/reports/s1-2026-12-15.md)) ran CAPMOX v0.9.2 with core 1.15.0 on Proxmox VE
9.3: create, scale, upgrade, MachineHealthCheck remediation and deletion passed;
`clusterctl move` was not run (it belongs to P1's management cluster on Proxmox). The
end-to-end test of the PoC passed on the same combination.

## Decision

kurnik pins Cluster API core, kubeadm bootstrap and kubeadm control plane **v1.15.0**. Core 1.14
and 1.13 are not tried. CAPMOX has not stated support for 1.15; S1 is the evidence, and stating
it upstream is contributed to CAPMOX.

First row of the compatibility matrix (team 5 owns the matrix; this row is what was run):

| Kubernetes (workload) | Kubernetes (management) | Cluster API | CAPMOX | Proxmox VE | IPAM in-cluster | CAAPH | Cilium | kube-vip | Cloud controller | CSI plugin |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1.36.7, 1.36.8 | 1.37.0 (kind) | 1.15.0 | 0.9.2 + #978 | 9.3.1 | 1.1.1 | 0.6.6 | 1.20.5 | 1.3.2 | 0.16.1 | 0.23.0 |

## Consequences

- `kurnik init` installs these versions with `clusterctl init` and explicit versions.
- S6 (Kamaji) is run on core 1.15 first, then 1.14 (decision 0013).
- `clusterctl move` is tested with the management cluster on Proxmox in P1; if it fails because
  of the core, this decision is revisited.
- CAPMOX's own CI does not test 1.15: every CAPMOX or core bump runs our end-to-end suite first.
