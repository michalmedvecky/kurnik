# 0029 The tenants' VM firewalls close the Proxmox hosts

Status: accepted; amended 2026-12-17 by the product owner from the management ports to all
traffic, with exceptions the administrator lists. Replaces item 2 of [0023](0023-tenant-isolation-after-poc.md) (a host firewall
rule as an installation requirement, and a check in `kurnik init`).

## Context

A tenant's vnet gateway is an address of a Proxmox node, and a node also routes for every SDN
subnet. So a tenant's VM, and every pod on it, reaches the node's API (8006), SSH (22) and SPICE
proxy (3128) on the gateway, on the node's own addresses and on the gateways of other vnets.
Decision 0023 made blocking this the site's job, with a host firewall rule, and asked `kurnik init`
to warn when it is open. But kurnik already writes a firewall on every tenant VM (0023 item 1),
and the site's node firewall is often off or not kurnik's to change.

## Decision

- kurnik keeps an ipset `<prefix>_proxmox` with every address of the Proxmox hosts:
  - each node's address from `/cluster/status`;
  - the interface addresses of every node that is online;
  - the gateway of every SDN subnet;
  - `fe80::/10`: hosts hold IPv6 link-local addresses on every interface, which Proxmox does not
    list;
  - the addresses that the environment's endpoint URLs resolve to, from the management cluster.

  The tenant operator rewrites it on every tenant reconcile, at least every 10 minutes.
- Each tenant's security group ends with `OUT DROP` to `+<prefix>_proxmox`, every protocol and
  port, as the specification says (a tenant cannot reach the Proxmox hosts). Every tenant VM
  carries the group, so pods are covered too: their traffic leaves through the VM.
- Exceptions are configuration: `ProxmoxEnvironment.spec.hostAccess` lists protocols (`tcp`,
  `udp`, `icmp` for IPv4, `icmpv6`) and up to 15 ports each. The operator writes an `OUT ACCEPT` to `+<prefix>_proxmox` for each,
  ahead of the drop, in every tenant's group, and rewrites the groups when the list changes. It
  is empty by default. Tenant owners cannot change it.
- No host firewall rule is required of the site, and `kurnik init` checks nothing about it.
- The end-to-end test probes the API endpoint and the tenant's gateway from a pod and fails if
  either answers.

## Consequences

- A service that tenant VMs use on a host stops working until `hostAccess` allows it: DNS when a
  host is the DNS server, DHCP or NTP on a gateway, NFS or Ceph on a host address. kurnik's own
  defaults use none of them (addresses are static, DNS servers are named in the environment).
- An exception opens that port on every host address, for every tenant: it cannot name one host.
- When a tenant's DNS servers are host addresses and `hostAccess` does not open UDP port 53, the
  tenant reports `DNSReachable=False` with reason `DNSServerOnProxmoxHost`.
- The specification allows a tenant "the tenant's gateway". We read that as routing through it:
  where a Proxmox host holds the gateway, the tenant's VMs route through it but cannot reach the
  gateway address itself (no ping, no service on it).
- Endpoint addresses are closed on every port. If an endpoint URL names a load balancer or proxy
  that also serves something tenant VMs need, that needs a `hostAccess` entry, or another address.
- IPv6 neighbour discovery to the hosts' link-local addresses keeps working because the Proxmox VM
  firewall accepts NDP (and DHCP) ahead of the group's rules unless the VM options turn them off;
  kurnik leaves those options unset. Other link-local traffic between a tenant's own VMs is
  dropped too; kurnik's defaults use none.
- The end-to-end test probes HTTP on the endpoint and the gateway, and pings the gateway: closed,
  opened by a `hostAccess` entry, closed again when the entry goes.
- An address in front of the API that is not on a node, such as a load balancer, is covered only
  when an endpoint URL names it. Addresses a host gets at runtime (DHCP, SLAAC, `post-up`, a
  routing daemon's loopback) are not listed by Proxmox and are not covered. Endpoint names are
  resolved in the management cluster; a tenant VM may get other answers (split-horizon DNS).
- A node that goes offline drops its interface addresses from the set until it is back; its
  cluster address stays.
- A node that comes online after the last reconcile is covered when the tenants next reconcile, up
  to 10 minutes later. Its cluster address is covered from the start.
- The rule relies on the datacenter firewall being on, as tenant isolation already does.
- Gateways of other vnets are in the set even where the gateway is a router outside Proxmox (a
  VLAN zone). Tenant VMs then cannot reach that router's own address either (traffic routed
  through it is not affected). If that router is also a DNS server or similar for tenant VMs,
  `hostAccess` must allow it.
- Reading the addresses needs every online node's interfaces and every endpoint name to resolve.
  While one of them fails, every tenant reports `NetworkReady=False` with reason `FirewallError`;
  the set and rules already written stay in place, so nothing opens.
- The set must hold a host address other than `fe80::/10`, or the tenant fails the same way.
- When the management cluster becomes a system tenant (decision 0012), its VMs must not carry this
  rule: CAPMOX, the CSI plugin and the cloud controller run there and need the API.
- Addresses a host gets at runtime are still not covered (see above); the rest of what the
  specification asks is met.
