# kurnik

kurnik is an open source platform that runs Kubernetes clusters on Proxmox VE.
You describe a cluster in one file, `kubectl apply` it, and get a conformant
cluster with autoscaling, storage and networking, inside the limits of your
tenant. It is built on Cluster API and adds only what is missing for Proxmox:
tenants with quotas and their own networks, tested cluster classes, an
installer and an offline bundle.

"Kurník" is Czech for henhouse: the place where clusters hatch.

Status: phase P0 of the [plan](dev-docs/plan.md). The repository holds the
design and the scaffold of the tenant operator; nothing is usable yet. Start
with the [specification](dev-docs/spec/spec.md); to build and check the code
see [CONTRIBUTING.md](CONTRIBUTING.md).

Built by people and AI agents together; see [AGENTS.md](AGENTS.md).

Licensed under the [Apache License 2.0](LICENSE).
