# 0043 MetalLB announces LoadBalancer addresses

Status: accepted. Decided by the product owner on 2026-12-23.

## Context

A node announces a `LoadBalancer` address with Cilium only while it can renew a lease in the cluster's
API. While the API is away, during a restore of etcd or when a single control-plane node is down, the address
goes silent although the application runs (issue 197).
[Proposal 0008](../proposals/0008-address-without-api.md) has the options and the measurements.

## Decision

- **From `standard-v0.8.0` and `hosted-v0.4.0` on, MetalLB announces the addresses** (layer 2). Its nodes
  agree among themselves who answers. Released classes stay as they are; clusters of class `standard` get
  it by a class move, hosted clusters, which cannot move, when they are made anew.
- **Cilium still hands the addresses out** (LB IPAM). So no address changes in a move, and only MetalLB's
  speaker is installed, not its controller: two controllers would write the same field of a Service.
- **The speakers have a namespace of their own,** `metallb-system`, exempt from Pod Security `baseline`,
  because they use the node's network and MetalLB may read every Secret beside it.
- **In a move, Cilium stops only when MetalLB runs on every worker.** The chart `kurnik-loadbalancer` checks
  that before it takes Cilium's policy away; the add-on provider tries again until then. Both may answer for a
  moment. That does no harm: the old node still takes the traffic, as before.
- **A new worker announces nothing until its network works.** MetalLB hands an address to a worker as soon as
  its speaker runs there; in CI the address was then silent for up to 8.5 seconds. So the operator gives a
  worker's Machine the label `node.cluster.x-k8s.io/kurnik-settled` when its node has been `Ready` for 45
  seconds, or at once when no other worker can announce. Cluster API copies it to the node, and only nodes that
  have it announce. It needs no new rights: the operator labels leaving Machines in the same way.
  - *Since issue #261* the operator also asks Cilium. On a busy host its programs were on the network device
    only 100 to 140 seconds after the node was `Ready`, and the address was silent for 76 seconds. The API does
    not show this, but Cilium's agent opens its health port (4240, `/hello`) only after that step, so the
    operator asks there through the API server's node proxy, with the kubeconfig it already uses. After 4
    minutes without an answer the worker announces anyway, and a leaving worker waits up to 5 minutes for it.

## Consequences

- The node of an address is fixed by a hash of the nodes and the address, not by who had it. So when a
  worker joins, some addresses move to it, and connections open through them break. With Cilium an address
  stayed until its node went.
- While the operator is down, a new worker announces nothing. Workers that already do go on.
- A worker that restarts keeps its label, so it can take its addresses back before its network works. In CI the
  address was silent for 10 seconds, and 4 more when the worker was back.
- An address without a ready pod behind it is not announced. Clients time out instead of being refused.
- One more component in each cluster: about 20 to 70 MiB of memory on each node, also on
  control-plane nodes, which announce nothing.
- When the workers of a cluster cannot reach each other, more than one may answer for the same address.
- A Service with the load balancer class `io.cilium/l2-announcer` is not announced any more.
- Cilium's setting `l2announcements` stays on without a policy, because a change of it restarts the agents in
  a move, before MetalLB has taken over. A later release may turn it off.
- **MetalLB is installed from our own manifest, not from its chart.** The chart always registers a webhook that
  only MetalLB's controller answers, and has no value to leave it out. When the API server's call
  to it hangs instead of being refused, which we take to happen while the cluster's network is still starting,
  the requests for the address pool and its announcement time out. A bug in the
  Helm client of the add-on provider v0.6.6 loses that error (client-go before v0.37.0), so the release counts
  as installed, nothing tries again, and the cluster never announces an address. In CI some new clusters stayed like that; dropping the
  calls to the webhook on a local API server does the same every time. The manifest is what the chart makes for the
  speakers, without the CRDs' schemas and the conversion webhook of `BGPPeer`; the speakers do not start unless
  both versions of it are served. A new version of MetalLB means comparing it with the chart again.
- Nothing checks MetalLB's objects. A cluster's administrator who makes some by hand gets no early warning of
  mistakes, and no defaults.
