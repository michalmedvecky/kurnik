# cmd/kurnik

The installer CLI (team 4). In the PoC it has `kurnik init`, which installs
Cluster API, the Proxmox provider and the tenant operator into a local kind
cluster, stores the platform token, creates the installation's roles, the
groups `kurnik-<ID>-capmox`, `-csi` and `-ccm` and the parent pool
`kurnik-<ID>` on Proxmox (decision 0030), creates the `ProxmoxEnvironment` and
applies the classes and add-on sets. It wraps `kind`, `clusterctl` and
`kubectl`; the manifests are embedded from the repository (`embed.go`). `kurnik init` also installs managed monitoring from `config/monitoring/`
(decision 0031); `kurnik monitoring` does that step alone.
