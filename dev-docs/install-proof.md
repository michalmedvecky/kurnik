# What proves the install page, and what does not

The commands of [Install kurnik, step by step](../docs/install.md) were run by script on 2026-12-23,
with kurnik at 136c07a (the day before at 9078e22 too), on a throwaway Proxmox VE 9.3 in CI (the container of
[`test/nested`](../test/nested/README.md)). Not done as written: `test/nested` prepared Proxmox and only the
checks of step 1 were run, without the one of IP forwarding; a separate CI job built the node image with the
page's script; tools that the CI machine already had were kept. Team 5 owns this page. Update it when the
install page changes what is proven.

The same run now repeats every Saturday, by hand, and for pull requests that change it: [`test/full-install`](../test/full-install/README.md).

## Proven

| What | How |
| --- | --- |
| The whole page in one installation: tenants `team-a` and `team-b`, clusters `web` and `shop`, five node VMs running at once | Every check of the page but that of IP forwarding; class `standard-v0.6.0`, Kubernetes v1.36.7 |
| The class's default machine sizes | Proxmox, and the nodes of `web`, report 2 vCPUs and 4 GiB for each control plane, 4 vCPUs and 8 GiB for each worker |
| The console in a browser | Chrome, from the front page to the tenant, the cluster and the form for a new cluster with the platform's answer; as the administrator, and as an owner of `team-a`, who sees nothing of `team-b` |
| [Restore of a cluster](../docs/cluster-backup.md#restore-a-cluster) from the bundled store | `web` restored to its first snapshot: what was made after it was gone. Then to the one kurnik took before that restore: that was back, and the app with its volume |
| [Opening an archive by hand](../docs/cluster-backup.md#open-an-archive-by-hand) from the bundled store | The page's commands with age 1.4.0; the snapshot's checksum is the one in the manifest |
| The management host from an empty Ubuntu 24.04, and after a restart (a VM of its own, without Proxmox) | Steps 2 to 4 with Docker and Go from their own sites; after the restart the routes, the inotify limits and a kind cluster are back, and the console starts again |
| Uninstall | No pool, user, group, role, storage, vnet, VM or disk of the installation is left on Proxmox. The template, its pool and the bootstrap storages' empty directories stay |

## Not proven by this run

- The download of a release in step 4: the weekly run builds from source, as the page's section *Build from source*
  says. A run with the input `release` covers the download.

Most of this needs real hardware:

- **32 GiB of memory in use.** The CI machine has 16 GiB. Proxmox was told that it has 64, so it placed the
  machines as on a large node, but idle nodes touch only part of their memory. The rest came from swap, from merging
  equal pages, and from dropping the nodes' page caches when memory was short. Clusters under load at these
  sizes were not run.
- **Times.** On that machine a cluster was `Available` after 4 to 8 minutes. A slow disk or link changes that; on a
  host whose CPUs are fully taken a node can also be replaced or never become ready (fix in [#227](https://github.com/michalmedvecky/kurnik/pull/227)).
- **A restore beside another tenant's cluster.** `web` was restored before `shop` was made, for lack of CPUs.
- **Several Proxmox nodes:** an SDN zone that spans nodes, placement, and the loss of a node.
- **Shared storage** (LVM on a SAN, Ceph, NFS). The run used thin LVM on one node.
- **Proxmox on its own kernel and network.** The container uses the CI machine's kernel and a virtual bridge,
  and the datacenter firewall's input policy was `ACCEPT`.
- **A restart of the Proxmox host** with clusters running.
- **Anything slow:** the six-hourly backups over a week, token rotation after 90 days.
