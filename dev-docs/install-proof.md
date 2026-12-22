# What proves the install page, and what does not

[Install kurnik, step by step](../docs/install.md) was followed from step 0 to step 15 on 2026-12-22,
command by command, on a throwaway Proxmox VE 9.3 in CI (the container of
[`test/nested`](../test/nested/README.md)). Team 5 owns this page. Update it when the install page is
proven again.

## Proven

| What | How |
| --- | --- |
| The whole page in one installation: tenants `team-a` and `team-b`, clusters `web` and `shop`, five node VMs running at once | Every check of the page; class `standard-v0.6.0`, Kubernetes v1.36.7 |
| The class's default machine sizes | Proxmox and the nodes report 2 vCPUs and 4 GiB for each control plane, 4 vCPUs and 8 GiB for each worker |
| The console in a browser | Chrome, from the front page to the tenant, the cluster and the form for a new cluster with the platform's answer; as the administrator, and as an owner of `team-a`, who sees nothing of `team-b` |
| [Backups of clusters](../docs/cluster-backup.md) in the bundled store | `web` restored to its first snapshot, which is older than the app, then to the one kurnik took before that restore: the app was back with its volume |
| Uninstall | Nothing of the installation is left on Proxmox but the template and its pool |

## Not proven by this run

CI cannot show these; they need real hardware:

- **32 GiB of memory in use.** The CI machine has 16 GiB. Proxmox was told that it has 64, so it placed the
  machines as on a large node, but idle nodes touch only part of their memory. Clusters under load at these
  sizes were not run.
- **Times.** On that machine a cluster was `Available` after 4 to 5 minutes. A slow disk or link changes that.
- **Several Proxmox nodes:** an SDN zone that spans nodes, placement, and the loss of a node.
- **Shared storage** (LVM on a SAN, Ceph, NFS). The run used thin LVM on one node.
- **Proxmox on its own kernel and network.** The container uses the CI machine's kernel and a virtual bridge,
  and the datacenter firewall's input policy was `ACCEPT`.
- **A restart of the Proxmox host** with clusters running.
- **Anything slow:** the six-hourly backups over a week, token rotation after 90 days.
