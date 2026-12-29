# Hosted control planes

With a class `hosted-*`, a cluster's control plane runs as pods in the
management cluster ([Kamaji](https://kamaji.clastix.io)) and only its workers
are VMs. It costs a tenant less than control-plane VMs, and the cluster is
otherwise the same: network, storage, sign-in and add-ons.

Know this before you choose it:

- **All hosted API servers run on the management host.** While it is off or
  restarts, `kubectl` does not answer in any hosted cluster, and nothing in
  them is rescheduled. Pods that run keep running and serving, also at their
  `LoadBalancer` addresses. In a class older than `hosted-v0.4.0` those
  [can go silent](troubleshooting.md#load-balancer-without-api) when it lasts
  longer than about a minute.
- Each control plane takes about 0.75 GB of memory there when idle, and 1.3 GB
  in our test with eight clients that list 15 MB over and over. Size the
  management host for the number of clusters you expect. One installation runs
  at most 20.
- Each cluster has its own etcd, with one member. `kurnik backup` saves it.
  When its pod is deleted, the API is silent until it is back: 20 seconds in
  our test. A deleted control plane pod is hardly noticed, because there are
  two. In a class older than `hosted-v0.5.0`, pods in the cluster lose the API
  for up to 10 seconds each time one of the two stops, also in an upgrade
  (`connect: no route to host`). In a class older than `hosted-v0.6.0`, a call to
  an admission webhook can time out (`dial tcp ...: i/o timeout`) in the first
  half second of the webhook's Service; repeat the request. Hosted clusters
  cannot change their class: make a new one to get rid of either.
  From `hosted-v0.5.0` on, do not delete the EndpointSlice and the Endpoints
  `kubernetes` in the namespace `default` of the cluster: nothing puts them back,
  and pods need them to reach the API.
- A cluster cannot change between `standard-*` and `hosted-*`. Make a new one.

## Prepare the installation

Add `--hosted` to `kurnik init`, with every option you use otherwise:

```shell
kurnik init --environment environment.yaml --token-file token \
  --hosted --hosted-address 192.0.2.10
```

- `--hosted-address` is this host's IPv4 address as the tenants' nodes reach
  it. Leave it out if you use `--monitoring-address`: its host is the default.
- Let TCP ports 30000 to 30039 of this host through its firewall, from the
  tenant networks (from the Proxmox node's address when a tenant has
  `snat: true`) and from where people use `kubectl`. Each cluster takes two:
  its API server and Konnectivity, which carries logs, `exec` and metrics.
- An installation made without `--hosted` does not have the ports, and
  `kurnik init` says so. Move it by
  [backup and restore](backup.md#adding-hosted-control-planes).

**Check:** `kubectl -n kurnik-system get clusterclass` lists `hosted-v0.6.0`.

## Make a cluster

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: { name: api, namespace: tenant-team-a }
spec:
  topology:
    classRef: { name: hosted-v0.6.0, namespace: kurnik-system }
    version: v1.36.7
    workers:
      machineDeployments:
      - { class: worker, name: pool-1, replicas: 2 }
```

The worker variables (`workerSize`, `nodeOS`, …) are those of the standard
class. The control plane has two replicas; there is no size to choose. The
platform picks the ports, which is why `spec.clusterNetwork.apiServerPort`
appears in the object. Names of hosted clusters cannot contain a dot.

**Check:** `kubectl -n tenant-team-a get cluster` shows the cluster
`Provisioned`. A platform administrator also sees the pods of the control
plane and `api-etcd-0` with `kubectl -n tenant-team-a get pods`. Get the
kubeconfig as for [any other cluster](install.md).

## Upgrade Kubernetes

As for [any other cluster](upgrade-kubernetes.md). The control plane needs no
template, the workers do. Kubernetes 1.37 needs class `hosted-v0.2.0` or newer: a hosted
cluster made from `hosted-v0.1.0` stays on 1.36, because hosted clusters cannot
move to a newer class yet.

## Quota

A hosted control plane reserves a fixed 1 vCPU, 2 GiB of memory and 10 GiB of
disk. Workers count as always, with one spare machine per pool. The cluster
above, with the default worker of 4 vCPUs, 8 GiB and 60 GiB, reserves
13 vCPUs, 26 GiB and 190 GiB.

## When it does not start

| `kubectl describe cluster` says | Do |
| --- | --- |
| `HostedNotInstalled` | Run `kurnik init --hosted`, as above. |
| `NoHostedPort` | All 20 pairs of ports are taken. Delete a hosted cluster or use `standard-*`. |

If the control plane runs but nodes do not join, a node cannot reach the
management host: from a VM in the tenant's network, try
`curl -k https://192.0.2.10:30000/livez` with the port of
`spec.controlPlaneEndpoint`.

**A deleted cluster does not go.** Kamaji empties the cluster's etcd before
its control plane goes, so the etcd must run for that. As an administrator,
look at the pod `<cluster>-etcd-0` in the tenant's namespace, for example for
a full disk of the management host. The deletion goes on once it runs. Do not
remove the Cluster's finalizers: the etcd and its volume would stay behind.
kurnik refuses that to everyone but the groups `system:masters` and
`kubeadm:cluster-admins`, which the management cluster's own kubeconfig has.
