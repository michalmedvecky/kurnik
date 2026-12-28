# webhook

The tenant operator's admission webhooks (team 2, work package W8). Every
refusal and warning starts with a stable reason in brackets, says what was
refused and why, and what to do (conventions, section 7; console contract,
sections 5 and 6). One refusal lists every rule the request breaks that can
be decided from the object alone (names, class, platform fields); the checks
that read the API (version, routing, quota) follow once those pass.

| Webhook | Objects | Scope | Does |
| --- | --- | --- | --- |
| `cluster-pause` (mutating) | `Cluster` | tenant namespaces; platform controllers exempt | Pauses a new cluster until granted, strips the platform's `kurnik` variable, warns what it reserves, refuses growth past the quota and raises the reservation when it fits, refuses changes to what only the platform writes. Admits a move to a newer class (`class_move.go`) and a restore of etcd (`etcd_restore.go`): it says what is lost, wants a confirmation and hands the rest to the operator. |
| `machine-quota` | `MachineDeployment`, `MachinePool`, their `scale` | tenant namespaces; platform controllers exempt | Keeps worker pools within what their Cluster's topology reserves. |
| `credentials-namespace` | `ProxmoxCluster`, `ProxmoxClusterTemplate`, `ProxmoxMachine`, `ProxmoxMachineTemplate` | every namespace; platform controllers exempt | Refuses a `credentialsRef` that names another namespace, and on a template any namespace: Cluster API copies a template into each cluster's namespace. CAPMOX follows such a reference (spike S3a, learned 3), so it would let one tenant provision with another's token. Every namespace is checked, so a class template in `kurnik-system` is too. |
| `cluster-parts` | deletion of anything in the Cluster API groups (`cluster`, `infrastructure`, `controlplane`, `bootstrap`, `ipam`) | every namespace; platform and Kubernetes controllers exempt | Refuses deleting a part of a Cluster (by label `cluster.x-k8s.io/cluster-name` or owner reference) while the Cluster is not being deleted: a ProxmoxCluster deleted by hand stays Terminating under a running cluster. Allowed: the Cluster itself, parts of a Cluster that is gone or being deleted, objects marked by `clusterctl move`, and objects an administrator annotated `kurnik.run/allow-part-delete: "true"` (for example a Machine to replace a node). |
| `cluster-delete` | deletion of a `Cluster` | tenant namespaces; platform controllers exempt, namespace deletion is not | Refuses deleting a cluster that has volumes with reclaim policy `Retain`: they stay, take quota and keep a controller VMID, so the owner agrees first. It asks the cluster's API server at that moment, for at most 8 seconds; without an answer it refuses too. Allowed: clusters never granted, or whose API never came up; clusters whose owner set `kurnik.run/allow-delete-with-retained-volumes: "true"`; objects marked by `clusterctl move`. |
| `alert-receiver` | `AlertReceiver` | tenant namespaces | Refuses a receiver to which no alert would be sent: e-mail without the installation's mail server, a webhook that is not https or names a private IP address, and more than 10 per tenant (decision 0047). A change that leaves `spec` alone always passes. |

For `cluster-parts`, matchConditions also send only parts of a Cluster, so
deleting anything else never waits on the operator, and Kubernetes' own
controllers in `kube-system` are exempt too. A new provider that deletes
objects in these groups needs its service account prefix added there.

The platform's controllers (service accounts `capi-*`, `capmox-*`, `caaph-*`,
and those in `kamaji-system` and `kurnik-system`) are exempt by
`matchConditions`, so Cluster API and CAPMOX never wait on the operator. The
scopes are set per webhook name in `config/webhook/`.

A cluster autoscaler must not run as an exempt account: the check on
`MachineDeployment` scaling is what keeps it within the reservation.

## Reasons

| Reason | Refused or warned |
| --- | --- |
| `[ManagedTopologyOnly]` | A Cluster without `spec.topology.classRef`; a worker pool that is not part of a Cluster's topology; any `MachinePool`. Quota is reserved per Cluster, from its topology. |
| `[PlatformClassOnly]` | A class from a namespace other than `kurnik-system`. |
| `[EtcdBackup]` | A backup schedule (`kurnik.run/etcd-backup-every-hours`, `kurnik.run/etcd-backup-keep`) that is not a whole number within its limits. |
| `[PlatformField]` | Setting or changing what only the platform writes: `kurnik.run/` annotations, the `kurnik` variable and its overrides, `spec.infrastructureRef` and `spec.controlPlaneRef`. A reference or the `kurnik` variable left out by an apply of the user's own file is put back. Also removing a finalizer of the platform or of Cluster API; administrators of the management cluster may. |
| `[ReservedName]`, `[NameTooLong]` | Names starting with `kurnik-` or `proxmox-`; names over 32 characters. |
| `[NotGranted]` | Unpausing a cluster the platform has not granted. |
| `[Reservation]` (warning) | What a new cluster reserves and what the tenant has left. |
| `[OverQuota]` | Warning on create when the cluster will wait; refusal of growth past the quota or while the tenant is over it. |
| `[ChangePending]` | Growth of a cluster with a pool that leaves its replicas unset, before Cluster API has handled the cluster's last change: until then the pool's machines cannot be counted. |
| `[TooManyWaiting]` | A new cluster while the tenant has twice its quota of clusters, and at least 10, waiting already. |
| `[OverPoolMaximum]` | A worker pool scaled past what its Cluster reserves. |
| `[InvalidTopology]` | Sizes or replicas that cannot be counted, including amounts so large they would overflow; on a worker pool that is new or changes them, autoscaler bounds that do not work: one without the other, a minimum above the maximum, a maximum of 0, or bounds together with `replicas`. |
| `[TenantNotFound]` | Growth of a cluster whose tenant is gone. |
| `[UnsupportedVersion]`, `[ClassNotFound]`, `[NativeRoutingNotAllowed]` | See `cluster_version.go` and `cluster_routing.go`. |
| `[PartOfCluster]` | Deleting a part of a running Cluster; delete the Cluster instead. |
| `[RetainedVolumes]` | Deleting a cluster that has volumes with reclaim policy `Retain`, without the owner's annotation. |
| `[VolumesUnknown]` | The same when the cluster's API does not say which volumes it has. |
| `[TooManyAlertReceivers]`, `[MailServerMissing]`, `[WebhookAddressNotAllowed]` | See `alert-receiver` above. |
| `[ForeignCredentials]` | A `credentialsRef.namespace` other than the object's own. |

## Fuzz tests

`fuzz_test.go` fuzzes the quota arithmetic (checked against exact,
arbitrary-precision results) and the decoding of every webhook. `make test`
runs their seeds; to fuzz one:

```sh
go test ./internal/webhook -run '^$' -fuzz '^FuzzWorstCase$' -fuzztime 1m
```
