# Tested versions

The main parts of this version of kurnik. A new installation and a cluster of
the newest classes get these versions, and the end-to-end tests run them
together on a Proxmox VE in CI, except where a row says otherwise.

## What you bring

| | Version |
| --- | --- |
| Proxmox VE | 9.2 or later, with `libpve-access-control` 9.2.3 or later. CI runs one node with the newest packages of Proxmox VE 9; several nodes are not tested there. |
| Management host | Linux on amd64 with Docker, [kind](https://kind.sigs.k8s.io) v0.33.0, `clusterctl` v1.15.0 |

## What this version does not do, or nobody has tested

The tests in CI run on one Proxmox node with local storage.

Not there yet:

- kurnik does not register node VMs with Proxmox HA. When a Proxmox node
  fails, nothing restarts its VMs elsewhere;
- kurnik does not keep the control-plane nodes of a cluster on different
  Proxmox nodes.

Not tested:

- clusters over several Proxmox nodes. They need a tenant network that spans
  the nodes, see [Install](install.md);
- volumes on shared LVM (iSCSI or Fibre Channel) that move to another Proxmox
  node. Creating, attaching and expanding them worked in a trial on one node;
- other shared storage, such as Ceph or NFS;
- identity providers other than [Dex](https://dexidp.io), for sign-in to clusters
  and to the console.

## Clusters

| | Newest classes `standard-v0.9.0`, `hosted-v0.5.0` |
| --- | --- |
| Kubernetes | v1.36.7 (recommended) and v1.37.4. v1.36.8 is offered too; it was last tested with `standard-v0.4.0`. |
| Node OS | Ubuntu 24.04, Flatcar. Hosted clusters are tested with Ubuntu only. |
| Cilium | 1.20.5. Cilium names Kubernetes 1.36 as its newest tested version; with 1.37, kurnik's own tests are the evidence. |
| MetalLB | 0.16.2, only to announce `LoadBalancer` addresses |
| Proxmox CSI plugin | chart 0.5.17 on the nodes, controller v0.23.0 |
| Proxmox cloud controller | v0.16.1 |
| Cluster autoscaler | v1.37.0 |
| Prometheus agent | v3.17.0 |

Clusters of both newest classes pass the conformance tests of Kubernetes
v1.37.4: all 462 tests on 2026-12-23, repeated weekly in CI.

Older classes stay installed for the clusters that use them, with their own
versions; [move a cluster](class-moves.md) to get newer ones.

## Management cluster

| | Version |
| --- | --- |
| Cluster API and its kubeadm providers | v1.15.0 |
| Proxmox provider (CAPMOX) | v0.9.2 with [kurnik's patches](../PATCHES.md): a released `kurnik` brings this image; if you build from source, see [Install](install.md#build-from-source) |
| IPAM provider | v1.1.1 |
| Helm add-on provider | v0.6.6 |
| Kamaji, for hosted control planes | 26.12.4-edge, provider v0.22.0 |
| Grafana Mimir, for managed monitoring | 3.2.7 |
| SeaweedFS, the bundled object store | 4.58 |

## Beside kurnik

| | Version |
| --- | --- |
| Rancher, outside the management cluster | 2.16.0, tested weekly in CI, see [Import a cluster into Rancher](rancher.md) |
