# S5: kube-vip and Cilium L2 on a bridge and on an SDN vnet

Issue #10. Team 1 with team 2.

## Question

Do the API server address (kube-vip) and LoadBalancer addresses (Cilium L2
announcements with LB IPAM) work on a plain Proxmox bridge and on an SDN
vnet, also with the Proxmox firewall on?

## Needs

- Two workload clusters from S1 with three control-plane nodes each: one on
  a bridge, one on a vnet (VLAN zone; record the zone type). If S8 has run,
  use its vnet.
- A client outside the clusters on the same network, and one behind a
  router.
- A free address range per cluster for services.

## Steps

For each of the two networks:

1. Reach the API server on its address from both clients.
2. Find which node holds the address; shut that VM down; record how long
   the API is unreachable from each client.
3. Create a Cilium address pool and an L2 announcement policy; create a
   `LoadBalancer` service; reach it from both clients.
4. Shut down the node that announces the service address; record the
   outage.
5. Create a second service that asks for a specific address, and one more
   service than the pool has addresses; record what the user sees.
6. Turn on the Proxmox firewall for the VMs with the IP filter and MAC
   filter options, and repeat steps 1 to 4. These options drop traffic for
   addresses a VM does not own on paper, which is exactly what both
   mechanisms use.
7. Live-migrate the VM that holds an address to another Proxmox node;
   record the outage.
8. Upgrade the control plane (rolling replacement) with a client polling
   the API once a second; count failed requests.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | The API address works and fails over on both networks |
| 2 | Service addresses work and fail over on both networks |
| 3 | Both keep working with the firewall settings that tenant isolation needs (S8), or the settings that make them work are known |
| 4 | A rolling control-plane upgrade loses the API for no longer than a failover |

## Also record

- Failover times, per network.
- The firewall options and rules needed (for decision 0006 and S8).
- Whether the addresses need to be declared to Proxmox (IP sets) per VM,
  and who could do that: this would be work for the tenant operator.
- kube-vip mode and Cilium settings used.

## If it fails

On a vnet only: the report says which zone types work, and tenant networks
are limited to those. If the firewall and the announcements cannot work
together, team 2 and team 1 propose the alternative (addresses declared per
VM, or isolation at the zone instead of the VM firewall).
