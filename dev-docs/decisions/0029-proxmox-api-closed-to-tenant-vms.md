# 0029 The tenants' VM firewalls close the Proxmox hosts' management ports

Status: accepted. Replaces item 2 of [0023](0023-tenant-isolation-after-poc.md) (a host firewall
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
- Each tenant's security group adds a rule after its inbound rules: `OUT DROP` TCP to
  `+<prefix>_proxmox` on ports 22, 3128, 8006 and the port of each endpoint URL (443 when the URL
  names none). Every tenant VM carries the group, so pods are
  covered too: their traffic leaves through the VM.
- No host firewall rule is required of the site, and `kurnik init` checks nothing about it.
- The end-to-end test probes the API endpoint and the tenant's gateway from a pod and fails if
  either answers.

## Consequences

- Other services on the hosts stay reachable from tenant VMs, for example DNS or DHCP on a
  gateway, and NFS or Ceph on a storage network that a VM can route to. Closing them is the site's
  network design.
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
  VLAN zone). Tenant VMs then also lose these ports on that router.
- Reading the addresses needs every online node's interfaces and every endpoint name to resolve.
  While one of them fails, every tenant reports `NetworkReady=False` with reason `FirewallError`;
  the set and rules already written stay in place, so nothing opens.
- The set must hold a host address other than `fe80::/10`, or the tenant fails the same way.
- When the management cluster becomes a system tenant (decision 0012), its VMs must not carry this
  rule: CAPMOX, the CSI plugin and the cloud controller run there and need the API.
- The spec says a tenant cannot reach the Proxmox hosts. This decision closes the management ports
  only; the rest is left to the site's network, as listed above.
