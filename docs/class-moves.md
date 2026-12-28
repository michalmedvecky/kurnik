# Move a cluster to a newer class

A cluster keeps the release of its class, for example `standard-v0.3.0`, until
its owner moves it. kurnik never moves a cluster by itself. A newer release
brings newer add-ons and node settings; its Kubernetes version stays yours to
choose. Clusters of a class `hosted-*` cannot move yet: make a new one.

A move happens in place. The API address, certificates, kubeconfigs, volumes
and applications stay. Every node is replaced once: first the add-ons are
upgraded, then the control-plane nodes are replaced one by one, then the
workers. Expect about 10 minutes for a cluster with one control-plane node and
one worker, and more for each further node.

## Before you start

- **There is no way back.** Until the add-ons start to change you can cancel.
  After that, a cluster goes only forward, to the same or a newer release.
- The cluster must be at rest: no other change under way, not paused.
- With one control-plane node the API does not answer for a few minutes while
  that node is replaced. Applications go on running.
- Applications with one replica stop while their pod moves to a new node. Give
  what must not stop at least two replicas and a `PodDisruptionBudget`.
- The move needs room for one more node in the tenant's quota of addresses and
  on Proxmox, as an upgrade does.

kurnik first takes a [backup](cluster-backup.md) by itself. If backups are off,
or none succeeds within seven minutes, the move goes on without one: look for a
recent one with `kubectl get etcdsnapshots -n tenant-team-a` before you start. A
cluster can be restored from its backups once it runs class `standard-v0.5.0`
or newer.

### Moving to `standard-v0.7.0` or newer

A cluster of `standard-v0.1.0` cannot go there directly: move it to
`standard-v0.6.0` first, and on from there when that move is over. If that release
was removed, the platform's administrator puts it back with
`kurnik init --all-class-releases`.

This release is stricter, and pods that ran before can be refused after the move,
because the move makes every pod again:

- A pod that is `privileged`, uses the node's network, process or IPC
  namespace, a `hostPath` volume or a host port, adds capabilities such as
  `NET_ADMIN`, sets unsafe sysctls or turns off seccomp or AppArmor is refused in
  namespaces without a Pod Security label of their own
  ([the whole list](https://kubernetes.io/docs/concepts/security/pod-security-standards/#baseline)).
  Find the namespaces before you move:

  ```shell
  kubectl label --dry-run=server ns -l '!pod-security.kubernetes.io/enforce' \
    pod-security.kubernetes.io/enforce=baseline
  ```

  Each warning names a pod that would be refused; those in `kube-system` and
  `kurnik-monitoring` are kurnik's own and exempt. It sees only pods that exist
  now, so look yourself at CronJobs and at what is scaled to zero. Allow the others in their
  namespace, now or later:
  `kubectl label ns <namespace> pod-security.kubernetes.io/enforce=privileged`.
- Containers run with the runtime's default seccomp profile. One that needs more
  sets `securityContext.seccompProfile.type: Unconfined`, in a namespace labelled
  `privileged`.
- A pod can have 4096 processes and threads.
- New Services cannot set `spec.externalIPs`. Existing ones keep theirs.
- An override of the variable `oidc` for the control plane or a node pool must go
  before the move.
- Sign-in tokens that live longer than 24 hours, or than the administrator's
  `--oidc-max-token-lifetime`, are refused. A cluster that uses the platform's
  identity provider also gets its present settings; if the tenant has a client ID
  of its own by now, owners need a [new kubeconfig](poc-quickstart.md#one-client-id-per-tenant).

### Moving to `standard-v0.8.0` or newer

What the section above says holds here too. `LoadBalancer` addresses stay the
same; MetalLB announces them from then on, instead of Cilium. Look at
this before you move:

- A Service with `spec.loadBalancerClass: io.cilium/l2-announcer` is not
  announced any more. The field cannot be changed: make the Service again
  without it, and ask for the same address with the annotation
  `lbipam.cilium.io/ips`.
- If you announce addresses with a MetalLB or a `CiliumL2AnnouncementPolicy` of
  your own, remove it first.

From then on an address can also change its node when a worker is added, also by
the autoscaler, not only when one goes. Open connections through that address
break then and new ones work at once.

A cluster that runs `standard-v0.8.0` gains nothing from `standard-v0.9.0`: that
release only changes how the first control-plane node of a new or restored
cluster starts.

## Start it

See which releases there are, and which take yours:

```shell
kubectl get clusterclass -n kurnik-system \
  -o custom-columns='CLASS:.metadata.name,TAKES:.metadata.annotations.kurnik\.run/moves-from'
```

In the [web console](poc-quickstart.md#web-console), the cluster's page has
**Move to a newer class** when there is one; it also shows the progress and
cancels. Without the console, change the class in the cluster's file and
apply it, or:

```shell
kubectl patch cluster web -n tenant-team-a --type=merge \
  -p '{"spec":{"topology":{"classRef":{"name":"standard-v0.9.0"}}}}'
```

Change nothing else in the same edit. If the cluster cannot move, the answer
begins with `[ClassChange]` and says why.

## Watch it

```shell
kubectl get cluster web -n tenant-team-a \
  -o jsonpath='{.status.conditions[?(@.type=="ClassMove")].reason}: {.status.conditions[?(@.type=="ClassMove")].message}{"\n"}'
```

| Reason of `ClassMove` | What happens |
| --- | --- |
| `Preparing` | kurnik takes the backup and gets the add-ons ready. The cluster is paused. You can still cancel. |
| `Cancelling` | kurnik takes back what it prepared. |
| `UpdatingAddons` | The add-ons are upgraded. No node changes. |
| `ReplacingControlPlane` | Control-plane nodes are replaced. |
| `ReplacingWorkers` | Workers are replaced, at the pace of an upgrade. |

The condition disappears when the move is over.

## Cancel it

While the reason is `Preparing`, set the old class name again. Later that is
refused.

## If it stops

The message of the condition says what the move waits for.

- **An add-on is not ready.** The nodes stay as they are and the cluster works.
  When the release itself is at fault, the platform's administrator installs a
  fixed newer one, and you set its name: the cluster goes on to that one.
- **A node is not replaced.** The usual reasons are those of an upgrade: no
  free memory on Proxmox, no free address, or a `PodDisruptionBudget` that
  allows no pod to go. See [troubleshooting](troubleshooting.md).

## For the administrator: see who is behind

A fix in an add-on or a node setting comes as a new class release, and reaches
a cluster only when its owner moves it. This lists the clusters that have a
newer release to go to, as `cluster class → newer class`:

```shell
kubectl get tenants -o go-template='{{range .items}}{{$t := .metadata.name}}{{range .status.clusters}}{{if .newerClass}}{{$t}}/{{.name}} {{.class}} → {{.newerClass}}{{"\n"}}{{end}}{{end}}{{end}}'
```

`newerClass` is the newest release installed; whether a cluster can move there
is said when its owner tries. Clusters of a class `hosted-*` are listed too,
although they cannot move yet. A cluster is off the list as soon as its move
starts: the condition `ClassMove` says whether it has finished.

A tenant's owner reads the same of their own tenant:

```shell
kubectl get tenant team-a \
  -o jsonpath='{range .status.clusters[*]}{.name}{" "}{.class}{" "}{.newerClass}{"\n"}{end}'
```

The operator's metrics count the clusters of each class, for example
`kurnik_clusters{class="standard-v0.5.0",outdated="true"} 2`. kurnik does not
scrape them. If you run a Prometheus in the management cluster, let it read
`https://kurnik-controller-manager-metrics-service.kurnik-system:8443/metrics`
with the token of a service account bound to the ClusterRole
`kurnik-metrics-reader`. The certificate there is self-signed.

## For the administrator: remove old releases

Every kurnik version adds its class releases and keeps the old ones, because
clusters may use them. To see which ones nobody uses, and remove them:

```shell
kurnik class prune
kurnik class prune --yes
```

A release stays while a cluster uses it or moves away from it, and the newest
release of `standard` and of `hosted` always stays. After that, a cluster file
that names a removed release is refused with `[ClassNotFound]`. `kurnik init`
does not put removed releases back; `kurnik init --all-class-releases` does.
