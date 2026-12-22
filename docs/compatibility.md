# Tested versions

What one version of kurnik installs and is tested with. kurnik pins these
versions: `kurnik init` and the cluster classes install exactly them, and the
end-to-end tests run them together on a Proxmox VE in CI.

## What you bring

| | Version |
| --- | --- |
| Proxmox VE | 9.2 or later. CI installs the newest packages of Proxmox VE 9 on every run. |
| Management host | Linux on amd64 with Docker, [kind](https://kind.sigs.k8s.io) v0.33.0, `clusterctl` v1.15.0 |

## Clusters

| | Newest classes `standard-v0.6.0`, `hosted-v0.2.0` |
| --- | --- |
| Kubernetes | v1.36.7 (recommended), v1.36.8, v1.37.4 |
| Node OS | Ubuntu 24.04, Flatcar |
| Cilium | 1.20.5. Cilium names Kubernetes 1.36 as its newest tested version; with 1.37, kurnik's own tests are the evidence. |
| Proxmox CSI plugin | chart 0.5.17 on the nodes, controller v0.23.0 |
| Proxmox cloud controller | v0.16.1 |
| Cluster autoscaler | v1.37.0 |
| Prometheus agent | v3.17.0 |

Older classes stay installed for the clusters that use them, with their own
versions; [move a cluster](class-moves.md) to get newer ones.

## Management cluster

| | Version |
| --- | --- |
| Cluster API and its kubeadm providers | v1.15.0 |
| Proxmox provider (CAPMOX) | v0.9.2 with [kurnik's patches](../PATCHES.md) |
| IPAM provider | v1.1.1 |
| Helm add-on provider | v0.6.6 |
| Kamaji, for hosted control planes | 26.12.4-edge, provider v0.22.0 |
| Grafana Mimir, for managed monitoring | 3.2.7 |
| SeaweedFS, the bundled object store | 4.58 |
