# Import a cluster into Rancher

[Rancher](https://www.rancher.com) can show and manage clusters that kurnik
made, next to your others. Rancher runs somewhere else and gets one cluster at
a time, as a "generic" one. kurnik needs no change for it and stays in charge
of the cluster's nodes, version and size.

**Do not install Rancher in kurnik's management cluster.** Its default
installation replaces the Cluster API that kurnik works with by an older one,
without a message. That rules out Rancher Turtles, which imports clusters by a
label but works only there. If it has happened, see
[Troubleshooting](troubleshooting.md#rancher-was-installed-in-the-management-cluster).

## What you need

- **Rancher in a cluster of its own**, with its settings for Cluster API and
  Turtles left as they are: with the feature `turtles` turned off, an imported
  cluster never becomes active.
- **A way out for the nodes.** They open an HTTPS connection to Rancher's
  address, so the tenant's network must reach it: with `snat: true`, or by a
  route of your own. Rancher needs no way in, and no firewall rule for it.
- **An administrator of the cluster.** With an identity provider that is any
  owner of the tenant, see [signing in](poc-quickstart.md). Without one it is
  the platform's administrator, with the kubeconfig from the management
  cluster, see [Install](install.md).

**Who gets access:** Rancher's agent has every right in the imported cluster,
and so have Rancher's administrators and whoever they make an owner of the
cluster there. They get nothing in Proxmox, in the management cluster or in
other clusters.

## Import

1. In Rancher open **☰ > Cluster Management**, click **Import Existing**, choose
   **Generic**, give the cluster a name and click **Create**.
2. Rancher shows a command with a link to a manifest. Take **only the link** and
   apply it in the cluster, here with the owner's context `web`:

   ```shell
   kubectl --context web get nodes           # is this the right cluster?
   kubectl --context web apply -f 'https://rancher.example.com/v3/import/<token>_<cluster>.yaml'
   ```

   Rancher's own command names no cluster. Run on the management host, it would give
   Rancher every right in the management cluster, the Proxmox credentials included.

   When Rancher has a certificate of a private CA, get the CA's certificate from its
   administrator, do not use Rancher's variant with `--insecure`:

   ```shell
   curl -fsSL --cacert rancher-ca.pem 'https://rancher.example.com/v3/import/<token>_<cluster>.yaml' |
     kubectl --context web apply -f -
   ```

   The link lets a cluster join Rancher under this name: do not share it.

**Check:** the agent runs, and after two or three minutes the cluster is **Active** in
Rancher and shows its nodes.

```shell
kubectl --context web -n cattle-system get pods
```

## Living with both

- **Change nodes, versions and sizes in kurnik**, in the `Cluster` object.
  Rancher sees the new nodes by itself.
- Leave what kurnik installs in the cluster alone: Cilium, the storage and cloud
  parts in `kube-system`, and `kurnik-monitoring`.
- **Before you delete a cluster in kurnik, remove it from Rancher.** Otherwise its
  entry stays there as unavailable until you delete it.

## Remove from Rancher

Do it while the cluster is **Active**. In Rancher open **☰ > Cluster Management**, select
the cluster and click **Delete**. The cluster keeps running, and a job in it removes Rancher's agent,
its rights and its webhook. Check:

```shell
kubectl --context web get namespace cattle-system                        # NotFound after a few minutes
kubectl --context web get clusterrolebinding cattle-admin-binding        # NotFound
```

Rancher's custom resource definitions (`*.cattle.io`) stay, and so do two cluster roles with
their bindings that no longer give anyone access to your objects: `cattle-unauthenticated`
and `cattle-fleet-system-fleet-agent-role`.

If Rancher cannot reach the cluster, it drops the entry and **leaves the agent with all its rights**. Remove
it by hand, the webhook first (these commands are not tested in CI):

```shell
kubectl --context web delete validatingwebhookconfiguration,mutatingwebhookconfiguration rancher.cattle.io --ignore-not-found
kubectl --context web delete clusterrolebinding cattle-admin-binding --ignore-not-found
kubectl --context web delete namespace cattle-system cattle-fleet-system cattle-impersonation-system --ignore-not-found
```

**Tested** in CI with Rancher 2.16.0 and a cluster of class `standard`: an owner
imports it, Rancher sees its nodes and one that is added later, and the cluster is
removed from Rancher again. Not tested: Rancher's own monitoring, policies and
Fleet deployments in a kurnik cluster, and hosted control planes.
