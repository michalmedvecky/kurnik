# Quick start (proof of concept)

This page installs the kurnik proof of concept and creates a first cluster.
The PoC runs its management cluster in kind on your workstation; a release
will move it onto Proxmox. Everything here may still change.

To install from scratch, follow [Install kurnik, step by step](install.md),
which has a check after every step; this page is the reference behind it.

## What you need

On Proxmox VE 9.2 or later:

- An API token with `Administrator` on `/`, `user@realm!name` and its
  secret, for `kurnik init` and `kurnik image`. `kurnik init` uses it once
  to make what kurnik needs, including a user `kurnik-<installation
  ID>-platform@pve` with only the rights kurnik's operator needs (decision
  0030) and that user's token, which is what the operator gets; the
  administrator token is not stored. `--platform-token given` gives the
  operator the administrator token instead, and an installation that still
  has tenants made before this change keeps it until they are made again;
  then run `kurnik init` again to switch to the narrow token.
  The narrow token needs `libpve-access-control` 9.2.3 or later on every
  node; the environment's condition `PackagesSupported` says whether your
  nodes have it. kurnik's guard also refuses calls on objects outside what
  the `ProxmoxEnvironment` below allows; it checks names, not every
  parameter, so it is a second line, not the boundary.
- A block of free VMIDs, for example `7000-7999`.
- An SDN zone of type Simple for the tenant networks, for example `kurnik`.
- A storage for disks, for example `shared`: a shared one when kurnik uses
  several nodes, any storage on one node.
- The datacenter firewall on (Datacenter, Firewall, Options, Firewall: Yes).
  kurnik separates tenants with VM firewall rules, and Proxmox applies them
  only while the datacenter firewall is on. Check its input policy first: with
  the firewall on, a `DROP` policy also applies to the Proxmox nodes
  themselves.
- A pool holding node templates, for example `kurnik-images`. A template is
  an Ubuntu 24.04 image built with image-builder's `qemu` cloud-image target,
  with `qemu-guest-agent`, **without a network device**, tagged
  `kurnik-node-image` and `kube-v<Kubernetes version>`, with its VM firewall
  on and inbound traffic dropped. `kurnik image import` (below) makes such a
  template.

On the workstation: Docker, `kind`, `kubectl`, `clusterctl` v1.15, Go 1.26.12
or later (to build from source), and a route to the tenant networks (the SDN zone's subnets) through a
Proxmox node.

## Get kurnik

Download the CLI of a release as
[the install page, step 4](install.md#4-get-kurnik) shows; it brings its own
images. To run a version that is not released, build the CLI, the operator
image, the web console image and the patched Proxmox provider image from
source:

```shell
git clone https://github.com/michalmedvecky/kurnik ~/src/kurnik && cd ~/src/kurnik
go build -o ~/.local/bin/kurnik ./cmd/kurnik
make docker-build IMG=kurnik-operator:dev
docker build -t kurnik-console:dev console/
```

kurnik carries three patches against the Proxmox provider (CAPMOX), listed in
[PATCHES.md](../PATCHES.md): without the first, clusters on Proxmox VE 9.2.31
and later can get the same VMID; the second turns the firewall on for node
network devices, which tenant isolation needs; the third keeps new nodes from
being replaced when the Proxmox node is busy. Build that image from the release
with the patches applied:

```shell
git clone --branch v0.9.2 https://github.com/ionos-cloud/cluster-api-provider-proxmox ~/src/capmox
git -C ~/src/capmox apply ~/src/kurnik/patches/capmox-v0.9.2/*.patch
docker build -t capmox:v0.9.2-kurnik.4 ~/src/capmox
```

## Node templates

kurnik clones nodes from a template per Kubernetes version. Build the image
with [image-builder](https://github.com/kubernetes-sigs/image-builder)'s
`qemu` cloud-image target on a machine with KVM
([decision 0020](../dev-docs/decisions/0020-node-images-from-cloud-image.md)),
adding `qemu-guest-agent`; without the agent the provider waits forever:

```shell
git clone https://github.com/kubernetes-sigs/image-builder ~/src/image-builder
cd ~/src/image-builder/images/capi
export PACKER_FLAGS="--var kubernetes_semver=v1.36.7 --var kubernetes_series=v1.36 \
  --var kubernetes_deb_version=1.36.7-1.1 --var kubernetes_rpm_version=1.36.7 \
  --var accelerator=kvm --var disk_size=20480 --var extra_debs=qemu-guest-agent \
  --var output_directory=$HOME/images/kube-v1.36.7"
make build-qemu-ubuntu-2404-cloudimg
```

The image is `~/images/kube-v1.36.7/ubuntu-2404-kube-v1.36.7`. `kurnik image
import` turns it into the template, with the same environment file and token
that `kurnik init` takes (see [Install](#install)). It needs a storage on the
Proxmox node with the content type Import (Datacenter, Storage, Content) to
upload to, and a free VMID outside the `vmidRange` you give kurnik (clusters
get VMIDs from that range):

```shell
kurnik image import --environment environment.yaml --token-file token \
  --file ~/images/kube-v1.36.7/ubuntu-2404-kube-v1.36.7 --kubernetes-version v1.36.7 \
  --vmid 7001 --import-storage local
```

It compresses the image (with `qemu-img`, when installed), uploads it,
creates the template `kurnik-ubuntu-2404-kube-v1.36.7` in the environment's
template pool on its first storage, tags it `kurnik-node-image` and
`kube-v1.36.7`, turns its VM firewall on with inbound traffic dropped (clones
inherit that, so a node is closed until kurnik puts it behind its tenant's
rules), and deletes the upload. It refuses a VMID in use or inside
`vmidRange`, and a second template for the same version: delete the old one
first. If it stops after creating the VM, it says so; delete that VM in
Proxmox and run it again.

The token needs, besides what `kurnik init` needs: Datastore.AllocateTemplate
on the import storage (to upload), Datastore.AllocateSpace on the first
storage (for the disk), VM.Allocate and VM.Config.Options on
`/pool/<templatePool>` (to create and tag the VM; tags may need more,
depending on the datacenter's tag settings), and Pool.Allocate on `/` when the
template pool does not exist yet.

## Install

Describe the Proxmox cluster in a file, here `environment.yaml`
(documentation addresses; use yours):

```yaml
apiVersion: kurnik.run/v1alpha1
kind: ProxmoxEnvironment
metadata:
  name: lab
spec:
  endpoint:
    urls: [https://pve1.example.com:8006]
    caBundle: |                     # /etc/pve/pve-root-ca.pem of a node
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
  nodes: [pve1]
  templatePool: kurnik-images
  storage: [shared]
  network:
    zone: kurnik
    dnsServers: [192.0.2.53]
  vmidRange: { start: 7100, end: 7999 }
```

`caBundle` is the CA that kurnik and every controller that talks to Proxmox
check the API's certificate against. To add it to an installation that has
`insecureSkipVerify: true`, replace that line in the file and run `kurnik
init` again with the same options; the clusters' controllers restart with it
within minutes. With `caBundle` set the certificate is always checked, also
when `insecureSkipVerify: true` is still there. `insecureSkipVerify` is for
test systems only.

Keep the VMIDs of templates outside `vmidRange`. Put the token in a file
readable only by you, one line `user@realm!name=secret`, and run:

```shell
kurnik init --environment environment.yaml --token-file token
```

A released `kurnik` installs its own release's images. If you built from
source, add `--operator-image kurnik-operator:dev --capmox-image
capmox:v0.9.2-kurnik.4 --load-images`; the last one copies the two images
from Docker into the management cluster.
When `kurnik init` ends, check:

```shell
kubectl get proxmoxenvironment,clusterclass -A
```

The environment shows `READY True` and the Proxmox version; the classes
`standard-v0.1.0` to `standard-v0.9.0` are ready. Use
the newest for new clusters. A cluster keeps the class release it was
created with until its owner [moves it](class-moves.md): running `kurnik init`
of a newer kurnik adds new releases and never changes a cluster's.
[Old ones nobody uses](class-moves.md#for-the-administrator-remove-old-releases) can be removed.

`kurnik init` creates the kind cluster `kurnik`, installs Cluster API, the
Proxmox provider (without credentials of its own: every cluster uses its
tenant's token), the IPAM and Helm add-on providers and the tenant operator,
stores the token, creates the installation's roles, the groups
`kurnik-<installation ID>-capmox`, `-csi` and `-ccm`, the parent pool
`kurnik-<installation ID>` and the bootstrap storages
`kurnik-<installation ID>-bs-1` to `-bs-16` on Proxmox, creates the
environment and applies the cluster classes. Each tenant gets one bootstrap
storage, a directory under the environment's `bootstrapStorageRoot` where
its nodes' first-boot images go, so 16 tenants fit; `--bootstrap-storages 40`
on a later run adds more, since kurnik's own token may not create storages.
A tenant that finds none free reports `NoBootstrapStorage`. A storage goes
back, emptied, when its tenant is deleted; one that cannot be emptied (a
node is offline) is skipped until it can. Tenants made by an earlier kurnik
keep the storage of their own, `kurnik-<installation ID>-<tenant>-bs`. It
ends when the environment has reached Proxmox. If it cannot reach Proxmox, or
the token may not create those objects, it prints why; running it again is
safe and keeps the installation ID.

To let tenant owners sign in to their clusters with your OpenID Connect
provider, add `--oidc-issuer-url https://idp.example.com --oidc-client-id
kubernetes`. Options: `--oidc-username-claim` (default `email`),
`--oidc-groups-claim` (default `groups`), `--oidc-scopes` (default
`email,groups`: what a sign-in asks for next to `openid`),
`--oidc-max-token-lifetime` (default and most `24h`: clusters refuse a token
that lives longer; `1h` is a good choice when your provider gives such tokens)
and `--oidc-ca-file` when the issuer's certificate is not from a public
authority. Every cluster created
afterwards trusts the provider; clusters created before keep the admin
kubeconfig only. The clusters' API servers must reach the issuer. To add or
change the provider later, run `kurnik init` again with the same options and
the `--oidc-*` ones; it keeps what exists. A later run without `--oidc-*`
options keeps the provider set before (before this was fixed, such a run
removed it: give the `--oidc-*` options again if yours is gone).

All tenants' clusters trust the one provider, so the username and groups
claims must be set by the provider's administrator, never by its users:
whoever is in the group `team-a-admins` there is `cluster-admin` in every
cluster of a tenant owned by `group:team-a-admins`.

### Managed monitoring

`kurnik init` also installs managed monitoring: Grafana Mimir, which stores
each tenant's metrics apart from every other's, an S3 object store for it
(SeaweedFS, in the management cluster, on a 20 GiB volume), and the
monitoring gateway, the only part tenants reach. Tenant clusters send their
metrics to the gateway with a token of their own, which kurnik issues to each
cluster and revokes when the cluster goes.

Tell kurnik the address at which tenant networks reach the management
cluster, so it can give that address to the clusters:

```shell
kurnik init ... --monitoring-address 192.0.2.10
```

The gateway listens on port 30443 of the management cluster's nodes; with
kind, `kurnik init` publishes that port on this machine when it creates the
kind cluster, so the address is this machine's. Running `kurnik init` again
without the `--monitoring-*` options keeps the address and object store set
before. Allow tenant networks to
reach that address and port; they need nothing else of the management
cluster. A kind cluster created by an earlier kurnik does not publish the
port: delete it with `kurnik uninstall` and run `kurnik init` again, or give
an address and port where you forward it yourself (`192.0.2.10:443`).
Without `--monitoring-address` everything is installed, but clusters get no
managed monitoring until you run `kurnik init` (or `kurnik monitoring`) again
with it.

- **Your own object store.** If you run S3 already (Ceph RGW, a storage
  appliance), give it instead of the bundled one: `--monitoring-s3-endpoint
  s3.example.com --monitoring-s3-bucket kurnik
  --monitoring-s3-credentials-file s3-key` (one line `access-key:secret-key`,
  a key for that bucket only), `--monitoring-s3-region` if the store needs
  one, `--monitoring-s3-ca-file site-ca.pem` if a CA of your own signed its
  certificate and `--monitoring-s3-insecure` for plain HTTP. Give the whole
  set on each run that names the store. With a CA file, kurnik trusts only
  the CAs in it for the store. `kurnik init` lists,
  writes and deletes a test object in the bucket first and stops if it
  cannot. Moving from the bundled store to your own stops the bundled one
  and starts Mimir on the empty bucket; the metrics so far stay on the
  bundled store's volume (`kubectl -n kurnik-monitoring delete pvc
  seaweedfs-data` deletes them).
- **Size.** `--monitoring-series 400000` sizes Mimir for that many active
  series of all tenants together (200,000 by default: Mimir then requests
  1.7 GiB of memory), and `--monitoring-storage-size 50Gi` the bundled
  store. What a tenant may keep is its metrics quota (see the tenant
  below). [Sizing managed monitoring](monitoring-sizing.md) says how to
  choose both.
- **Alerts.** Tenants send theirs to webhooks on the internet, and by e-mail
  once you name a mail server: [Alerts](alerts.md#for-the-administrator).
- **Without it.** `--monitoring=false` installs no monitoring;
  `kurnik monitoring` installs it later, with the same `--monitoring-*`
  options.
- **Removing it.** To take managed monitoring out of an installation by
  hand, delete the API it adds to the management cluster first,
  `kubectl delete apiservice v1alpha1.monitoring.kurnik.run`, then the
  namespace `kurnik-monitoring`. In the other order the API server keeps
  asking the missing API, and deleting namespaces in the management
  cluster waits for it.

## A tenant and a cluster

A tenant is a team with its own Proxmox pool, tokens, VMIDs, network and
quota:

```yaml
apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata:
  name: team-a
spec:
  environmentName: lab
  quota: { vcpus: 24, memoryGiB: 48, diskGiB: 400, clusters: 2 }
  network:
    subnets:
    - cidr: 198.51.100.0/24
      gateway: 198.51.100.1
      addresses: [198.51.100.20-198.51.100.99]
      loadBalancerAddresses: [198.51.100.200-198.51.100.219]
    snat: true
  storage: [shared]
  owners: [group:team-a-admins]
```

The quota also has a metrics part for managed monitoring, which defaults to
`metrics: { activeSeries: 100000, samplesPerSecond: 20000, retentionDays: 30 }`.
Writes beyond the active series or the rate are refused; `activeSeries: 0`
gives the tenant no managed monitoring. `etcdBackups: { storageGiB: 10 }` is
what the [backups of its clusters](cluster-backup.md) may take.

Instead of a network of its own, a tenant can use a vnet or bridge that the
Proxmox administrator prepared: `network.existingVnet: <zone>/<vnet>`. With
the narrow platform token, the administrator first grants the platform user
`PVESDNAdmin` on it (Datacenter, Permissions, Add, User Permission, path
`/sdn/zones/<zone>/<vnet>`, user `kurnik-<installation>-platform@pve`);
without that grant the tenant stays not Ready with an error naming the path.
`kurnik init` leaves such grants alone. The tenant shares that network with
whoever else uses it.

`kubectl apply -f tenant.yaml`, then wait for `kubectl get tenant team-a` to
show `Ready`. The tenant's namespace is `tenant-team-a`; its Proxmox pool is
`kurnik-<installation>/team-a`, under the installation's parent pool
`kurnik-<installation>`, where `<installation>` is a short ID that
`kurnik init` chose, so two installations on one Proxmox do not collide. A
tenant made by an earlier kurnik keeps its pool `kurnik-<installation>-team-a`:
moving it would replace every node of its clusters. A
storage counts only while the environment lists it too. Taking a storage
out of `storage` (or out of the environment) takes the tenant's right to
allocate on it away, and its volumes there can no longer be attached: move
or delete them first. After adding a storage to the environment, run
`kurnik init` again with the same options: it creates the storage's group
`kurnik-<installation>-storage-<storage>` and grants it the right to
allocate there, which kurnik's own token cannot do. Until then, a tenant
given that storage reports which grant is missing, and its tokens are
neither created nor replaced. Run `kurnik init` again the same way after
upgrading kurnik from a version without these groups.

The tenant's three Proxmox tokens (for CAPMOX, the CSI controller and the
cloud controller) are replaced before they are `tokenMaxAgeDays` old (90
when not set; the operator starts at nine tenths of it). The new token gets
the next name (`csi-2`, `csi-3`, ...); the old one is removed once every
cluster's controller runs with the new one, at least 15 minutes after the
switch. `status.proxmox.tokens` shows each token and its age, and the
condition `TokensRotated` says what a rotation waits for, or that a token
went past its age because a controller did not move to the new one.

A cluster:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: tenant-team-a
spec:
  topology:
    classRef: { name: standard-v0.9.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 2 }
```

kurnik checks the cluster against the tenant's quota, gives it an API address
and load balancer addresses, and starts it. Watch it come up, in about ten
minutes, with `clusterctl describe cluster web -n tenant-team-a`. If it does
not fit, the cluster stays paused and says why: `clusterctl describe` shows
the reason and message on the cluster's row (its `Available` condition is
`False`, for example with reason `OverQuota`), `kubectl describe cluster`
lists a Warning event with the same reason, and the annotation keeps it:

```shell
kubectl -n tenant-team-a get cluster web -o jsonpath='{.metadata.annotations.kurnik\.run/refused}'
```

Once the cluster fits, kurnik removes that condition and starts the cluster;
from then on Cluster API sets `Available`.

Each cluster runs metrics-server, so `kubectl top` and the horizontal pod
autoscaler work. From class release `standard-v0.2.0` on, kubelets serve certificates signed
by the cluster's CA, which a controller in the cluster approves for its own
nodes; if
`kubectl logs` or `kubectl top` fail on a new node, look for a pending
request with `kubectl get csr`. Each cluster sends its metrics (nodes, kubelets, containers, the API server
and its objects) to the tenant's managed monitoring, through a Prometheus
agent in the namespace `kurnik-monitoring` of the cluster. kurnik issues the
cluster a token of its own for that, in the Secret
`kurnik-monitoring/kurnik-monitoring`, once the monitoring is installed with
an address and the tenant's metrics quota is not 0. Two class variables
change it:

```yaml
    variables:
    - { name: managedMonitoring, value: false }   # send nothing; the token is withdrawn
    - name: metricsRemoteWrite                     # also send to an endpoint of your own
      value: { url: "https://metrics.example.com/api/v1/push" }
```

Your own endpoint must accept Prometheus remote write without credentials
and be reachable from the tenant's network. kurnik also keeps default alerts
for every cluster of the tenant (a node not Ready, a disk or volume nearly
full, a container restarting, a target down, a cluster refused, a node
pool at its maximum, machines that do not come up, a Proxmox controller
down) and for the tenant's quota (90% reserved) in the tenant's rule
namespace `kurnik-platform`, which the tenant can read but not change. The
[web console](#web-console) shows the alerts that fire, on the pages of the
tenant and of the cluster, and the cluster's processors, memory and fullest
volumes over the last day; kurnik does not send alerts anywhere yet. A withdrawn token's Secret stays
in the cluster but no longer works.

The tenant's owners read its metrics with their own Kubernetes credentials,
through the management cluster's API, for example:

```shell
kubectl get --raw '/apis/monitoring.kurnik.run/v1alpha1/tenants/team-a/prometheus/api/v1/query?query=up'
```

The platform's administrator gets into the cluster with a certificate that
ends by itself, after an hour or after `--lifetime` (at most `24h`):

```shell
kurnik kubeconfig web --tenant team-a --admin --output web-admin.kubeconfig
KUBECONFIG=web-admin.kubeconfig kubectl get nodes
```

It cannot be withdrawn before it ends, so ask for no more time than you need.
Its user name is `kurnik:admin:` and your name in the management cluster. The
Secret `web-kubeconfig` holds Cluster API's own kubeconfig, valid for a year:
do not copy it out.

With an identity provider (`--oidc-*` options of `kurnik init`), the tenant's
owners are `cluster-admin` in the cluster under their provider names with the
prefix `oidc:`: the owner `group:team-a-admins` is the group
`oidc:team-a-admins`. Write them a kubeconfig and hand it over; an owner who
can reach the management cluster runs the same command, or downloads the file
in the console:

```shell
kurnik kubeconfig web --tenant team-a --output web.kubeconfig
```

The file holds no secret. It needs the kubectl plugin
[oidc-login](https://github.com/int128/kubelogin) (`kubectl krew install
oidc-login`), which opens the browser for the sign-in:

```shell
KUBECONFIG=web.kubeconfig kubectl get nodes
```

- **At the provider**, the client must be public (no secret) and allow the
  redirect addresses `http://localhost:8000` and `http://localhost:18000`. The
  plugin uses PKCE when the provider says it supports it; if yours needs it
  without saying so, add `--oidc-pkce-method=S256` to `args`. For a client
  with a secret, each person adds `--oidc-client-secret=...` to `args` in
  their own copy of the file.
- **How long it lasts** is the provider's setting: an ID token works until it
  expires, also after the person has left the group. Set it to an hour or
  less there. Clusters of class `standard-v0.7.0`, `hosted-v0.3.0` and newer
  refuse a token that lives longer than `--oidc-max-token-lifetime`. With
  `--check`, the command signs you in and compares the two. When it ends, the plugin opens the browser again; with
  `offline_access` in `--oidc-scopes`, where the provider gives refresh tokens
  for it, it gets a new one without asking. The plugin keeps tokens in
  `~/.kube/cache/oidc-login`; `kubectl oidc-login clean` removes them.
- **A provider the owner chose** (`oidc` in the cluster's own variables) is
  refused, because the sign-in would go there. `--own-provider` accepts it,
  and `--scopes` says what to ask it for.
- **Without kurnik**, everything the file needs is in the ConfigMap
  `web-access`, which owners can read: `server`, `ca.crt`, `oidcIssuerURL`,
  `oidcClientID`, `oidcCA` and `oidcScopes`.

The cluster comes with Cilium, a `LoadBalancer` implementation on the
tenant's addresses and the default StorageClass `kurnik-default` on the
tenant's storage. A `LoadBalancer` service gets its address at once and
answers a few seconds later, once a node announces it; the address does not
answer ping.

A cluster's volumes are named after its controller VMID,
`vm-<controller VMID>-pvc-<id>` (the annotation `kurnik.run/controller-vmid` on
the Cluster). On that VMID kurnik keeps a stopped VM without disks or network,
`kurnik-<installation ID>-<tenant>-<cluster>-volumes`, tagged
`kurnik-volumes`, in the pool `kurnik-<installation ID>/volume_owners`, on
which no tenant token has a grant. It owns the cluster's volumes on Proxmox,
counts against no quota, and goes with the cluster, together with its volumes
on the tenant's storages. Do not start or delete it; if it is deleted by hand,
kurnik makes it again within ten minutes. If that VMID holds a VM kurnik
did not make, kurnik runs no CSI controller for the cluster and says so in
the event `PlaceholderBlocked` on the Cluster. The same goes for a new
cluster whose VMID already owns volumes, which may hold another cluster's
data: find out whose they are before you delete anything. A cluster that
had a CSI controller before keeps its volumes and gets its placeholder. kurnik's volume guard sits in front of
the CSI controller and lets a cluster use only those volumes and its tenant's storages. A
hand-written PersistentVolume that names another volume is refused when a pod
tries to attach it, with `PermissionDenied` in the VolumeAttachment, and a
StorageClass with another `storage` provisions nothing:

```shell
KUBECONFIG=web-admin.kubeconfig kubectl get volumeattachment \
  -o custom-columns=PV:.spec.source.persistentVolumeName,ERROR:.status.attachError.message
```

Volumes count against the tenant's quota `diskGiB`, together with what its
clusters reserve for their nodes. A claim, an expansion or a restore that
does not fit is refused with `ResourceExhausted`; the claim's events say how
much is left:

```shell
KUBECONFIG=web-admin.kubeconfig kubectl describe pvc <claim>
```

To count volumes on a storage that is local to each node, kurnik reads it on
every node; while one of the environment's nodes cannot be read, new and
growing volumes of the tenant wait (`Unavailable`).

A deleted claim's volume is deleted by kurnik within about a minute, if the
StorageClass's reclaim policy is `Delete` (the default). The CSI controller
cannot delete volumes itself; it asks kurnik, which checks that the volume
is the tenant's and that no VM uses it. If kurnik refuses, the
PersistentVolume stays `Released` and its events say why; an admin finds the
request, with the reason in its annotation `kurnik.run/refused`, with

```shell
kubectl -n tenant-<tenant> get configmap -l kurnik.run/volume-delete -o yaml
```

kurnik checks a refused request again every 10 minutes. Once the cause is
removed the volume is deleted. To keep the volume instead, set the
PersistentVolume's `persistentVolumeReclaimPolicy` to `Retain` in the
workload cluster, then delete the request.

### Delete a cluster

```shell
kubectl -n tenant-<tenant> delete cluster <cluster>
```

This deletes the cluster's VMs and its volumes, except those whose
PersistentVolume has the reclaim policy `Retain`. These stay as
[retained volumes](#retained-volumes) and keep counting against the quota, so
kurnik first refuses with `[RetainedVolumes]` and names them. It refuses with
`[VolumesUnknown]` when the cluster's API does not answer, because then all
volumes of the cluster would stay. Agree, and delete the cluster again:

```shell
kubectl -n tenant-<tenant> annotate cluster <cluster> \
  kurnik.run/allow-delete-with-retained-volumes=true
```

To delete a volume with the cluster, set its PersistentVolume's
`persistentVolumeReclaimPolicy` to `Delete` before you delete the cluster.

In the web console, **Delete cluster** names the volumes and asks for the same
agreement. If the deletion then fails, it removes the annotation again, and
says so when it cannot.

kurnik looks at the PersistentVolumes of the cluster. Volumes that only a
StatefulSet or a claim keeps are deleted: their policy is `Delete`. A disk
whose PersistentVolume is gone stays, because nothing says that it may go.

While the cluster goes away, kurnik asks it once more for the reclaim policies
of its volumes. The event `VolumePoliciesRead` says that it answered, and
`VolumePoliciesUnknown` that it did not. A cluster whose API is broken
therefore takes longer to delete: usually up to five minutes, at most 15.
Without an answer kurnik deletes none of the volumes.

Once the VMs are gone, the cluster stays until kurnik has deleted its
volumes: the events `VolumesDeleted` and `VolumesRetained` list them, and `VolumeCleanupFailed`
says why it cannot yet
(`kubectl -n tenant-<tenant> events --for cluster/<cluster>`). kurnik retries
by itself. `VolumesNotDeleted` says that kurnik left the volumes alone,
because a VM that is not its own has the number they are named after: an
administrator looks at that VM and the volumes on Proxmox.

Delete the `Cluster` itself, not one of its parts: deleting a
`ProxmoxCluster`, control plane, `Machine` or other object of a running
cluster is refused with `[PartOfCluster]`, because it would leave the cluster
half deleted. To
replace a broken node on purpose, an admin annotates its `Machine` and then
deletes it; Cluster API creates a new one:

```shell
kubectl -n tenant-<tenant> annotate machine <machine> kurnik.run/allow-part-delete=true
kubectl -n tenant-<tenant> delete machine <machine>
```

Deleting the tenant deletes
its Proxmox pool, user, tokens and network; it waits until the tenant has no
cluster and no [retained volume](#retained-volumes). With managed monitoring it also deletes the tenant's metrics, rules
and alerting configuration in Mimir, and waits until Mimir has done so (the
event `MonitoringDataNotDeleted` on the tenant says why it waits; the stored
metrics themselves go within the next compaction). If Mimir is gone for
good, remove that finalizer, `kurnik.run/monitoring-data`, by hand to let the
tenant go without it: find its index with `kubectl get tenant <tenant> -o
jsonpath='{.metadata.finalizers}'` (counting from 0), then

```shell
kubectl patch tenant <tenant> --type=json -p '[
  {"op":"test","path":"/metadata/finalizers/<index>","value":"kurnik.run/monitoring-data"},
  {"op":"remove","path":"/metadata/finalizers/<index>"}]'
```

### Retained volumes

A volume that outlived its cluster is a `RetainedVolume` in the tenant's
namespace, named like its disk on Proxmox:

```shell
kubectl -n tenant-<tenant> get retainedvolumes
```

The list shows the cluster it is from, the claim that used it, when kurnik
knows it, and its size. It counts against the tenant's quota. All retained
volumes of one deleted cluster together take one of the ten controller VMIDs of
the tenant, so with many of them a new cluster is refused with
`NoControllerVMID`.

**Deleting a `RetainedVolume` deletes the disk with its data:**

```shell
kubectl -n tenant-<tenant> delete retainedvolume <name>
```

`kubectl describe retainedvolume <name>` says why a deletion waits. A tenant is
not deleted while it has retained volumes.

The web console lists them on the tenant's page, where you can also give one to
a cluster, take it back and delete it.

**To use one in another cluster of the tenant,** write the cluster's name into
the object:

```shell
kubectl -n tenant-<tenant> patch retainedvolume <name> --type merge \
  -p '{"spec":{"clusterName":"<cluster>"}}'
kubectl -n tenant-<tenant> wait retainedvolume <name> --timeout=5m \
  --for=jsonpath='{.status.clusterName}'=<cluster>
```

kurnik makes a PersistentVolume in that cluster, reserved for a claim with the
namespace and name of the old one. So the same `StatefulSet` or claim applied
there finds its data. For another claim, edit the PersistentVolume's
`claimRef`. When kurnik does not know the old claim, the PersistentVolume has no
`claimRef` and no storage class: a claim gets it by its name (`volumeName`, and
`storageClassName: ""`).

- The condition `Ready` says what the volume waits for
  (`kubectl describe retainedvolume <name>`).
- To take the volume back, empty `clusterName`, or name another cluster. No node
  gets it from then on. Delete the pods that still use it; the volume
  leaves the cluster at the earliest after four minutes. The PersistentVolume
  stays behind there; delete it when you do not need it.
- The PersistentVolume has the reclaim policy `Retain`. With `Delete` instead,
  deleting the claim or the cluster deletes the disk, and the `RetainedVolume`
  with it. With `Retain`, the volume outlives this cluster too.
- If the PersistentVolume is lost while the cluster has the volume, for example
  after a restore of the cluster's etcd, empty `clusterName` and set it again.
- A claim that names a `VolumeAttributesClass` does not bind to the
  PersistentVolume; leave that out of the claim.
- A new cluster with the name of a deleted one does not get the volume by
  itself. Empty `clusterName` and set it again.
- A volume on a storage of one Proxmox node works only on nodes of the cluster
  that run there; pods wait otherwise.
- Of an encrypted volume kurnik remembers the name of the Secret, not the
  passphrase. Make the Secret in the new cluster yourself.
- Snapshots and clones of such a volume are refused; copy it through a pod.

**For the platform administrator.** On Proxmox, a stopped placeholder VM keeps
owning the disks; its notes name the tenant and the cluster. Leave it there:
kurnik deletes it with the last disk. A disk without a `RetainedVolume`, for
example after a restore of the management cluster from an older backup, gets one
again within about 15 minutes if the notes name this very tenant. What kurnik
cannot assign, it reports in the `Tenant`'s condition `VolumesAccounted`, and
does not touch.

When you remove a storage from a tenant or an environment, kurnik keeps looking
for the tenant's volumes there and counts them against its quota, until the
storage holds none. If a storage is lost for good, say so, or clusters and
tenants with volumes there cannot be deleted:

```shell
kubectl annotate tenant <tenant> kurnik.run/lost-storages=<storage>,<storage>
```

kurnik then drops the `RetainedVolume`s on it. The VMIDs of clusters that may
have had volumes there are not used again, should the storage come back: their
placeholder VMs stay, with the tag `kurnik-lost-volumes`. Delete such a VM on
Proxmox when you are sure that no volume of it is left.

### One client ID per tenant

Without more, all clusters of the installation expect tokens for the client ID
of `kurnik init`. Where tenants do not trust each other, register a client for
each tenant at the provider and name it in the Tenant; its tokens are then
good in the tenant's own clusters only:

```yaml
spec:
  oidcClientID: kubernetes-team-a
```

New clusters get it. A running one gets the present client ID when it
[moves to a newer class](class-moves.md), and the limit if it has none yet.
Otherwise an administrator changes the variable `oidc` of the cluster, for
example to a new `maxTokenLifetimeMinutes`; on class `standard` that replaces the
control-plane nodes. After a new client ID, write the owners a new
kubeconfig. If `kurnik init` names another provider, running clusters keep the
one they have. Owners cannot change the client ID or the limit while the
cluster uses the platform's provider (`[IdentityProvider]`); they may use a
provider of their own instead.

## Tenant isolation

Each tenant has its own network, and tenants do not reach each other's nodes,
API servers or load balancer addresses. kurnik keeps, on every node VM of
a tenant, in the VM's own firewall (VM, Firewall):

- ipsets `kurnik-<installation ID>-own` with the tenant's subnets,
  `kurnik-<installation ID>-tenants` with every tenant's subnet, and
  `kurnik-<installation ID>-proxmox` with every address of the Proxmox
  hosts: each node's cluster address and configured interface addresses,
  every SDN subnet gateway, all IPv6 link-local addresses (`fe80::/10`),
  and the addresses the API endpoints resolve to in the management cluster;
- rules that accept traffic from the tenant's own subnet, drop traffic from
  every other tenant subnet, and drop everything the VM sends to the
  Proxmox hosts, except what the environment's `hostAccess` allows (see
  below);
- the VM firewall on. Anything else, such as the management cluster or
  users of a load balancer address, gets through.

A new tenant's subnets are added to every node VM of the installation, and
the tenant becomes Ready only once all of them drop its subnets: until then
its condition `NetworkReady` is False with reason `FirewallPending` and
names VMs still to be written. A VM whose firewall kurnik cannot write (its
node is offline, say) says why in a `FirewallFailed` event. Tenants made by an earlier kurnik also have datacenter ipsets and a
security group from before; their VMs no longer use them, and they go when
the tenant is deleted. If kurnik's token may no longer change the datacenter
firewall by then, they stay and the operator log names them: remove them
under Datacenter, Firewall.

Nothing is allowed to the hosts by default. If tenant VMs need a service
there, for example DNS when a host is the tenant's DNS server, allow it in
the environment, and the operator rewrites the rules of every node VM:

```yaml
spec:
  hostAccess:
  - protocol: udp        # tcp, udp, icmp (IPv4) or icmpv6
    ports: [53]          # up to 15; leave out for every port; icmp has none
  - protocol: tcp
    ports: [53]
```

Removing an entry closes it again the same way. Only who may edit the
`ProxmoxEnvironment` can change it; tenant owners cannot. A tenant whose DNS
servers are Proxmox hosts reports `DNSReachable=False` until UDP port 53 is
allowed. The API endpoint's addresses are closed on every port too, so an
endpoint URL that names a shared load balancer closes everything on it.

kurnik rereads the hosts' addresses at least every 10 minutes. It sees only
addresses that Proxmox lists: an address a host gets at runtime (DHCP,
SLAAC, a `post-up` command, a routing daemon's loopback), or a load balancer
in front of the API that no endpoint URL names, is not covered. Close those
on the hosts or in the network.

The rules look at source addresses, so each node VM also has Proxmox's IP
filter on: it may send only from its tenant's subnet (the VM ipset
`ipfilter-net0`). That works because Cilium runs in tunnel mode (VXLAN), where
every packet a node sends carries the node's own address.

A cluster can route pod traffic natively instead, with the class variable
`nativeRouting: true`. Its pods then send from pod addresses, which are the
same in every tenant, so its nodes get no IP filter and could send packets
with a forged source address to other tenants' nodes. kurnik refuses it with
`[NativeRoutingNotAllowed]` unless an admin allows it for the tenant:

```shell
kubectl annotate tenant team-a kurnik.run/allow-native-routing=true
```

Switching a running cluster between the modes interrupts pod traffic between
its nodes for a minute or two, while Cilium restarts.

The tenant's condition `Isolated` says whether this is in force; it is False
while the datacenter firewall is off, and before the environment has checked
it (reason `FirewallUnknown`; see the environment's condition `FirewallOn`).
It is also False, with reason `FirewallChanged`, for 30 minutes after kurnik
had to put back a node's firewall that was changed on Proxmox outside kurnik.
kurnik checks every node's firewall once a minute. The tenant's own Proxmox
tokens cannot make such a change; a person with Proxmox rights or the
platform token can, so if nobody on the platform did, treat the platform
token as leaked and replace it with `kurnik init --new-platform-token` (with
the same options as the first run). The event
`FirewallChanged` on the node's ProxmoxMachine names what was put back:

```shell
kubectl -n tenant-team-a get events --field-selector reason=FirewallChanged
```

kurnik remembers what it wrote only while it runs: a change made while the
operator was restarting is put back without this warning.

A node starts closed (its template's firewall drops inbound traffic) and opens
when kurnik has written its rules, a few seconds after the clone. kurnik also
writes the node's network device, on the tenant's network with the firewall
flag on: the Proxmox provider's token may not, because the same privilege
would let it switch off the node's firewall. Until kurnik has written it, the
provider's first attempt to configure a new node fails with
`Permission check failed (/vms/<id>, VM.Config.Network)` and is retried; this
is expected. The event `FirewallWritten` on the node's ProxmoxMachine records
it; `FirewallFailed` says why not, for instance a device on a bridge that is
not the tenant's:

```shell
kubectl -n tenant-team-a get events --field-selector reason=FirewallFailed
```

kurnik checks each node's own firewall every minute and puts back what was
changed. A template imported before kurnik closed templates is open: its
clones accept traffic until kurnik writes their rules. Re-import it, or turn
its firewall on with inbound policy DROP (VM, Firewall, Options).

Only kurnik grants access to a tenant's pool, VMs and bootstrap storage.
Proxmox lets the tenant's own provider token add a grant on its VMs for
anyone, so kurnik checks these every minute and removes any grant it did not
make, with the event `ForeignGrantRemoved` on the Tenant. If nobody on the
platform made it, treat the tenant's provider token as leaked: delete the
Secret `proxmox-capmox` in the tenant's namespace and kurnik makes a new one.
Grants you need for your own tools go on other paths, not on a tenant's.

```shell
kubectl get events -A --field-selector reason=ForeignGrantRemoved
```

## Quota

A cluster reserves quota for its largest size: the control plane and every
node pool at its replicas or its autoscaler maximum, whichever is larger
(a pool without `replicas` at the nodes it has, when they are more),
plus one extra machine of each for upgrades (or a pool's own `maxSurge`, when
it is larger). See what a tenant has reserved:

```shell
kubectl get tenant team-a
kubectl get tenant team-a -o jsonpath='{.status.usage.reserved}'
```

`status.clusters` lists each cluster, what it reserves and why it waits, if
it does. `status.usage.measured` is what really exists on Proxmox for the
tenant (vCPUs and memory of its VMs, size of its volumes), read about every ten
minutes; it is lower than the reservation while clusters are below their
maximum. A platform administrator sees each Proxmox node's capacity and what
kurnik's VMs take of it in `kubectl get proxmoxenvironment -o yaml`, under
`status.nodeResources`. Tenant owners can read their own tenant, and the cluster classes in
`kurnik-system`.

- **Creating** a cluster that does not fit is accepted: the cluster waits,
  paused, until the quota allows it, and starts on its own then. `kubectl`
  prints warnings that say what it reserves and whether it will wait. Up
  to twice the tenant's `quota.clusters` may wait, or 10 if that is more;
  another new cluster is then refused with `[TooManyWaiting]`, also a small
  one that would fit.
- **Growing** a running cluster (more replicas, a larger autoscaler maximum,
  larger nodes) is refused at once when it does not fit, with what is left.
- **Shrinking** is always allowed. The quota comes back once the smaller
  cluster has replaced its machines.
- **Replacing a pool** by another, or its machines by others of a different
  size, needs quota for both for a while: old machines run on until the new
  ones have taken over. With too little left, remove or shrink the old pool
  first, wait until its machines are gone, then add the new one. The same
  holds for growing back right after a shrink.
- **`[ChangePending]`** refuses growth of a cluster with a pool that leaves
  its replicas to the autoscaler, while Cluster API has not handled the
  cluster's last change. Apply it again in a few seconds.
- **Worker pools** are changed only through their `Cluster`. A
  `MachineDeployment` without the topology's labels, any `MachinePool`, and
  more replicas in a pool (all its `MachineDeployment`s together) than the
  pool's replicas or autoscaler maximum in its `Cluster` are refused, also
  for a platform administrator; the autoscaler scales freely up to that
  maximum.
- Two clusters that grow at the same moment can each fit alone and together
  pass the quota. kurnik then sets the tenant's condition `WithinQuota` to
  `False` and refuses every further growth until the tenant is within its
  quota again, by shrinking or deleting a cluster or by a larger quota.

## Classes and Kubernetes versions

Each class says which Kubernetes versions it offers, recommended first:

```shell
kubectl get clusterclasses -n kurnik-system -o \
  custom-columns='NAME:.metadata.name,FAMILY:.metadata.labels.kurnik\.run/class-family,VERSIONS:.metadata.annotations.kurnik\.run/kubernetes-versions'
```

A cluster on a version its class does not offer is refused with
`[UnsupportedVersion]` when it is created or upgraded. A cluster on a
version its class no longer offers can still be scaled; moving it to
another version needs an offered version. A running cluster keeps its
class until its owner [moves it to a newer release](class-moves.md);
`standard-v0.5.0` and newer take running clusters. Any other change of the
class, such as to an older release, between `standard-*` and `hosted-*`, or of a
`hosted-*` cluster at all, is refused with `[ClassChange]`.
Each version needs its node image on Proxmox: this guide builds v1.36.7.
[Upgrade a cluster](upgrade-kubernetes.md) says how to move to a newer one.

## Web console

The web console shows tenants, their quota and clusters, the alerts that fire
and the load of each cluster over the last day. It creates, upgrades
and deletes clusters, moves them to a newer class, changes their backup
schedule and restores them from their backups, and lets administrators change
quotas. It is [Headlamp](https://headlamp.dev) with the kurnik plugin, and it
acts with the rights of the kubeconfig you give it: the console never shows or
does more than `kubectl` with the same context. Start it on this machine:

```shell
kurnik console
```

(If you built from source, add `--image kurnik-console:dev`.) It runs the image in a Docker container named `kurnik-console`, signed in
with the current context of your kubeconfig (after `kurnik init`, the
management cluster's `kind-kurnik`), and prints the console's address,
`http://127.0.0.1:4466/<random path>/`. Open it, the slash at the end
included, then open the cluster and choose **kurnik** in the sidebar.

- **Several identities.** Repeat `--context` to show several contexts as
  separate clusters, for example the administrator's and a tenant owner's:
  `kurnik console --context kind-kurnik --context team-a-owner`. `--kubeconfig` names another kubeconfig file.
  A context must sign in with a token or a client certificate: contexts
  that run a credential plugin (`exec`, such as `kubelogin`) are refused,
  because the container cannot run it.
- **The address is the key.** The console listens on 127.0.0.1 only (port
  `--port`) and answers only below the random path, so other users of this
  machine cannot use it. Whoever has the whole address acts as your
  kubeconfig: do not share it. The container's log has it too, so whoever
  may read Docker's logs has the console. Every start makes a new one; run
  `kurnik console` again when you lost it. From another machine, forward the
  port over SSH: `ssh -L 4466:127.0.0.1:4466 <this machine>`, then open the same
  address there.
- **After changes.** The console keeps a copy of the chosen contexts in
  `~/.config/kurnik/console/kubeconfig`, readable by you only. After a
  reboot, after the management cluster is installed again, or when your
  credentials change, run `kurnik console` again: it replaces the console
  with a new copy and a new address. Do not start the old container by hand:
  it would answer at its old address.
- **Stop.** `kurnik console --stop` removes the container and the copy.
- **Linux, rootful Docker.** It runs on Linux, like `kurnik init`. The
  container runs as you to read the copy, so rootless Docker and Podman,
  which map your user to another one, cannot read it.

Tenants' owners have no kubeconfig of the management cluster. For them, install
the console there: they open its address and sign in with your OpenID Connect
provider. See [The web console for your tenants](console.md).

## Uninstall

```shell
kurnik uninstall --all --token-file token        # shows what it would delete
kurnik uninstall --all --token-file token --yes
```

It deletes every cluster (their VMs and all their volumes, also those with
reclaim policy `Retain`), then the volumes retained from clusters deleted
before, then every tenant (their
Proxmox pools, users, tokens and networks). With `--all` it then stops the
operator and deletes what the installation itself keeps on Proxmox, every
object named `kurnik-<installation ID>-*`: the platform user and its token,
the roles, the groups, the bootstrap storages, the firewall groups and IP
sets, and the parent pool `kurnik-<installation ID>` with its sub-pools.
Last, it deletes the kind cluster. `--token-file` is the token you gave
`kurnik init`: the operator's own token cannot delete its user or roles.

If a cluster or tenant cannot go, it stops and says which command shows
why; run it again once that is fixed. On Proxmox it deletes nothing while a
pool of the installation still has a member or a bootstrap storage still
holds a volume, and names them: find out whose they are first. It never
touches an object without the installation's prefix.

The node templates and the template pool stay, and so do the bootstrap
storages' directories on the nodes, empty.

Without `--all`, only the clusters, the tenants and the kind cluster go.
The installation's own objects stay, and the platform user's token keeps
working. `--all` works only while the kind cluster exists, so after a plain
uninstall delete them by hand (`kurnik uninstall` prints the installation
ID), in this order:

1. Datacenter, Permissions, Users: `kurnik-<ID>-platform@pve`, at once,
   which also deletes its token.
2. Datacenter, Permissions, Groups: every `kurnik-<ID>-*` group.
3. Datacenter, Storage: the bootstrap storages `kurnik-<ID>-bs-*`.
4. Datacenter, Firewall, Security Group and IPSet: any `kurnik-<ID>-*`
   (a security group's rules first).
5. Datacenter, Permissions, Pools: the empty sub-pools of
   `kurnik-<ID>`, then `kurnik-<ID>` itself.
6. Datacenter, Permissions, Roles: every `kurnik-<ID>-*` role.
