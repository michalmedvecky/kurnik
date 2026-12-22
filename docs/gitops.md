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
  nodes and volumes with it. The examples turn pruning off. Delete a cluster
  with `kubectl`, then remove its file.
- **A cluster over the quota waits.** The file is applied, the cluster gets the
  annotation `kurnik.run/refused` and starts when there is room. A change that
  would make a running cluster too large is refused, and the tool shows why.
- **An autoscaled pool has no `replicas`** in its file, or the tool and the
  autoscaler change the number in turns; see [Autoscaling](autoscaling.md).
- **Upgrades are commits.** Change `version` for a
  [newer Kubernetes](upgrade-kubernetes.md), `classRef.name` for a
  [newer class](class-moves.md).
- **Restores are not.** Do not keep the annotations of a
  [restore](cluster-backup.md) in a file.
- **What stays outside:** the `ProxmoxEnvironment`, the classes and the add-on
  sets come from `kurnik init`, and the repository holds no secret.

The tool in these examples runs in the management cluster with an
administrator's rights, so whoever can merge into the repository can change
every tenant.

**Tested:** in CI, applying a tenant's and a running cluster's files again on
the server's side changes nothing, which is how both tools look for
differences. The tools themselves are not run in CI.
