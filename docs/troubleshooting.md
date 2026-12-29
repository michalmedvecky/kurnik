# Troubleshooting

Known failures when installing and running kurnik, what causes them and
how to fix them. The steps refer to [Install kurnik, step by
step](install.md). Where a fix deletes something, find out whose it is
first.

## Where to look first

| What | Command |
| --- | --- |
| The environment | `kubectl get proxmoxenvironment -o yaml` (conditions, `status.nodeResources`) |
| A tenant | `kubectl describe tenant <tenant>` (conditions, events) |
| A cluster | `clusterctl describe cluster <cluster> -n tenant-<tenant>`; `kubectl -n tenant-<tenant> events --for cluster/<cluster>` |
| Why a cluster waits | `kubectl -n tenant-<tenant> get cluster <cluster> -o jsonpath='{.metadata.annotations.kurnik\.run/refused}'` |
| The operator | `kubectl -n kurnik-system logs deploy/kurnik-controller-manager --tail=200` |
| A machine | `kubectl -n tenant-<tenant> describe machine <machine>`; the VM's console in Proxmox |
| Warnings everywhere | `kubectl get events -A --field-selector type=Warning --sort-by=.lastTimestamp` |

Every refusal by kurnik's webhooks starts with a reason in brackets, such
as `[OverQuota]` or `[UnsupportedVersion]`, followed by what to do.

## Installing

### `kurnik` lacks an option this page uses

`kurnik uninstall` has no `--all`, or `kurnik console` is an unknown
command: the `kurnik` on your `PATH` is older than this page. Compare
`kurnik version` with the release the page installs. If you built it from
source, rebuild it after every `git pull`: `go build -o ~/.local/bin/kurnik ./cmd/kurnik`
in the repository, then check with `command -v kurnik` that this is the
one the shell runs.

### The image check finds nothing after a successful build

`docker images | grep 'kurnik-operator  *dev'` matches nothing although the
build succeeded: newer Docker prints images as `name:tag` in one column.
Check with `docker image inspect --format '{{.Id}}' kurnik-operator:dev`
instead. An image shown as built hours ago is fine: Docker reused its build
cache because nothing changed.

### kind cannot start: port 30443 is already allocated

`kurnik init` fails with `Bind for 0.0.0.0:30443 failed: port is already
allocated`, or the same for 30444. kurnik publishes the monitoring gateway on
port 30443 of this host and the web console on 30444, and something else holds it: another kind cluster, or a helper
container from an earlier installation (for example a port forwarder
started by hand). Find it:

```shell
docker ps --filter publish=30443 --filter publish=30444 --format '{{.Names}}\t{{.Ports}}'
sudo ss -ltnp 'sport = :30443 or sport = :30444'
```

If it is a leftover of an earlier kurnik installation, remove it
(**Destructive**: `docker rm -f <name>`, or `kurnik uninstall` for an old
kind cluster `kurnik`). kind already removed the half-made cluster, so run
`kurnik init` again as it was. If the port belongs to something else that
must stay, `kurnik init` cannot create its kind cluster on this host: it
always publishes both, whatever the options. Use another host,
or create the kind cluster `kurnik` yourself without that port mapping
(`kurnik init` uses an existing one), forward a free port of your own to
the gateway's node port 30443 in it, and pass `--monitoring-address
<address>:<port>`.

### `kurnik init` says the environment did not become ready

It prints the environment's conditions. Usual causes: the API URL or its
certificate (`caBundle` must be the CA that issued it, and the URL a name or
address in it: the node's own, not an alias), a token that is not `Administrator` on `/` or has privilege
separation on, a node name in `nodes` that does not exist, the SDN zone
missing or not applied (Datacenter, SDN, Apply). Fix it and run `kurnik
init` again with the same options; it keeps the installation.

### `kurnik init` run again says cert-manager or the providers are not available

A second `kurnik init` (to change options, or an appliance upgrade) first
waits up to five minutes each for cert-manager and the Cluster API
providers, because right after the management cluster restarts their
webhooks do not answer yet. If one never becomes Available, see why:

```shell
kubectl --context kind-kurnik get pods -n cert-manager
kubectl --context kind-kurnik get deploy -A -l clusterctl.cluster.x-k8s.io
```

A pod that crash-loops shows the cause in `kubectl logs`. Run
`kurnik init` again once all of them are Available.

### `PackagesSupported` is False

A node has a `libpve-access-control` older than 9.2.3 installed, which the
narrow platform token needs; an update that is only available does not
count. Upgrade the nodes. Until then, `--platform-token given` makes the
operator use the administrator token; that gives the operator far more than
it needs.

### `FirewallOn` is False, tenants are not `Isolated`

The datacenter firewall is off (Datacenter, Firewall, Options). kurnik
works, but tenants are not separated until it is on. See step 1 before
turning it on.

### Pods crash with "too many open files" in the management cluster

The host's inotify limits are too low for kind: set them as in step 2.
`sysctl -w` alone is lost on reboot; keep the file in `/etc/sysctl.d/`.

### Warning events right after `kurnik init`

Probes of the API server, etcd and the scheduler failing, controllers'
`readyz` refused, Mimir answering 503, a cloud controller of a new cluster
in `BackOff`: these come from the first minutes, when everything starts at
once on one machine. They are harmless if no new ones appear and every pod
is `Running`. Headlamp keeps showing them until they expire, about an hour
later.

### Rancher was installed in the management cluster

Rancher's Turtles brings an older Cluster API of its own and lets it take over: two
Deployments `capi-controller-manager` exist, and Cluster API's webhooks belong to
the namespace `cattle-capi-system`:

```shell
kubectl get deploy -A -l cluster.x-k8s.io/provider=cluster-api
kubectl get validatingwebhookconfiguration capi-validating-webhook-configuration -o jsonpath='{.webhooks[0].clientConfig.service.namespace}{"\n"}'   # want capi-system
```

Clusters keep running, and `kurnik init` does not repair it. First turn Rancher's
Cluster API off and wait until its Deployment is gone:

```shell
kubectl -n cattle-system patch configmap rancher-config --type=merge -p '{"data":{"rancher-turtles":"cluster-api-operator: {cluster-api: {enabled: false}}"}}'
kubectl -n cattle-system rollout restart deploy/rancher
kubectl -n cattle-capi-system wait deploy/capi-controller-manager --for=delete --timeout=5m
```

Then put kurnik's Cluster API back, with the `clusterctl` of
[Tested versions](compatibility.md):

```shell
clusterctl generate provider --core cluster-api:v1.15.0 --target-namespace capi-system | kubectl apply --server-side --force-conflicts -f -
kubectl -n capi-system rollout restart deploy/capi-controller-manager
```

While Rancher is there, new tenants do not get ready either: its webhook refuses their
namespace (`rancher.cattle.io.namespaces.create-non-kubesystem`, `Unauthorized`). Remove it
with Rancher's own instructions, which nobody has tested beside kurnik, and run it in a
cluster of its own, see [Import a cluster into Rancher](rancher.md). Its administrators
could read everything in the management cluster: if they should not have, replace the Proxmox
tokens.

## Tenants and clusters

### A tenant stays not Ready

`kubectl describe tenant <tenant>` names the condition and reason:

- `NetworkReady=False`, `FirewallPending`: kurnik still writes the new
  subnet into every node VM's firewall; a node that is offline holds it
  up (`FirewallFailed` events say which VM).
- `NoBootstrapStorage`: every bootstrap storage is taken; run `kurnik init`
  again with `--bootstrap-storages <more>`.
- A missing grant on a storage: run `kurnik init` again with the same
  options after adding a storage to the environment.
- `DNSReachable=False`: the DNS servers are Proxmox hosts, which tenant VMs
  may not reach; allow UDP and TCP 53 with the environment's `hostAccess`.

### A cluster shows no machines

`clusterctl describe` shows no machines under the Cluster, whose
`Available` condition is `False` with a reason such as `OverQuota`. The
cluster was refused and waits paused; the annotation `kurnik.run/refused`
says why (see the table above). `OverQuota` lists what it asks and what is
left: remember the spare machine for updates (install page, [the
quota](install.md#the-quota)). Raise the tenant's quota or make the
cluster smaller; it starts within about a minute once it fits.
`TenantNotReady` goes away by itself once the tenant is `Ready`; if it stays,
see [above](#a-tenant-stays-not-ready).

### A cluster is refused at once

`kubectl apply` fails with a reason in brackets:

- `[TooManyWaiting]`: too many of the tenant's clusters wait for quota
  already. Delete some of them, or raise the quota so that they start.
- `[UnsupportedVersion]`: the class does not offer that Kubernetes
  version. `kubectl get clusterclass -n kurnik-system <class> -o
  jsonpath='{.metadata.annotations.kurnik\.run/kubernetes-versions}'`.
- `[ClassNotFound]`: an old example names a class release that is not
  installed, or a wrong namespace; use `standard-v0.9.0` in
  `kurnik-system`.
- `[NameTooLong]`: cluster names are at most 32 characters.
- `[PlatformField]`: the file sets a field, label or annotation that only the
  platform or Cluster API sets; the message names it. Remove it.
- `[ClassChange]`: a running cluster cannot move to that class release; the
  message says why, and which releases take the cluster, if any do. Until one
  does, create a new cluster.
- `[IdentityProvider]`: the cluster uses the platform's identity provider
  with another client ID, or another limit on a token's life, than the
  platform set. The message names the right value.
- `[EtcdBackup]`: a [backup annotation](cluster-backup.md#change-the-schedule)
  is not a whole number within its limits.
- `[EtcdRestore]`: a [restore](cluster-backup.md#restore-a-cluster) cannot
  start, or was not confirmed; the message says why.
- `[NativeRoutingNotAllowed]`: `nativeRouting: true` needs an admin's
  annotation on the tenant (quick start, Tenant isolation).

### Machines are created but never become nodes

Look at the VM's console in Proxmox and the Machine's conditions. Usual
causes: no template for the version (step 6), too little memory left on the
Proxmox node (`cannot reserve ... of memory on node`; free some, or use
smaller [machine sizes](install.md#machine-sizes)), nodes cannot reach the
internet to pull images (`snat: true`, IP forwarding on the Proxmox node),
DNS not reachable from the tenant network, or a slow host. A node that
never comes up is replaced after 15 minutes. The first configure attempt
of a new VM failing with `Permission check failed (/vms/<id>,
VM.Config.Network)` is expected and retried.

### Sign-in works, but the cluster answers `Unauthorized`

`You must be logged in to the server` is all that the API server says. Ask
for the reason:

```shell
kurnik kubeconfig web --tenant team-a --output web.kubeconfig --check
```

Usual cause: the provider's ID tokens live longer than the cluster accepts
(`--oidc-max-token-lifetime` of `kurnik init`, 24 hours by default). The
command names both times; lower the one at the provider. After a change of
the tenant's `oidcClientID`, a file written before has the old client ID:
write a new one. The administrator gets in meanwhile with `--admin`.

### The workload cluster cannot be reached

`kubectl get nodes` with the cluster's kubeconfig times out: the management
host has no route to the tenant subnet (step 3). The same missing route
keeps Cluster API from finishing the cluster.

### A `LoadBalancer` address does not answer

In a cluster that has just become `Available`, `EXTERNAL-IP` stays
`<pending>` until the add-ons that hand out addresses are configured, which
can take a few minutes more. After that, or in an older cluster, look at the
tenant's `loadBalancerAddresses`: all of them may be in use.

The address answers a few seconds after it is assigned, once a node
announces it, and never answers ping. Check the route (step 3) and that the
address is in the tenant's `loadBalancerAddresses`.

One node announces each address. When a node is replaced, for example in a
Kubernetes upgrade, a cluster of class `standard-v0.3.1` or newer first moves
its addresses to another node. In a cluster of an older class an address can
stay silent for up to about 40 seconds then. When a node dies, another
announces its addresses after about 10 seconds, in a class older than
`standard-v0.8.0` or `hosted-v0.4.0` after about 20. A service with
`externalTrafficPolicy: Local` is announced only from nodes that run its pods:
give it two or more replicas on different nodes.

<a id="load-balancer-without-api"></a>From class `standard-v0.8.0` and
`hosted-v0.4.0` on, the nodes agree among themselves who announces an address,
and go on while the cluster's API is away. In an older class all addresses can go
silent when the API is away for longer than about a minute: a node may announce
an address only while it can renew its claim with the API, and after that the
address answers only as long as your router remembers the node. The applications
still run and answer inside the cluster. The addresses come back by themselves
some seconds after the API does.
[Move the cluster to a newer class](class-moves.md) to end that, or make a new
cluster if it is a hosted one, which cannot move. Until then, three
control-plane nodes keep the API up when one of them is lost;
[a restore](cluster-backup.md#restore-a-cluster) takes it away for two to three
minutes, and for longer when the control plane was dead before.

If every address stays silent, look whether MetalLB runs on the workers:
`kubectl -n metallb-system get pods -o wide` in the cluster. A new worker
announces addresses when it has been `Ready` for 45 seconds and Cilium has set up
its network: the operator then gives it the label
`node.cluster.x-k8s.io/kurnik-settled`. The operator asks Cilium through the
cluster's API, on port 4240 of the node. Without an answer the node gets the label
after 4 minutes; the operator's log says why it waited. An address whose Service has no ready pod is not announced at all:
the connection times out instead of being refused.

From class `standard-v0.3.1` on, control-plane nodes announce no addresses, so
a cluster needs a worker for its `LoadBalancer` services.

### A worker is not removed: "Waiting for pre-drain hooks"

`kubectl -n tenant-<tenant> describe machine <machine>` shows this for 10
seconds to about a minute while the node's `LoadBalancer` addresses move to
another node, and for up to six minutes when another worker does not get
ready. If it stays, the kurnik operator is not running
(`kubectl -n kurnik-system get pods`), or the cluster or the machine is paused
(`spec.paused` of the Cluster, annotation `cluster.x-k8s.io/paused` on the
Machine). A cluster paused before the worker was deleted shows no message at
all. The worker goes on once that is put right.

### A cluster or a tenant's namespace is not deleted: `[VolumesUnknown]`

Before a cluster is deleted, kurnik asks it whether any of its volumes has the
reclaim policy `Retain`. Without an answer it refuses, because then all volumes
stay and take quota. Bring the cluster's API back, or agree to that, see
[Delete a cluster](poc-quickstart.md#delete-a-cluster).

If somebody deleted the namespace `tenant-<tenant>` itself, the cluster's
kubeconfig and machines are gone and it will never answer; the volumes are
still on Proxmox and stay there, but no `RetainedVolume` can show them in that
namespace. Copy what you need from there, then agree. To remove a
tenant, delete its clusters and then the `Tenant`, never the namespace.

### A `Tenant` has the condition `VolumesAccounted` False

`kubectl describe tenant <tenant>` says which of these it is:

- `CannotLook`: a storage or node with volumes of the tenant does not answer.
  Deleting a cluster or the tenant waits for it. If a node is offline, bring it
  back, or remove it from the Proxmox cluster if it is lost: its own disks are
  lost then. Move the placeholder VMs (`kurnik-<ID>-...-volumes`) that were on
  it to another node first: they have no disks of their own, so an admin moves
  their files from `/etc/pve/nodes/<lost node>/qemu-server/` to the same folder
  of a node that runs. If the whole storage is gone for good, see [Retained volumes](poc-quickstart.md#retained-volumes).
- `UnknownOwner`: Proxmox has volumes or placeholder VMs on the tenant's
  controller VMIDs, and nothing says that they are this tenant's. That happens
  when a management cluster was restored without a tenant it once had. Find out
  whose they are before you delete them on Proxmox.

kurnik's own token sees a volume only while a VM is on the VMID in the volume's
name. So do not delete a placeholder VM (`kurnik-<ID>-...-volumes`) by hand
while it owns volumes: without the VM and without a `RetainedVolume`, kurnik
does not know of them until a cluster gets that VMID.

### An event `PlaceholderBlocked` says that the VMID already owns volumes

kurnik found volumes on the new cluster's controller VMID that it did not know
of, and gives them to nobody: the placeholder VM gets the tag
`kurnik-unknown-volumes`. Find out whose the volumes are. When nobody needs
them, delete them and the VM on Proxmox; the cluster goes on by itself. If the
cluster is deleted instead, the volumes and the VM stay, and no other cluster
gets that VMID until an admin has dealt with them.

kurnik looks at the storages of the environment, on nodes that are online. After
a restore, bring all nodes up before you create clusters.

### A new tenant gets no VMIDs: `VMIDRangeExhausted`

kurnik skips VMIDs on which this installation still has VMs or volumes on
Proxmox, and does not guess while a storage of the environment cannot be read.
The message names what is in the way.

### A volume claim stays Pending

`kubectl describe pvc <claim>` in the workload cluster: `ResourceExhausted`
means the tenant's `diskGiB` is used up (volumes and node disks together).
`Unavailable` means a node of the environment cannot be read.

### A pod stays in `ContainerCreating`: "device /dev/disk/by-id/wwn-… is not found"

Proxmox attached the disk, but the node missed it. This happened on busy Proxmox
nodes to disks with an I/O thread. kurnik now attaches volumes without one, also
when the StorageClass says `iothread: "true"`.

Upgrade kurnik, then attach the volume anew: `kubectl cordon <node>` in the
workload cluster, delete the pod, and `kubectl uncordon <node>` once it runs on
another node. If the cluster has no other node for it, restart the node. If it
happens again after the upgrade, report it with the output of `lsblk` on the
node and of `qm config <VMID>` on Proxmox.

### A volume does not attach: "holds a separator"

kurnik refuses `,`, `=`, `;` and line breaks in the attributes of a
PersistentVolume, and in the parameters of a StorageClass or
VolumeAttributesClass, because some of them become options of the disk on
Proxmox. The event of the pod names the attribute. The attributes of a
PersistentVolume cannot be changed: set its reclaim policy to `Retain`, delete
it and its claim, and create both again with the same `volumeHandle` and
without that attribute.

## Monitoring

### No metrics

`promq <tenant> up` returns no series:

- `kurnik init` ran without `--monitoring-address`: run it again with it.
- Tenant nodes cannot reach the management host on port 30443: a firewall
  on the host, or the address is not reachable from the tenant network.
- The tenant's `quota.metrics.activeSeries` is 0, or the cluster sets
  `managedMonitoring: false`.
- The cluster is new: the first metrics arrive a few minutes after it is
  up. The agent runs in the workload cluster's namespace
  `kurnik-monitoring`.

### A query fails with "parse error" or returns nothing

A query in a URL must be URL-encoded, and pasting an encoded query can
lose characters such as `!` or `%`. Use the `promq` helper from step 13,
which encodes the query for you.

## Uninstalling

### `kurnik uninstall` stops

It names what cannot go and the command that shows why. Fix that and run
it again. With `--all` it deletes nothing on Proxmox while an
installation's pool still holds a VM or a bootstrap storage a volume: find
out whose they are before you delete them by hand.
