# Proposal 0003: building the class `hosted`

Status: **accepted** by the product owner on 2026-12-22: option A, and the quota amount of
[decision 0037](../decisions/0037-hosted-endpoints-and-quota.md). Issue
[159](https://github.com/michalmedvecky/kurnik/issues/159) (work packages W13, W14).

Hosted control planes are decided ([0003](../decisions/0003-hosted-control-planes-kamaji.md), spec
section 4a) and spike [S6](../spikes/reports/s6-2026-12-21.md) passed. This proposal says how to build the
class, and asks one question that blocks most of it: how nodes reach the API servers while the
management cluster runs in kind.

## 1. The question: where an API server is reached

[Decision 0017](../decisions/0017-addresses-by-claim.md) gives each hosted cluster an address of its own,
served by Cilium in the management cluster. That needs a management cluster on Proxmox (W21), whose
nodes sit in the management network. Today, and in the appliance, the management cluster is kind on
one VM: its nodes are containers on a Docker bridge, and nothing in there can announce an address on the
network outside. S6 stood in for it with iptables rules on the host.

| Option | What it means |
| --- | --- |
| **A. Two ports per cluster on the management host's address** | Kamaji exposes the API server and Konnectivity as node ports, and kind publishes a fixed range of them on the host, as it does today for the monitoring gateway (30443). No new addresses and no change to the host's network. The endpoint is `https://<management host>:<port>`. The range is fixed when kind is created: an existing installation gets it by `kurnik backup` and `kurnik restore`, which make a new kind |
| B. An address per cluster on the host | As decided, but something with root on the management host has to add addresses and forward them. Possible in the appliance, a new privileged part in every other installation |
| C. Wait for the management cluster on Proxmox | Nothing temporary. `hosted` then comes after W21, which has not been started |

**Recommendation: A now, decision 0017 once the management cluster runs on Proxmox.** It is the smallest
step that gives small sites clusters without control-plane VMs. Its price must be said in the docs: one
VM then carries every hosted API server, so a reboot of it stops them all (running workloads go on).
A hosted cluster keeps the endpoint it was made with, so clusters made under A are not moved to an address
of their own later; they stay on their port or are created again.

A changes spec sections 4a and 7 and decision 0017, and lets tenant networks reach those ports of the
management host. Hence the question.

**Option A was tried** on nested Proxmox the same day (check run
[157259797817](https://github.com/michalmedvecky/kurnik/runs/157259797817), branch
`claude/spike-hosted-ports`, Kamaji 26.12.4-edge, its provider v0.22.0; the branch is not merged):

| What | Result |
| --- | --- |
| Control plane at `192.0.2.1:31000`, Konnectivity at `:31001`, both published by kind | initialized 20 s after apply, `Cluster` `Available=True` |
| A CAPMOX worker in a tenant's network joins | `Ready` 128 s after apply, a second one 91 s after scaling |
| `kubectl logs`, `exec`, an aggregated API | work |
| kind's node restarted | the hosted API answered again after 86 s |

The API's port is `Cluster.spec.clusterNetwork.apiServerPort`, Konnectivity's is
`addons.konnectivity.server.port`, and `network.serviceAddress` is the address given to the nodes. As in
S6 the cluster was not a tenant's: the tenant firewall on the worker, the narrow token and kurnik's
webhooks were not part of the trial.

## 2. What does not depend on the answer

| Part | Design |
| --- | --- |
| Kamaji in the installation | `kurnik init --hosted` installs Kamaji and its provider, pinned by digest, telemetry off (it is on by default), with memory limits. Off by default until the class passes the suite, so nobody else pays for it |
| kurnik's webhooks | Kamaji's provider (`kamaji-system`) is exempt like the other providers: it writes `ProxmoxCluster`, and must not stop while the operator is down (S6, point 2) |
| Datastore | One etcd per cluster in the tenant's namespace, made by the operator, with its own certificates and a Kamaji `DataStore`. One member on a one-node management cluster, three when it has three nodes. A member per node is what makes three worth their memory |
| Backup | `kurnik backup` covers the management cluster's own etcd, not volumes. It takes a snapshot of each hosted datastore into the same encrypted archive, and `kurnik restore` puts them back before Kamaji starts. Without this a restored installation has hosted clusters without their data, so the class does not leave draft without it |
| The class | `hosted-v0.1.0`: `KamajiControlPlaneTemplate`, workers and variables as in `standard` (OIDC, sizes, node OS), two replicas, requests and limits on every container (Kamaji sets none), Konnectivity and CoreDNS from Kamaji, the add-on set of `standard` |
| Controllers | The cloud controller, CSI controller, volume guard and autoscaler already run in the tenant's namespace; they only need the new endpoint |
| Isolation (W14) | See section 3; ships together with the class, not after it |
| Quota | `worstCase` counts control-plane VMs for every class today; for this class it counts the fixed amount of [issue 92](https://github.com/michalmedvecky/kurnik/issues/92) and no VMs |

Add-ons must retry when they are refused at first: Kamaji's administrator gets its rights some seconds
after the control plane reports itself ready (spike S7).

## 3. A tenant's API server inside the management cluster

With the other classes everything a tenant controls runs in its own network. Here an API server that takes
the tenant's orders runs in the pod network of the management cluster. Its administrator can make it
open connections: admission webhooks with a URL, aggregated APIs, `kubectl proxy` to a node or pod. So:

The trial showed that this is real. Without policies the pod of the hosted API server reached the
management cluster's API, the operator's webhook and the Proxmox API, and a webhook with a URL, made by
the hosted cluster's administrator, made its API server connect to the operator. With the policies below
all of these were blocked, in kind's own network, while the cluster went on working and took another
worker. Credentials still guard each of those services; the policies take away the way there.

- a network policy on the control plane's pods: in, only the API and Konnectivity ports; out, only its
  etcd and DNS (tried with the shared etcd Kamaji installs, not with one per cluster). Everything else goes through Konnectivity into the tenant's network;
- the same on its etcd: in, only from that control plane (not tried);
- no service account token in these pods (Kamaji uses the namespace's `default` account and does not turn
  the token off), Pod Security `restricted` where Kamaji's pods allow it;
- limits on memory and CPU, so one tenant's API server cannot starve the others or the operator.

To be proven by the suite, as the probes for the other classes are: from a hosted cluster with
`cluster-admin`, try to reach the management API, the operator, another tenant's control plane and etcd,
and the monitoring store.

## 4. Order of work

1. Done: the trial of option A and of the policies (sections 1 and 3).
2. `kurnik init --hosted`, the webhook exemption, upgrade of an installation without it.
3. The datastore per cluster, with its backup and restore.
4. The class, its quota amount, and the policies; the lab suite runs a hosted cluster beside the
   standard one.
5. Upgrade of the Kubernetes version, loss of a control-plane pod, load; the numbers go to
   [issue 159](https://github.com/michalmedvecky/kurnik/issues/159).

Memory in CI is the limit to watch: S6 measured about 0.75 GB per idle control plane with two replicas,
on a runner that already carries kurnik, monitoring and two nodes. The trial ran without monitoring.

## 5. Decisions

Both decided on 2026-12-22 ([0037](../decisions/0037-hosted-endpoints-and-quota.md)): ports on the management
host while the management cluster is kind, and 1 vCPU, 2 GiB and 10 GiB of quota per hosted cluster.
