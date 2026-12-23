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

`kurnik cluster restore` takes a tenant cluster back to a snapshot of its etcd
(decision 0039, `docs/cluster-backup.md`). It only sets the two annotations
through `kubectl`, with the caller's rights: the webhook says what is lost and
the operator does the work.

`kurnik kubeconfig` writes a kubeconfig for a tenant cluster (decision 0040):
sign-in at the identity provider with kubelogin, from the ConfigMap
`<cluster>-access`, or with `--admin` a client certificate of at most 24 hours
that it signs itself with the cluster's CA from the Secret `<cluster>-ca`.
`--check` signs in and compares the token's life with the cluster's limit.

`kurnik console` starts the web console (Headlamp with the plugin of
`console/`, image from `console/Dockerfile`) as a local Docker container on
127.0.0.1, signed in with a copy of the chosen kubeconfig contexts. It
refuses contexts that sign in with a credential plugin, which the container
cannot run.

`kurnik setup` is the appliance's install wizard (proposal 0002,
[docs/appliance.md](../../docs/appliance.md)): an HTTPS server that signs the
administrator in with a setup code from the VM console, takes a short-lived
administrator token (kept in memory only; the Proxmox certificate is checked
or pinned before the token is sent), reads nodes, storages, zones and free
VMIDs from Proxmox, writes `environment.yaml` and runs `kurnik init
--token-file -` with the token on standard input. When the token has been
deleted it writes `setup-done` and exits for good. Its state is in
`--state-dir`: `code`, `tls.crt`, `tls.key`, `environment.yaml`,
`install.log`, `setup-done`.
