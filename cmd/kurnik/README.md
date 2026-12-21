# cmd/kurnik

The installer CLI (team 4). In the PoC it has `kurnik init`, which installs
Cluster API, the Proxmox provider and the tenant operator into a local kind
cluster, stores the platform token, creates the installation's roles, the
groups `kurnik-<ID>-capmox`, `-csi` and `-ccm` and the parent pool
`kurnik-<ID>` on Proxmox (decision 0030), creates the `ProxmoxEnvironment` and
applies the classes and add-on sets. It wraps `kind`, `clusterctl` and
`kubectl`; the manifests are embedded from the repository (`embed.go`). `kurnik init` also installs managed monitoring from `config/monitoring/`
(decision 0031); `kurnik monitoring` does that step alone.

`kurnik uninstall` deletes the clusters, the tenants and the kind cluster.
With `--all --token-file`, it also stops the operator and deletes every
`kurnik-<ID>-*` object on each environment's Proxmox endpoint
(`proxmox.Client.ListInstallation`, `CheckInstallation`,
`DeleteInstallation`). It first checks every endpoint, and deletes nothing
while a pool has a member or a storage holds a volume or cannot be read.

`kurnik backup` and `kurnik restore` save and remake the kind management
cluster: an etcd snapshot, the cluster's CA and an inventory of the kurnik and
Cluster API objects, in one age-encrypted archive in a directory or an S3
bucket (decision 0034, `docs/backup.md`). Restore makes a new kind cluster with
the old CA mounted at `/etc/kubernetes/pki`, restores the snapshot with
`etcdutl` from the node's own etcd image and checks the inventory by UID.
`test/backup/kind.sh` is its end-to-end test on kind.
