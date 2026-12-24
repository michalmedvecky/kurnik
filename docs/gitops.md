# Tenants and clusters from Git

A tenant and a cluster are one object each, so a Git repository can hold all of
them and a tool such as [Flux](https://fluxcd.io) or
[Argo CD](https://argo-cd.readthedocs.io) can apply them. kurnik needs nothing
extra for it. The folder
[examples/gitops](examples/gitops/) is such a repository:

```text
tenants/team-a.yaml         one file per tenant, for the platform's administrators
clusters/team-a/web.yaml    one file per cluster
flux.yaml, argocd.yaml      what the tool needs; use one of them
```

Replace the addresses and names, as in [Install](install.md), steps 8 and 9.

## What to know

- **Apply on the server's side.** kurnik and Cluster API write fields of their
  own into a `Cluster`, for example variables with the tenant's network. With
  server-side apply the tool owns only what is in the file, so it neither
  removes them nor sees a difference. Flux does it always; Argo CD needs the
  options in `argocd.yaml`.
- **Removing a file must not delete a cluster.** A deleted `Cluster` takes its
  nodes with it, and its volumes except those with reclaim policy `Retain`. The examples turn off that the tool deletes
  anything, also when its own `Application` is deleted. To delete a cluster,
  remove its file, wait until the tool has applied that commit, then use
  `kubectl delete cluster`. In the other order the tool makes a new, empty
  cluster of the same name. kurnik refuses to delete a cluster that has
  volumes with reclaim policy `Retain`, until you
  [agree that they stay](poc-quickstart.md#delete-a-cluster) and take quota. A tenant goes the same way, after its clusters.
- **A cluster over the quota waits.** The file is applied, the cluster gets the
  annotation `kurnik.run/refused` and starts when there is room. A change that
  would make a running cluster too large is refused, and the tool shows why.
- **An autoscaled pool has no `replicas`** in its file: kurnik refuses it
  together with the autoscaler's bounds, see [Autoscaling](autoscaling.md).
- **Upgrades are commits.** Change `version` for a
  [newer Kubernetes](upgrade-kubernetes.md), `classRef.name` for a
  [newer class](class-moves.md): one commit each, the second when the first is
  done. There is no way back by reverting a commit: kurnik refuses an older
  Kubernetes, and an older class once a move has begun.
- **One refusal can stop more than one file.** Flux applies all files of a
  `Kustomization` or none, so the example has one per tenant.
- **Restores are not commits.** Do not keep the annotations of a
  [restore](cluster-backup.md) in a file.
- **What stays outside:** the `ProxmoxEnvironment`, the classes and the add-on
  sets come from `kurnik init`, and the repository holds no secret.

The tool in these examples runs in the management cluster with an
administrator's rights, so whoever can merge into the repository can change
every tenant.

**Tested:** CI makes a tenant and a cluster with server-side apply, and applying
their files again shows no difference and changes nothing, which is how both
tools look for differences. The tools themselves are not run in CI.
