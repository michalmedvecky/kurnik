# api

The `kurnik.run/v1alpha1` API (team 2): `ProxmoxEnvironment`, one per
Proxmox cluster kurnik uses, and `Tenant`, a team with its own Proxmox pool,
tokens, VMID range, network and quota. The design is in the API contract
(`dev-docs/contracts/`). `make generate manifests` regenerates the deep-copy
code and the CRDs in `config/crd/bases/`.
