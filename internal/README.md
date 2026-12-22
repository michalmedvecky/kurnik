# internal

Code of the tenant operator (team 2; the Proxmox client is shared with
team 3).

| Package | Contents |
| --- | --- |
| `proxmox` | A small Proxmox API client. Every change goes through `Guard`, which refuses anything outside the installation's prefix, VMID range, SDN zone and storages. `tenant.go` creates and deletes what a tenant has on Proxmox; `volumes.go` deletes a cluster's CSI volumes. |
| `controller` | Reconcilers. `environment` checks the platform token; `tenant` builds a tenant on Proxmox and in the management cluster; `cluster-grant` checks quota, claims addresses and writes the `kurnik` class variable before it unpauses a Cluster; `cluster-controllers` runs the Proxmox cloud controller and CSI controller of each cluster in the management cluster and deletes the cluster's volumes when it goes; `address-handover` moves `LoadBalancer` addresses off a worker before its drain (class `standard-v0.3.1` and newer); `cluster-autoscaler` runs the autoscaler of each cluster that has a pool with bounds and writes those pools' capacity (decision 0035); `monitoring-limits` writes every tenant's metrics quota into the runtime configuration of the metrics backend (decision 0031); `monitoring-credentials` issues each cluster a write token for the monitoring gateway and revokes it; `monitoring-data` keeps the platform's default alerts in each tenant's Mimir and deletes a removed tenant's metrics, rules and alerting configuration there. |
| `monitoring` | The monitoring gateway in front of Mimir: token to tenant, path allow-list per role (contract `dev-docs/contracts/monitoring.md`); the platform's own Mimir client, which deletes a tenant. |
| `objectstore` | A small S3 client, for `kurnik backup` and the operator. |
| `etcdsnapshot` | Takes a snapshot of a workload cluster's etcd through its API server (decision 0039). |
| `webhook` | Admission: every new Cluster in a tenant namespace is paused and stripped of platform values until the operator grants it; clusters without the platform's managed topology, growth past the quota, worker pools outside a topology and credential references into another namespace are refused. See [webhook/README.md](webhook/README.md). |

Unit tests run with `make test`; the guard has a table test of what it
allows and refuses.
