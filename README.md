# kurnik

kurnik is an open source platform that runs Kubernetes clusters on Proxmox VE.
You describe a cluster in one file, `kubectl apply` it, and get a conformant
cluster with autoscaling, storage and networking, inside the limits of your
tenant. It is built on Cluster API and adds only what is missing for Proxmox:
tenants with quotas and their own networks, tested cluster classes, an
installer and, from 0.3, an offline bundle.

"Kurník" is Czech for henhouse: the place where clusters hatch.

Status: it works and is tested on every change. `v0.1.0-rc.1` is the first
release candidate: a version to try, and everything may still change.
Today kurnik creates clusters from one file, on Ubuntu or Flatcar nodes, with
control planes in VMs or hosted in the management cluster; upgrades, scales,
backs up and restores them; keeps tenants apart, each with a quota, a network
and Proxmox tokens of its own; and brings a web console and monitoring. The
management cluster itself runs on one Linux machine or in a
[ready-made VM](docs/appliance.md). All tests so far ran on a single Proxmox
node. Installing needs internet access. An offline bundle is planned for 0.3,
a management cluster on Proxmox itself for a later release.

- [Install it, step by step](docs/install.md). All user pages are in
  [docs/](docs/README.md), with the [versions](docs/compatibility.md) that are
  tested together.
- The [specification](dev-docs/spec/spec.md) has the design, the
  [roadmap](dev-docs/roadmap.md) what comes next.
- To build and check the code, see [CONTRIBUTING.md](CONTRIBUTING.md).

Built by people and AI agents together; see [AGENTS.md](AGENTS.md).

Licensed under the [Apache License 2.0](LICENSE).
