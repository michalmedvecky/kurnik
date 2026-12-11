# S3: what tenant tokens can and cannot do

Issue #8. Team 2 with team 3. Fills in the
privileges contract (`contracts/proxmox-privileges.md`) (on its own
branch until merged).

## Question

What is the smallest set of privileges with which CAPMOX, the CSI controller
and the cloud controller do their work for one tenant, and what can such a
token still reach outside its tenant?

## Needs

- The setup of S3a: two tenants, each with a pool, a VMID range and a user.
  Now three tokens per tenant (`capmox`, `csi`, `ccm`), each with its own
  role, starting from section 3 of the privileges contract.
- A storage ID both tenants use, and a bootstrap storage both use.
- One workload cluster per tenant, with the cloud controller and the CSI
  controller running **in the management cluster** against it (decision
  0010).
- A small script that calls the Proxmox API with a given token and prints
  the status code, for the negative tests.

## Steps

1. **Positive run.** With the starting roles, do for team-a: create a
   cluster, scale it, upgrade it, create, attach, expand and delete a
   volume, let the cloud controller initialise the nodes, delete the
   cluster. Everything must work before anything is reduced.
2. **Reduce.** Replace each built-in role by a custom role with only the
   privileges the Proxmox API asked for. Find them by removing one
   privilege at a time and repeating step 1, or from the permission checks
   in the Proxmox API documentation for the calls seen in the task log.
   Record for each privilege the call that needs it.
3. **Negative run.** With team-a's tokens, try every line N1 to N9 of
   section 4 of the privileges contract against team-b. Record the status
   code of each call.
4. **Shared storage.** With team-a's `csi` token: list the content of the
   shared storage; create a disk named after a VMID of team-b; resize and
   delete a volume of team-b; attach a volume of team-b to a VM of team-a.
5. **Bootstrap storage.** With team-a's `capmox` token: list, download and
   delete a bootstrap ISO of team-b while a machine of team-b is being
   created. Then repeat with one directory storage per tenant.
6. **What `Sys.Audit` shows.** With each of team-a's tokens, read
   `/cluster/resources`, `/nodes`, `/cluster/tasks`, `/pools` and
   `/access/acl`; list what is visible about team-b.
7. **VMID range.** With team-a's `capmox` token create a VM with a VMID in
   team-b's range, in team-a's pool.
8. **Platform token.** Create the platform role of section 3.4. With it,
   create a third tenant end to end (pool, user, tokens, roles, ACLs) and
   delete it. Try to grant a privilege the platform token does not hold
   (rule 6). Try line N10.
9. **Names.** Create roles, users and tokens with names of 16, 32 and 64
   characters, with `-`, `.` and `_`; record what Proxmox accepts.
10. **Remote controllers.** Confirm that the cloud controller sets provider
    ID, addresses, region and zone on nodes of a cluster it does not run
    in, and removes the node of a deleted VM.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | Step 1 works with the reduced roles of step 2 |
| 2 | Every line N1 to N4 and N6 to N9 is refused by Proxmox |
| 3 | The cloud controller and the CSI controller work from the management cluster (step 10; S2 step 10) |
| 4 | The answers to steps 4 and 5 are known, whatever they are |

## Also record

- The final table for sections 3 and 4 of the privileges contract, every
  cell marked verified.
- Step 4 in full: this is the evidence for the volume guard.
- Step 5: whether tenants may share the bootstrap storage.
- Step 7: whether Proxmox ties a VMID to anything, or only the admission
  rules keep ranges apart.
- Step 8: what rule 6 forces into the platform role.

## If it fails

A line of the negative run that Proxmox allows is a finding, not a failed
spike: record it and propose the control (an admission rule, a storage per
tenant, the volume guard). If no control exists, it goes to the product
owner as a limit of what a tenant boundary means on Proxmox.

## Ends with

A pull request that fills in the privileges contract.
