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
- CAPMOX's own credentials (`PROXMOX_TOKEN`, `PROXMOX_SECRET`): a token
  without any ACL.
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
2. **Reduce.** Replace each built-in role by a custom role. Start from an
   empty role and add what each refusal names (Proxmox answers `403` with
   the path and the privilege), until step 1 passes once in full. Record
   for each privilege the call that needs it, from the request log. Try
   also: one user with three tokens against three users (privileges
   contract, open point 13).
3. **Negative run.** With team-a's tokens, try every line N1 to N9 of
   section 4 of the privileges contract against team-b, and removing
   team-b's ACL on the shared and on the bootstrap storage. Record the
   status code of each call. For the storage-entry part of N9 use a
   throwaway storage entry, never one others use.
4. **Shared storage.** Run this with the `csi` ACLs placed three ways: on
   `/storage/<storage>`; with the shared storage as a member of each
   tenant's pool; with a storage entry per tenant on the same backing
   storage. Each time, with team-a's `csi` token: list the content of the
   storage; create a disk named after a VMID of team-b; resize and delete a
   volume of team-b; attach a volume of team-b to a VM of team-a; change
   the storage entry. Also try a StorageClass with the plugin's replication
   parameters and record which privilege is refused (volume guard
   contract, open point 2).
5. **Bootstrap storage.** With team-a's `capmox` token: list, download and
   delete a bootstrap ISO of team-b while a machine of team-b is being
   created. Then repeat with one directory storage per tenant.
6. **What `Sys.Audit` shows.** With each of team-a's tokens, read
   `/cluster/resources`, `/nodes`, `/cluster/tasks`, `/pools` and
   `/access/acl`; list what is visible about team-b.
7. **VMID range.** With team-a's `capmox` token create a VM with a VMID in
   team-b's range, in team-a's pool.
8. **Platform token.** Create the platform role of section 3.4, a user
   group and a parent pool for the installation. With the platform token,
   create a third tenant end to end (pool, user, tokens, roles, ACLs) and
   delete it. Then test rule 6 both ways: with only `Pool.Allocate` on a
   pool, grant a role the token does not hold; with `Permissions.Modify`
   on a path, grant itself `Administrator` there. Find how a tenant user
   can get `Sys.Audit` on `/` and `/nodes` without the platform token
   holding `Permissions.Modify`. Try nested pools and whether CAPMOX and
   the CSI plugin accept their names. Try lines N10, N12 and N13; for N13
   set up a second "installation" with another ID beside the first.
9. **Names.** Create pools, roles, users, groups and tokens with names of
   16, 32 and 64 characters, with `-`, `.` and `_`, and with the real
   pattern `kurnik-<id>-<tenant>` at a tenant name of 32 characters; record
   what Proxmox accepts, and the longest VM name.
10. **Remote controllers.** Confirm that the cloud controller sets provider
    ID, addresses, region and zone on nodes of a cluster it does not run
    in, and removes the node of a deleted VM.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | Step 1 works with the reduced roles of step 2 |
| 2 | Every line the privileges contract marks "refused" is refused by Proxmox; every line that turns out allowed has a named control outside Proxmox |
| 3 | The cloud controller and the CSI controller work from the management cluster with the tenant's tokens (steps 1 and 10) |
| 4 | The answers to steps 4 and 5 are known, whatever they are |

## Also record

- The final table for sections 3 and 4 of the privileges contract, every
  cell marked verified.
- Step 4 in full: this is the evidence for the volume guard.
- Step 5: whether tenants may share the bootstrap storage.
- Step 7: expected to be allowed (line N2b). If so, the sentence in the
  specification, section 3.3, about tokens and VMID ranges is corrected
  with the product owner.
- Step 8: what rule 6 forces into the platform role.

## If it fails

A line of the negative run that Proxmox allows needs a control (an
admission rule, a storage per tenant, the volume guard). With a control it
is a finding and criterion 2 passes. Without one, criterion 2 fails and the
line goes to the product owner as a limit of what a tenant boundary means
on Proxmox.

## Ends with

A pull request that fills in the privileges contract.
