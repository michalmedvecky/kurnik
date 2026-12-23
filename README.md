# kurnik

kurnik is an open source platform that runs Kubernetes clusters on Proxmox VE.
You describe a cluster in one file, `kubectl apply` it, and get a conformant
cluster with autoscaling, storage and networking, inside the limits of your
tenant. It is built on Cluster API and adds only what is missing for Proxmox:
tenants with quotas and their own networks, tested cluster classes, an
installer and an offline bundle.

"Kurník" is Czech for henhouse: the place where clusters hatch.

Status: a working proof of concept, before its first release. You build it from
source; everything may still change. To try it on your own Proxmox VE, follow
[Install kurnik, step by step](docs/install.md); the rest of the user
documentation is in [docs/](docs/README.md). What comes next is in the
[roadmap](dev-docs/roadmap.md), the design in the
[specification](dev-docs/spec/spec.md). To build and check the code see
[CONTRIBUTING.md](CONTRIBUTING.md).

Built by people and AI agents together; see [AGENTS.md](AGENTS.md).

Licensed under the [Apache License 2.0](LICENSE).
