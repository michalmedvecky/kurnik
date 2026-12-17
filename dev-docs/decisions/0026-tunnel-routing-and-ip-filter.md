# 0026 Tunnel routing by default, with the Proxmox IP filter

Status: accepted. The product owner chose this on 2026-12-16 (option A); it changes spec section 7.

## Context

Decision 0023 isolates tenants with the Proxmox VE firewall: a security group per tenant that
drops traffic from other tenant subnets. The rules look at source addresses, and a tenant
controls its own nodes, so a node can send packets with a forged source address, one way, to
another tenant's nodes. Proxmox's IP filter (`ipfilter` and the VM ipset `ipfilter-net0`)
stops that by letting a VM send only from listed addresses.

With Cilium in native routing mode, which the class used, pods send from pod addresses
(`10.244.0.0/16` in every cluster). Those addresses leave the node, so an IP filter holding a
node to its tenant's subnet drops pod traffic between nodes; it was proven on the lab. Listing the
pod range would not help: it is the same in every tenant, so it would let a tenant forge
another tenant's pod addresses.

## Decision

- Cilium runs in **tunnel mode (VXLAN)** by default. Pod traffic between nodes is wrapped in
  packets from the node's own address, and traffic leaving the cluster is masqueraded to it.
- Every node VM of a tunnel cluster has `ipfilter` on and `ipfilter-net0` holding the tenant's
  subnet. Node, API server and load balancer addresses all come from that subnet.
- **Native routing stays a class variable**, `nativeRouting` (default false). A cluster with it
  gets no IP filter. The admission webhook refuses it with `[NativeRoutingNotAllowed]` unless
  an admin has set the annotation `kurnik.run/allow-native-routing: "true"` on the `Tenant`,
  which tenant owners cannot change. A cluster that already routes natively keeps doing so when
  the annotation is removed. Outside a tenant namespace the admin decides alone.
- The operator reads the variable when it writes a VM's firewall and watches Clusters, so a
  switch of routing mode turns the filter on or off within seconds.

## Consequences

- A tunnel inside a tunnel on Proxmox SDN VXLAN zones: about 50 more bytes per packet and some
  throughput. Cilium takes its MTU from the node's interface, so nothing needs to be set.
- A tenant allowed native routing can forge source addresses towards other tenants, one way.
  The admin accepts that for the tenant by setting the annotation; the docs say so.
- Switching a running cluster between the modes interrupts pod traffic between nodes until
  Cilium has restarted on every node, a minute or two.
