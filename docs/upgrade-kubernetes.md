# Upgrade a cluster to a newer Kubernetes

One change of the `Cluster` replaces every node by a new one of the newer
version: the control plane first, then the workers of each pool. It applies to
`standard-*` clusters with either operating system and to `hosted-*` ones.

## 1. Pick a version the class offers

```shell
kubectl -n kurnik-system get clusterclasses -o \
  custom-columns='NAME:.metadata.name,VERSIONS:.metadata.annotations.kurnik\.run/kubernetes-versions'
```

Kubernetes 1.37 needs class `standard-v0.6.0` or `hosted-v0.2.0`, or a newer release. [Move the
cluster to a newer class](class-moves.md) first if yours does not offer the
version; hosted clusters cannot move yet.

Any other version is refused with `[UnsupportedVersion]`. Go up only, and by
one minor version at a time. There is no way back to the older version.

For a `standard-*` cluster, look for a fresh backup before you start:
`kubectl -n tenant-<tenant> get etcdsnapshots`. kurnik takes one more when the
upgrade begins, but the upgrade does not wait for it. [Restoring a
backup](cluster-backup.md#restore-a-cluster) brings the cluster's objects back,
on the newer version. A `hosted-*` cluster has no backups of its own; it is part
of the [management cluster's](backup.md).

## 2. Import its node template (platform administrator)

Every version needs its own node template, one for each operating system in
the cluster. Make it as [step 6 of the installation](install.md#6-make-the-node-template)
or [the Flatcar page](flatcar.md) says, with the new `KUBERNETES_VERSION`,
`--kubernetes-version` and an unused `--vmid`. Keep the old template while a
cluster uses its version.

**Do this first.** Without the template the first new machine stays
`Provisioning`, is replaced by another every 15 minutes, and the upgrade
waits; it goes on once the template is there.

## 3. Change the version

In the cluster's file, then `kubectl apply`, or directly:

```shell
kubectl -n tenant-<tenant> patch cluster <cluster> --type=merge \
  -p '{"spec":{"topology":{"version":"v1.37.4"}}}'
```

In the [web console](poc-quickstart.md#web-console), the cluster's page has
**Upgrade Kubernetes** when the class offers a newer version. It asks the
platform before it changes anything and then shows how many nodes are done.

No extra quota is needed: the spare machine of the control plane and of each
pool is already reserved.

**Check**, with the cluster's kubeconfig, that every node is `Ready` and shows
the new version:

```shell
kubectl get nodes
```

## What stops meanwhile

- **The API** of a cluster with one control-plane node is away while the new
  node takes over. With three nodes it can be away for about 15 seconds when
  the node that holds its address goes. That of a hosted cluster stays, but
  for a second or two.
- **Pods** move to the new nodes. A workload with two replicas and a
  PodDisruptionBudget keeps answering at its `LoadBalancer` address, apart
  from a few seconds while the address moves; in a class older than
  `standard-v0.3.1` that takes [up to about 40 seconds](troubleshooting.md). A
  single pod, such as one with a volume, is away until it starts on its new
  node.
- A PodDisruptionBudget that never lets a pod go stops the upgrade at that
  node. `kubectl -n tenant-<tenant> describe machines` names the pod.

To take the control plane first and the workers at another time, add the
annotation `topology.cluster.x-k8s.io/defer-upgrade: ""` under `metadata` of
the pool in `spec.topology.workers.machineDeployments` before you change the
version, or in the same change. Remove it when the workers should follow.
