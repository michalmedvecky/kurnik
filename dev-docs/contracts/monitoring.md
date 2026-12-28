# Contract: managed monitoring

Status: **draft**. Owner: team 2 (tenant operator, gateway credentials).
Consumers: team 1 (the collector in the class and add-on set), team 4
(`kurnik init`, the console's read proxy), team 5 (end-to-end checks).
Follows [decision 0031](../decisions/0031-managed-monitoring-backend.md) and
spec section 13a. Becomes binding when the leads of teams 1, 2, 4 and 5
approve it.

Grafana Mimir stores each tenant's metrics; the monitoring gateway is the
only way in for tenants. Everything below lives in the management cluster
namespace `kurnik-monitoring` unless stated. Without that namespace managed
monitoring is not installed, and the operator writes nothing for it.

## 1. Tenant id

A tenant's id in Mimir (the `X-Scope-OrgID` the gateway sets) is
`<tenant name>_<tenant UID>`. Tenant names are DNS labels, so the
underscore cannot occur in a name and ids cannot collide. The UID keeps a
tenant made again under an old name apart from the old one's metrics.

## 2. Limits

`Tenant.spec.quota.metrics`, set by the administrator, defaulted by the API:

| Field | Default | Mimir limit |
| --- | --- | --- |
| `activeSeries` | 100000 | `max_global_series_per_user`; `0` = no managed monitoring for the tenant |
| `samplesPerSecond` | 20000 | `ingestion_rate`; `ingestion_burst_size` is 20 times it, at least 10000 |
| `retentionDays` | 30 | `compactor_blocks_retention_period`, in hours |

The operator writes all tenants' limits into ConfigMap
`kurnik-mimir-limits`, key `runtime.yaml`, which Mimir reads as its runtime
configuration (`runtime_config.file`). The operator owns the file and
writes over any other change. Mimir's global limits, for ids not in the
file, are the platform's to keep small; the gateway never sets such an id.

The installation's capacity is not a limit: `kurnik init --monitoring-series`
(default 200000) sizes Mimir's memory for that many series of all tenants
together, and `kurnik init` warns when the tenants' `activeSeries` add up to
more. Nothing refuses a quota beyond it; Mimir past its memory restarts and
pauses every tenant's metrics ([sizing](../../docs/monitoring-sizing.md)).

## 3. Credentials per cluster

For each granted Cluster of a tenant with managed monitoring, the operator
issues one write-only token: 32 random bytes, base64url.

- The gateway's copy: Secret `cred-<hash>` in the namespace
  `kurnik-monitoring-credentials`, which holds nothing else (the gateway may
  read every Secret there, so it cannot read the CA key or the object
  store's key in `kurnik-monitoring`), labelled
  `kurnik.run/monitoring-credential: "true"`, with keys `sha256` (hex of the
  token), `tenantID` and `role` (`write`). The token itself is not kept
  there. `<hash>` is the first 20 hex digits of the SHA-256 of
  `<namespace>/<cluster>`; labels `kurnik.run/tenant`,
  `kurnik.run/cluster-namespace` and `cluster.x-k8s.io/cluster-name` name
  the cluster. A Secret that is not well formed, or a hash two Secrets
  claim for different tenants or roles, is not trusted.
- The cluster's copy: delivered into the workload cluster as Secret
  `kurnik-monitoring/kurnik-monitoring` with keys `token`, `url` (the
  gateway's base URL; the collector appends `/api/v1/push`) and `ca.crt`
  (the CA of the gateway's certificate), through a ClusterResourceSet
  `<cluster>-monitoring` (strategy `Reconcile`) and its resource Secret of
  the same name in the tenant namespace, both owned by the Cluster. The
  operator labels the Cluster `kurnik.run/monitoring-cluster: <cluster>`
  for the set's selector.
- The gateway's URL comes from ConfigMap `kurnik-monitoring-gateway`
  (key `url`, https only), its CA from the gateway's certificate Secret
  `kurnik-monitoring-gateway-tls` (key `ca.crt`); both are written by
  `kurnik init`. A change to either reaches every cluster's copy with the
  same token. Until both exist the Cluster gets the event
  `MonitoringNotReady`.
- The token in the cluster's copy is kept as long as the gateway's copy
  holds its hash for the same tenant; otherwise a new one is issued, the
  gateway's copy written first.
- Revoked when the Cluster is deleted (the gateway's copy at once; the
  cluster's copy with the Cluster), when the tenant's `activeSeries`
  becomes 0 or the Tenant is gone, when the cluster sets
  `managedMonitoring: false`, or when it is no longer a granted cluster in
  its tenant's namespace. A
  gateway copy whose Cluster no longer exists is removed also after the
  operator was down.

Tenant owners may read the cluster's copy: it only writes their own
tenant's metrics, which their cluster does anyway.

## 4. Gateway

- `cmd/monitoring-gateway`, shipped in the operator's image. It watches
  the labelled Secrets of `kurnik-monitoring-credentials` (its RBAC, in the deployment
  manifests of `kurnik init`: get, list, watch Secrets there; for the read
  API of section 8 also get, list, watch Tenants, read
  `kube-system/extension-apiserver-authentication` and create
  SubjectAccessReviews; it runs in `kurnik-monitoring`) and serves HTTPS on Service
  `kurnik-monitoring-gateway`, rereading its certificate files when they
  change. Its address as seen
  from tenant networks is the installation's `monitoringURL`; the default
  firewall policy lets tenant networks reach that address and port and
  nothing else of the management cluster (spec section 7).
- Authenticates every request by `Authorization: Bearer <token>`, sets
  `X-Scope-OrgID` from the credential, replacing any the caller sent, and
  drops `X-Mimir-Ruler-Override-Namespace-Protection` and the caller's
  `Authorization`. It does so after hop-by-hop headers are removed, so a
  caller cannot strip the tenant header by naming it in `Connection`.
  Mimir runs with `multitenancy_enabled: true` regardless, so a request
  without a tenant would be refused.
- A `write` credential may only `POST /api/v1/push` and
  `POST /otlp/v1/metrics`. A `read` credential (the console's read proxy,
  later) may use the per-tenant query and rules paths of the
  spike's allow-list. Every other path is refused with 403; paths with
  encoded slashes, dots or backslashes, dot segments or empty segments with
  400; a missing or unknown token with 401, and any with 503 until the
  gateway has read its credentials, so that an agent tries again. Bodies over 16 MiB are cut.
- Samples up to an hour older than the tenant's newest are taken out of
  order, so a batch may be sent again; older ones get 400.
- `GET /etcd-restore/v1/snapshot` is for one new control-plane node during a
  restore of etcd (decision 0039). The operator writes Secret
  `etcd-restore-<UID of the Cluster>` with label
  `kurnik.run/etcd-restore-download` in `kurnik-monitoring-credentials`: the
  hash of a token made for this restore and a presigned URL of one object,
  with the CA of the store's certificate (`ca.crt`) if it has one of its own. The gateway
  passes on that object and nothing else, and learns no key of the store. The
  object is encrypted with a key only the node has. The operator deletes the
  Secret and the object when the API answers again. A token of section 3 is
  refused here, and this one everywhere else. A token has one download at a
  time, a tenant two, and each ends after 15 minutes or with its Secret.
- Mimir and the object store are reachable only from the gateway and the
  platform (network policy).

## 4a. Deployment (`kurnik init`, `kurnik monitoring`)

- `config/monitoring/`: namespaces `kurnik-monitoring` and
  `kurnik-monitoring-credentials` (Pod Security `restricted`), Mimir
  3.2.7 monolithic on a volume, the gateway (two replicas, NodePort 30443),
  its certificate from a CA of its own (cert-manager), network policies:
  nothing in the namespace is reachable except the gateway; Mimir only from
  the gateway and `kurnik-system`; the object store only from Mimir, the
  gateway and `kurnik-system`.
- `config/monitoring/object-store/`: SeaweedFS 4.58, one pod on a volume,
  one access key allowed only on bucket `mimir`, which `kurnik init`
  creates. Left out when the installation names its own S3 store, which
  `kurnik init` checks by listing, writing and deleting a test object.
- `kurnik init` writes Secret `mimir-s3` (the store's endpoint, bucket,
  key and, for a site's store that needs it, CA, as Mimir's environment; the
  CA is also mounted as a file) and, for the bundled store, `seaweedfs-s3`;
  it keeps the bundled store's key on a second run, and a run without the
  `--monitoring-*` options keeps the address and the site store of the
  run before. A change of the store's settings restarts Mimir (a hash in
  its pod template). The bundled store and its bucket come before Mimir. It
  creates
  `kurnik-mimir-limits` empty when missing and writes
  `kurnik-monitoring-gateway` from `--monitoring-address`.

## 5. Collector in the class

The add-on set of each class release installs, in the namespace
`kurnik-monitoring` of the workload cluster, kube-state-metrics,
node-exporter and a Prometheus agent (`kurnik-metrics`). The agent scrapes
the API server, the kubelets (with cAdvisor), node-exporter and
kube-state-metrics, and labels every series `cluster: <Cluster name>`; the
tenant comes from the token, never from the cluster.

- The class variable `managedMonitoring` (boolean, default true) lets a
  cluster's owner opt out. With `false` the agent does not write to the
  gateway and the operator revokes the cluster's credential (section 3).
- `metricsRemoteWrite` (`{url}`, http or https) sends the metrics to the
  owner's own endpoint as well, without credentials. It is independent of
  `managedMonitoring`.
- The agent reads the Secret of section 3 (optional volume, so it starts
  before the credential exists), remote-writes to `<url>/api/v1/push` with
  `token` as a bearer credential and `ca.crt` as the only trusted CA. The
  token and CA are read on every request. The agent reads its configuration
  only at start: a change of either class variable replaces its pod (the
  values are pod-template annotations), and a new or changed `url` or
  configuration template restarts it through its liveness probe (within a
  few minutes, after the kubelet syncs the volume).
- The agent's ClusterRole lists and watches Services: EndpointSlice
  discovery of the API server needs them.
- A ClusterResourceSet never deletes what it applied, so a revoked
  credential's Secret stays in the workload cluster with a token the gateway
  refuses (401). With `managedMonitoring: false` the agent no longer writes
  to the gateway; when the tenant's monitoring is off (`activeSeries: 0`)
  it keeps trying and each batch is refused and dropped.
- The `cluster` label is set by the agent, which the cluster's owner
  controls: any holder of a tenant's token can write series under another
  cluster name of the same tenant. Platform rules and alerts must not trust
  `cluster` beyond the tenant.
- Series the tenant's quota is better spent without are dropped at the
  agent: request latency histograms of the API server and the kubelet, and
  per-device or per-filesystem cAdvisor series.
- From class release `standard-v0.2.0` on, the kubelets' serving
  certificates are signed by the cluster CA (`standard-v0.1.0` keeps
  self-signed ones, which its metrics-server and collector do not verify,
  and gets no `nodePrefixes`): the class sets `rotate-server-certificates`
  on every kubelet, and the add-on kubelet-csr-approver approves a request only from `system:node:<name>`,
  with a DNS name that starts with the node's name and the cluster's, and
  IP addresses a node may have (`kurnik.network.nodePrefixes`, written by
  the operator: the node pool without the cluster's API endpoint and
  LoadBalancer addresses, so no node gets a certificate that clients
  would take for the API server's); it never denies. It does not tie an
  address to the node that asks: a node can get a certificate for another
  node's address, which metrics-server and the collector's kubelet jobs
  trust; the collector checks the API server by its name
  (`kubernetes.default.svc`), which no node can get. The operator keeps
  `nodePrefixes` current when the tenant's addresses change; removing
  addresses that running nodes still have stops their next certificate
  renewal, so take nodes off an address range before removing it. A pool
  that does not parse leaves the old prefixes and a Warning event
  `InvalidNetwork` on each cluster. A
  new control-plane node waits for its certificate (the control plane
  provider reaches etcd through the kubelet). The collector and metrics-server
  verify kubelets against the cluster CA.
- metrics-server (spec section 9, for `kubectl top` and autoscaling) is a
  separate add-on of the same set, not part of this collector.
- Images (pinned): `prom/prometheus:v3.17.0`,
  `prom/node-exporter:v1.13.1`,
  `registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.21.0`, and
  for the metrics-server add-on `registry.k8s.io/metrics-server/metrics-server:v0.9.2`
  and for the approver `ghcr.io/postfinance/kubelet-csr-approver:v1.2.16`,
  with their charts. The offline bundle must carry them.

## 6. Data of a deleted tenant

While managed monitoring is installed (namespace `kurnik-monitoring`), every
Tenant carries the finalizer `kurnik.run/monitoring-data`. When a Tenant is
deleted, its limits leave the runtime configuration (section 2), except the
networks its webhooks may not reach, and the operator deletes its Alertmanager
configuration (section 7b), so no alert is sent any more. Once its
clusters are gone (the finalizer `kurnik.run/proxmox-cleanup` is removed),
the operator deletes every gateway credential of the tenant, of any role,
and waits 30 seconds for the gateways to drop them, so nothing writes any
more. Then, from the platform (operator flag `--mimir-url`, never through
the gateway), with the tenant's id, it:

1. deletes each of its rule namespaces (`DELETE
   /prometheus/config/v1/rules/<namespace>`), `kurnik-platform` included
   through the protection override header;
2. deletes its Alertmanager configuration (`DELETE /api/v1/alerts`);
3. marks its blocks for deletion (`POST /compactor/delete_tenant`); the
   compactor deletes them at its next cleanup, and also the blocks the
   ingesters upload later from what they still held, as long as the mark
   exists (Mimir keeps it for its tenant cleanup delay, 6 hours by
   default, after the last block is gone; the ingesters upload within
   about 3 hours of the last write).

Only then does it remove the finalizer; until Mimir answers, the Tenant
stays and the event `MonitoringDataNotDeleted` says why. A 404 counts as
done, so the steps can be repeated. The deletion mark stays: the tenant id
carries the Tenant's UID, so a new Tenant of the same name gets a new id.
Without monitoring installed the finalizer is not added, and a finalizer
left from an earlier install is removed without a call. A Tenant deleted
before the operator added the finalizer (a finalizer cannot be added to an
object being deleted) keeps its data in Mimir; the operator adds it on the
Tenant's first reconcile, so this needs a deletion within moments of the
creation or of installing monitoring.

## 7. Default alerts

The operator keeps one rule group of default alerts,
[`internal/monitoring/platform-rules.yaml`](../../internal/monitoring/platform-rules.yaml),
in the rule namespace `kurnik-platform` of every tenant whose monitoring is
on. Mimir protects that namespace (`ruler_protected_namespaces`): tenants
read it but cannot change it, and the gateway drops the override header.
The operator writes it directly at Mimir, again every hour (a Mimir moved
to another object store gets it back), and deletes the groups of earlier
versions there: the group's name carries a version (`kurnik-default-v4`),
raised whenever its rules change. If Mimir does not take it, the operator
tries again every minute, so the alerts can be missing for a few minutes
after `kurnik restore`, which starts Mimir empty.

The alerts use series of the collector of section 5 and keep its
`cluster` label: a scrape target down, a node not Ready, a node filesystem
or memory nearly full, a container restarting, a volume claim nearly full.
With the operator's series of section 7a: 90% or more of vCPUs, memory
or disk reserved (`KurnikQuotaNearlyUsed`; not the number of clusters), a
cluster with a pending refusal for 10 minutes (`KurnikClusterRefused`), a
node pool at its autoscaling maximum (above 0) for 30 minutes
(`KurnikNodePoolAtMaximum`), a cluster's Proxmox cloud or CSI controller
unavailable for 10 minutes (`KurnikClusterControllerDown`), machines not
running 30 minutes after they were created, or older machines out of
Running, for 5 minutes (`KurnikMachinesNotRunning`; the classes replace
machines rather than update them in place, so an older machine out of
Running has failed), machines deleting for over an hour
(`KurnikMachinesNotDeleted`), a cluster whose last scheduled etcd backup is
older than twice its interval (`KurnikEtcdBackupOverdue`), backups at 90% of
their quota (`KurnikEtcdBackupQuotaNearlyUsed`), and those series
missing for 15 minutes (`KurnikPlatformMetricsMissing`). promtool unit tests in
`internal/monitoring/platform-rules-test.yaml` run in CI.
They are sent to the tenant's `AlertReceiver`s (section 7b), and shown where
alerts are read: in the web console, on the pages of the tenant and of the
cluster, and in the read API (section 8). The console has a title of its own for
each default alert (`console/src/components/Alerts.tsx`), so a new one gets a
title there too. A tenant
whose monitoring is turned off (`activeSeries: 0`) has the namespace
deleted. The group counts against the tenant's rule group limit
(`ruler_max_rule_groups_per_tenant`, 100): a tenant at its limit keeps the
platform's group out, which the event `PlatformRulesNotSet` on the Tenant
reports. Old versions are deleted before the new one is written, so a
version change needs no spare slot.

## 7a. What the platform reports into a tenant's metrics

Some facts only the management cluster knows. Every minute the elected
operator writes them, as gauges, into each tenant's metrics whose
monitoring is on, directly at Mimir's OTLP endpoint (`job` label
`kurnik-platform`):

| Series | Labels | Value |
| --- | --- | --- |
| `kurnik_tenant_quota` | `resource` (`vcpus`, `memory_gib`, `disk_gib`, `clusters`) | the tenant's quota |
| `kurnik_tenant_reserved` | `resource` | what granted clusters reserve (`status.usage.reserved`) |
| `kurnik_cluster_refused` | `cluster`, `reason` | 1 while the cluster has a pending refusal |
| `kurnik_pool_replicas` | `cluster`, `pool` | the node pool's replicas |
| `kurnik_pool_max_replicas` | `cluster`, `pool` | the pool's autoscaling maximum, when it has one |
| `kurnik_cluster_controller_available` | `cluster`, `component` (`ccm`, `csi`) | 1 while the Proxmox controller the operator runs for the cluster has an available replica |
| `kurnik_cluster_machines` | `cluster`, `phase` | the cluster's machines in that phase (`Pending` when none is set) |
| `kurnik_cluster_machines_stuck` | `cluster`, `state` (`starting`, `deleting`) | machines not running more than 30 minutes after creation; machines deleting for over an hour |
| `kurnik_tenant_etcd_backup_bytes`, `kurnik_tenant_etcd_backup_quota_bytes` | none | what the tenant's etcd backups take, and may take ([decision 0039](../decisions/0039-workload-etcd-backup.md)) |
| `kurnik_cluster_etcd_backup_overdue` | `cluster` | 1 while the last scheduled backup is older than twice the interval; no series for a cluster without backups |

They are 10 series per tenant, one per refused cluster, up to two per
pool, two per cluster for its controllers, one per cluster for its backup,
two per cluster for stuck machines and one per cluster and machine phase, and count against the tenant's series quota; a write Mimir refuses
in part is logged. Pushed gauges carry no staleness marker: a value that
stops (a refusal that clears, a deleted pool) still counts for Mimir's
lookback of 5 minutes, so its alert resolves that much later. The
tenant can write series of the same names with another `job`; the
default alerts read only `job="kurnik-platform"`. A tenant could also
write under that job (its own metrics are its own), which can only
mislead itself.

"Available" means the controller's Deployment has an available replica:
the process runs, which does not prove it works (the controllers have no
readiness check). A cluster whose CSI controller the operator holds back
(event `PlaceholderBlocked`) has no csi series and no alert.

Metrics the hosted control planes and the cluster autoscaler expose come
here too once they run in the management cluster (decision 0031); neither
does yet.

## 7b. Where alerts are sent

[Decision 0047](../decisions/0047-tenants-choose-alert-receivers.md). An
`AlertReceiver` (`kurnik.run/v1alpha1`) in the tenant's namespace is one
destination. The tenant's owners make, change and delete it.

| Field | Meaning |
| --- | --- |
| `spec.minSeverity` | `warning` (default) for every alert, `critical` for critical ones only |
| `spec.email.to` | 1 to 10 plain addresses |
| `spec.webhook.url` | an https address; often a password |
| `spec.webhook.format` | `slack`, or `json` for Alertmanager's webhook format, at most 100 alerts in one message |
| `status.conditions` | `Ready`; `TestDelivered`, for the last test alert |
| `status.usedGeneration` | the `metadata.generation` with which alerts are sent now; 0 for none |
| `status.lastTest` | the value of `kurnik.run/test-alert` that the last finished test was asked for with |

Exactly one of `email` and `webhook` is set. The webhook
`alert-receiver.kurnik.run` refuses the first three reasons below, with the
reason in brackets; the condition `Ready` has them when the settings change
later.

| Reason | Meaning |
| --- | --- |
| `TooManyAlertReceivers` | a tenant has at most 10; the oldest are used |
| `MailServerMissing` | e-mail, and the installation has no mail server |
| `WebhookAddressNotAllowed` | not https, or an IP address that webhooks may not reach |
| `MonitoringOff` | monitoring is not installed, or the tenant has no quota of metrics |
| `AddressCheckNotReady` | a new or changed webhook, before the tenant's limits have every blocked network (the Proxmox hosts' addresses may not be read yet) |
| `AlertingSettingsInvalid` | the Secret below has a mistake, which only the operator's log names; what Mimir has stays, and no receiver is made or changed. Networks of a `webhookAllow` that parses stay allowed |
| `NotWritten` | Mimir did not take the configuration; again every minute |

`Ready` says that the receiver is in Mimir's configuration, not that a message
arrived.

**Test alert.** A new value of the annotation `kurnik.run/test-alert` (at best
the time) asks for one. The operator sends the alert `KurnikTestAlert` with the
label `kurnik_receiver` to the tenant's Alertmanager, whose first route gives it
to that receiver only. `TestDelivered` is `Unknown` (`Waiting`, then `Sending`)
until the test ends with `lastTest` set and one of:

| Status, reason | Meaning |
| --- | --- |
| `True`, `Delivered` | the mail server or the webhook took the message |
| `False`, `NotDelivered` | every try failed for 20 seconds, or nothing was sent in 90 |
| `False`, `NotReady` | the receiver is not in use, nothing was sent |

A test waits while the receiver is not Ready for `AddressCheckNotReady` or
`NotWritten`. A change of the receiver starts it again; taking the annotation
away ends it without a result. Its value has at most 64 characters
(`[TestAlertInvalid]`). The result comes from Mimir's counters
(`cortex_alertmanager_notification_requests_total` and `_failed_total`), which
are per tenant and kind of receiver (e-mail, Slack, JSON), not per receiver. So a
tenant has one test at a time. The next one starts at the earliest a minute after
the last one started, or two when that was not delivered, as Alertmanager still
tries it; a receiver deleted and made again waits as well. A real alert that goes to another
receiver of the same kind during the test can be taken for it.

**Settings.** Secret `kurnik-alerting` in `kurnik-system`, written by
`kurnik init`; every key is optional.

| Key | Meaning |
| --- | --- |
| `smtpHost` | `host:port` of the mail server; without it there is none. Port 465 is TLS from the start, any other is STARTTLS |
| `smtpFrom` | the sender, a plain address; needed with `smtpHost` |
| `smtpUsername`, `smtpPassword` | both or neither |
| `smtpInsecure` | `true` sends without TLS; not together with a user |
| `webhookAllow` | networks, separated by commas, that webhooks may reach although they are private |

**Configuration.** The operator writes the tenant's Alertmanager configuration
at Mimir (`POST /api/v1/alerts`), again every hour, and deletes it when the
tenant has no usable receiver, no quota of metrics, or is being deleted. It holds the mail server's password, so no
credential of the gateway has that path. Every receiver gets all firing alerts
of the tenant in one message: 30 seconds after the first one fires, then at
most every 5 minutes when something changed, and again after 12 hours. Alerts
that ended are in the message too.

**Addresses.** Mimir checks each address that a webhook connects to, after
resolving its name and also after a redirect. The operator writes the blocked
networks into each tenant's limits (section 2,
`alertmanager_receivers_firewall_block_cidr_networks`): the private networks
without what `webhookAllow` has, and always loopback, link-local, multicast
and translated addresses, the Proxmox hosts
(`ProxmoxEnvironment.status.hostAddresses`), the management cluster's nodes,
pods and Services, the gateway's address and every tenant's subnets. A change
reaches Mimir in about a minute, one of the Services' networks in about ten.
Every tenant has these in its limits, also without a quota or while it is being
deleted. Before the operator wrote them, Mimir's own defaults block the private
networks. Not in the list are the site's own S3 store, a virtual address of the
management cluster's API, pod networks that the nodes do not report (some
settings of Cilium), and Services before Kubernetes 1.33: do not allow a
network that has one of them unless its access control suffices. Mimir does
not check mail; the mail server comes only from the Secret.

## 8. Read API

Tenant members read their metrics through the Kubernetes API of the
management cluster, with their own credentials, so the console needs no
credential of its own (console contract, principle 1):

    GET /apis/monitoring.kurnik.run/v1alpha1/tenants/<tenant>/prometheus/api/v1/<read>

where `<read>` is one of `query`, `query_range`, `query_exemplars`,
`series`, `labels`, `label/<name>/values`, `metadata`, `rules`, `alerts`,
`status/buildinfo`, with the Prometheus HTTP API's query parameters. The
answer is the Prometheus API's JSON; a refusal is a Kubernetes `Status`.

- The monitoring gateway serves it as an aggregated API
  (`APIService v1alpha1.monitoring.kurnik.run`, Service
  `kurnik-monitoring-api`, port 8444 of the gateway pods, serving
  certificate from cert-manager, which injects its CA into the APIService).
- The API server authenticates the caller and authorizes `get` on the
  resource `tenants/prometheus` of group `monitoring.kurnik.run`, with the
  Tenant's name as resource name, before it forwards the request. The
  operator grants it to the Tenant's owners (ClusterRole and binding
  `kurnik:tenant-metrics-reader:<tenant>`, owned by the Tenant).
  Administrators have it through `*`.
- The gateway answers only requests that carry the API server's
  front-proxy client certificate with one of its allowed names (CA, allowed
  names and the names of the caller headers from ConfigMap
  `kube-system/extension-apiserver-authentication`, reread every minute).
  A cluster whose front proxy has no allowed names gets no read API (every
  request is refused and the gateway logs why), because then any
  certificate of that CA would pass, and some clusters sign user
  certificates with it. Until the settings are read, the read API refuses
  requests; writes are not affected.
- It then authorizes the caller the API server names (user, groups,
  extra) again with a SubjectAccessReview for the same `get`; a refusal is
  a 403 that names the permission missing. This is defence in depth
  against a gap in the API server's own authorization of the aggregated
  path, not against a holder of the front-proxy key (who can name any
  user or group): that key stays on the control-plane nodes. Answers are
  kept for 10 seconds per caller (user, groups, extra) and tenant, as the
  Kubernetes delegating authorizer does, so a grant taken away stops
  working, and a new grant starts working, within 10 seconds; failed
  reviews are not kept, and reads that arrive together share one review.
- Only `GET`, only the paths above. It looks the Tenant up in a cache for
  its UID and sends Mimir nothing of the caller's but the query, with the
  tenant id of section 1. A Tenant that does not exist or has monitoring
  off is a 404. Internal errors are logged, not returned.
- An aggregated API that does not answer makes the API server's discovery
  incomplete, which can hold up namespace deletion in the management
  cluster. The gateway runs two replicas spread over nodes, with a
  PodDisruptionBudget of one; removing managed monitoring by hand must
  delete the APIService first (user docs: quickstart, "Removing it").
