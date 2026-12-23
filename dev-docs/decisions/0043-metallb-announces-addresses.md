# 0043 MetalLB announces LoadBalancer addresses

Status: accepted. Decided by the product owner on 2026-12-23.

## Context

A node announces a `LoadBalancer` address with Cilium only while it can renew a lease in the cluster's
API. While the API is away, during a restore of etcd or when a single control-plane node is down, the address
goes silent although the application runs (issue 197).
[Proposal 0008](../proposals/0008-address-without-api.md) has the options and the measurements.

## Decision

- **From `standard-v0.8.0` and `hosted-v0.4.0` on, MetalLB announces the addresses** (layer 2). Its nodes
  agree among themselves who answers. Released classes stay as they are; clusters get it by a class move.
- **Cilium still hands the addresses out** (LB IPAM). So no address changes in a move, and only MetalLB's
  speaker is installed, not its controller: two controllers would write the same field of a Service.
- **The speakers have a namespace of their own,** `metallb-system`, exempt from Pod Security `baseline`,
  because they use the node's network and MetalLB may read every Secret beside it.
- **In a move, Cilium stops only when MetalLB runs on every worker.** The chart `kurnik-loadbalancer` checks
  that before it takes Cilium's policy away; the add-on provider tries again until then. Both may answer for a
  moment. That does no harm: the old node still takes the traffic, as before.
- **A new worker announces nothing until its network works:** it joins with the taint
  `node.cilium.io/agent-not-ready`, which Cilium's operator removes.

## Consequences

- One more component in each cluster: about 20 to 70 MiB of memory on each worker.
- When the workers of a cluster cannot reach each other, more than one may answer for the same address.
- A Service with the load balancer class `io.cilium/l2-announcer` is not announced any more.
- Cilium's setting `l2announcements` stays on without a policy, because a change of it restarts the agents in
  a move, before MetalLB has taken over. A later release may turn it off.
- MetalLB's validating webhook has no server without the controller, so it is set to be ignored. A cluster's
  administrator who makes MetalLB objects by hand gets no early warning of mistakes.
