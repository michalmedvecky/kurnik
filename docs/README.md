# User documentation

How to install, configure and operate kurnik. `v0.1.0-rc.1`, the first release
candidate, is the version these pages install. Team 5 installs kurnik using only
this folder: if they have to read code, the page is wrong.

- [Install kurnik, step by step](install.md): from an empty Proxmox VE to
  two isolated tenants with clusters, an app, monitoring and the console,
  with a check after every step. Start here.
- [Tested versions](compatibility.md): Proxmox VE, Kubernetes and the main
  parts kurnik installs.
- [Troubleshooting](troubleshooting.md): known failures and their fixes.
- [Quick start](poc-quickstart.md): the reference behind the install page,
  each feature in depth.
- [Autoscaling node pools](autoscaling.md): nodes that come and go with the
  load, from zero.
- [Tenants and clusters from Git](gitops.md): an example repository for Flux
  and Argo CD.
- [Hosted control planes](hosted.md): clusters whose control plane runs in the
  management cluster instead of in VMs.
- [Upgrade a cluster to a newer Kubernetes](upgrade-kubernetes.md): one change
  of the version replaces the nodes, for every kind of cluster.
- [Sizing managed monitoring](monitoring-sizing.md): series, memory, disk and
  object store for managed monitoring.
- [Alerts by e-mail, Slack or webhook](alerts.md): send a tenant's alerts
  somewhere, and what the administrator sets for it.
- [The web console for your tenants](console.md): owners sign in with a browser
  and your identity provider, without a kubeconfig.
- [Flatcar nodes](flatcar.md): nodes on an operating system that is replaced,
  never patched, instead of Ubuntu.
- [Backing up and restoring the management cluster](backup.md): encrypted
  etcd backups off the host, and how to restore them.
- [Move a cluster to a newer class](class-moves.md): newer add-ons and node
  settings for a running cluster, in place.
- [Backups of your clusters](cluster-backup.md): the etcd snapshots kurnik
  takes of every tenant cluster, where they go, and how to restore a cluster.
- [CIS Kubernetes Benchmark](cis-benchmark.md): what an auditor's checks find in
  a new cluster, and why.
- [Import a cluster into Rancher](rancher.md): see and manage a cluster in a
  Rancher you already have.
- [Install with the appliance](appliance.md): import the kurnik VM into
  Proxmox and install from a web wizard.
