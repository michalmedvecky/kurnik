# Autoscaling node pools

Give a worker pool a minimum and a maximum, and kurnik adds nodes when pods do
not fit and removes them when they are not needed. There is nothing to install:
kurnik runs one [cluster autoscaler](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler)
per cluster, in the management cluster beside its other controllers.

## Turn it on

Leave `replicas` out and set the two bounds as annotations of the pool. The
minimum may be 0.

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata: { name: web, namespace: tenant-team-a }
spec:
  topology:
    classRef: { name: standard-v0.8.0, namespace: kurnik-system }
    version: v1.36.7
    controlPlane: { replicas: 1 }
    workers:
      machineDeployments:
      - { class: worker, name: base, replicas: 1 }   # always there
      - class: worker
        name: burst
        metadata:
          annotations:
            cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size: "0"
            cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size: "3"
```

- Keep one pool with fixed `replicas`. The cluster's own add-ons need a worker
  and would hold a node of `burst` otherwise.
- `replicas` together with the bounds is refused: Cluster API would keep
  setting the size back.
- A pool that had `replicas` and bounds before kurnik scaled pools is not made
  ready for scaling. Remove `replicas` or the bounds: with another scaled pool in
  the cluster, the autoscaler and Cluster API would take turns at its size.
- The quota counts the pool at its maximum, and its spare machine, from the start (see
  [the quota](install.md#the-quota)), so scaling up never meets the quota. A
  new cluster whose maximum does not fit waits, and raising the maximum of a
  running one past the quota is refused, each with the reason.
- Raising the minimum adds nodes at once. Lowering the maximum below the
  current size removes none; the pool shrinks when its nodes are not needed.
- To turn it off, remove both annotations and set `replicas`.

Check it from the management cluster and from the workload cluster:

```sh
kubectl -n tenant-team-a get deployment web-autoscaler     # 1/1
kubectl -n tenant-team-a get machinedeployments            # the pools and their size
kubectl -n kube-system get configmap cluster-autoscaler-status -o yaml   # in the workload cluster
```

## When nodes come and go

- A node is added when a pod is `Pending` because no node has room for its
  **requests**. Pods without requests never add a node. A new node is `Ready`
  a few minutes later. From class `standard-v0.8.0` on, some `LoadBalancer`
  addresses can move to the new node; connections open through them break and
  have to be made again.
- A node is removed when its pods ask for less than half of it and fit
  elsewhere, for 10 minutes, and no sooner than 10 minutes after the last
  node was added.

To change that for one pool, add upstream's annotations beside the bounds, for
example `cluster.x-k8s.io/autoscaling-options-scaledownunneededtime: "5m"` or
`cluster.x-k8s.io/autoscaling-options-scaledownutilizationthreshold: "0.7"`.

For a pool at 0 kurnik tells the autoscaler what a node will offer: the vCPUs
and, a little below the pool's `workerSize`, memory and disk. A pod that asks
for nearly the whole memory of a node may therefore not start the first one;
choose a larger `workerSize`. The labels it knows are the region, the zone
when the environment has one Proxmox node, and the pool's labels that Cluster
API copies to nodes, such as `node.cluster.x-k8s.io/pool: burst`; use one as
the pod's `nodeSelector` to aim at a pool.

## When it does not scale

`kubectl describe pod <pending pod>` shows the autoscaler's reason.

| You see | Do |
| --- | --- |
| `max node group size reached` | Raise the maximum, and the quota if it is refused. |
| `Insufficient cpu` or `memory` | No pool has nodes large enough for the pod: raise the pool's `workerSize`. |
| No `web-autoscaler` deployment | The pool lacks the two annotations, or the cluster's control plane is not up yet. |
| A node that is hardly used stays | A pod on it may not be moved: one with an `emptyDir` or `hostPath` volume, one without a controller Kubernetes knows, or, for its first hour, one in `kube-system` without a PodDisruptionBudget. With class releases up to `standard-v0.3.1` that includes the add-ons `kurnik-metrics` and `metrics-server` when they run there. Allow it for your own pods with the annotation `cluster-autoscaler.kubernetes.io/safe-to-evict: "true"`. |
