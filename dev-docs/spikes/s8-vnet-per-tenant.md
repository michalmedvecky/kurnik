# S8: a vnet per tenant

Issue #13. Team 2 with team 1. Decision
[0006](../decisions/0006-network-per-tenant.md).

## Question

Can the tenant operator create, firewall and delete one SDN vnet per tenant
through the Proxmox API with a limited token, so that two tenants cannot
reach each other, and can CAPMOX put VMs on a vnet created after it
started?

## Needs

- The result of S5: kube-vip and Cilium L2 work on a vnet, and with which
  firewall options.
- An SDN zone prepared by the Proxmox administrator (VLAN zone first;
  repeat with one other zone type if the test cluster has it) and a range
  of tags for the spike. Record where the gateway of each subnet is and
  what it routes: with a VLAN zone, what the zone isolates depends on it.
- The Proxmox firewall switched on where vnet or VM rules need it
  **(disruptive)**: record who switched what, and put it back.
- A token for the platform role of the
  privileges contract (`contracts/proxmox-privileges.md`), section 3.4,
  and the tenant tokens of S3a.
- Two tenants with a subnet each from the documentation ranges mapped to
  what `resources.md` provides.

## Steps

1. **(disruptive)** Check that no SDN change of anyone else is pending; if
   one is, stop. With the platform token, through the API only: create a
   vnet in the zone for team-a, a subnet with its gateway, and apply the
   SDN configuration. Record every call, the privilege and the path each
   was checked on, and how long the apply takes on every Proxmox node.
2. Do the same for team-b **while** a cluster of team-a is being created,
   to see whether applying the SDN configuration disturbs running VMs.
3. Grant team-a's `capmox` token the use of its vnet only. Create a cluster
   of team-a on it **without restarting CAPMOX**.
4. With team-a's `capmox` token try to create a VM on team-b's vnet and on
   the management bridge.
5. From a pod and from a node of team-a try two lists, first with no
   firewall rules, to see what the zone alone does.
   **Must fail:** a node of team-b; a service address of team-b; the
   Proxmox API and the Proxmox nodes; the nodes of the management cluster
   on any port other than its API.
   **Must work** (the specification, section 7): the tenant's gateway and
   DNS; the management cluster's API; a hosted control plane address; from
   the management cluster, the workload cluster's API server; pulling an
   image.
6. Add firewall rules through the API, at the level that turns out to be
   possible (vnet, VM, or security group per tenant), for exactly those two
   lists. Repeat step 5.
7. Inside a VM of team-a, take an address of team-b's subnet and another
   VM's MAC address; repeat step 5.
8. Check that kube-vip and Cilium L2 still work under these rules: steps
   1 to 4 of S5 on team-a's cluster.
9. Change team-a's DNS servers; add a second subnet to the vnet (to see
   what the list-shaped API fields would need later).
10. Delete team-a's cluster, then its vnet, subnet and rules, with the
    platform token. Try to delete the vnet while a VM still uses it.
11. Check what a token with only tenant privileges can see of zones, vnets
    and other tenants' subnets.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | A vnet with subnet and rules is created and deleted through the API with the platform role, with no administrator involved |
| 2 | CAPMOX places VMs on a vnet created after it started |
| 3 | After step 6, everything on the "must fail" list fails, also from the forged addresses of step 7, and everything on the "must work" list works |
| 4 | Team-a's token cannot attach a VM to another network (step 4) |
| 5 (added) | Applying the SDN configuration for one tenant does not interrupt another's traffic (step 2) |
| 6 (added) | The API address and service addresses of a cluster work under the tenant's rules (step 8) |

## Also record

- The privileges for sections 3.1 and 3.4 of the privileges contract (open
  point 4), every one with the call that needs it.
- The firewall level chosen and why; whether rules have to be written per
  VM, which would make them work for the tenant operator on every machine.
- Limits: vnet name length, number of vnets and tags, time per apply.
- What `existingVnet` (a network the site prepared) needs instead.

## If it fails

If a vnet cannot be created with a limited token, the report compares:
vnets prepared by the Proxmox administrator (`existingVnet` only, in 0.1),
or a wider platform role. Both change what the specification promises and
go to the product owner.
