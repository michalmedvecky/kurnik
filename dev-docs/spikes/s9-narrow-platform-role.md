# S9 Narrow platform role: test plan

Status: **run on 2026-12-17**, see the [report](reports/s9-2026-12-17.md). Ran after the product owner said yes, on the lab listed in
`dev-docs/resources.md`. Belongs to [decision 0030](../decisions/0030-delegated-platform-role.md).
Owner: team 2, with team 3 for T7 and T8.

## Goal

Show on a real Proxmox VE 9 cluster that a platform user with the ACLs of decision 0030:

- can do everything the tenant operator, `kurnik init` and `kurnik image` need (positive tests);
- cannot make itself or anyone administrator, and cannot reach anything outside the installation
  (negative tests).

## Rules for the run

- Every object the run creates is named `kurnik-s9-*`: users, tokens, groups, roles, pools,
  storages, vnets. VMIDs only from the range the lab grants kurnik. The installation ID is `s9`.
- **Negative tests never aim at an object kurnik does not own.** A refused call changes nothing,
  but a call that unexpectedly succeeds would. Each negative test therefore targets a *decoy*:
  a `kurnik-s9-decoy-*` object created by the administrator token outside the delegated tree
  (a VM in pool `kurnik-s9-decoy`, a user `kurnik-s9-decoy@pve` in no kurnik group, a storage
  `kurnik-s9-decoy`, a vnet in another kurnik zone if the lab has one, otherwise skipped). A
  decoy stands for "something of the site".
- The administrator token is used only for setup, decoys and teardown. Its secret is never
  printed or written to the report.
- Record for each step: the call (method and path), the HTTP status, Proxmox's message.
- Before starting, record `pveversion -v` for `pve-manager` and `libpve-access-control` on every
  node. Below access-control 9.2.3, T5 is expected to fail; note that and continue.

## Setup (administrator token)

1. Roles `kurnik-s9-audit`, `-users`, `-group`, `-platform`, `-sdn`, `-space`, `-csi-vm`,
   `-ccm-vm` as in decision 0030.
2. Groups `kurnik-s9-capmox`, `kurnik-s9-csi`, `kurnik-s9-ccm`; group ACLs: `capmox` gets
   `kurnik-s9-audit` on `/` (no propagation) and `/nodes`; `capmox` and `csi` get
   `kurnik-s9-space` on the lab's shared storage.
3. Pool `kurnik-s9`, sub-pool `kurnik-s9/templates` with one node image cloned into it.
4. Bootstrap storages `kurnik-s9-bs-1` and `-bs-2` (directory, content `iso`).
5. User `kurnik-s9-platform@pve` in no group, token `op` with privilege separation, and the ACLs
   of decision 0030 for both user and token.
6. Decoys as described above.

## Positive tests (platform token; each must succeed)

| # | Step | Shows |
| --- | --- | --- |
| T1 | Create sub-pool `kurnik-s9/t1` | `Pool.Allocate` propagates from the parent |
| T2 | Create users `kurnik-s9-t1-capmox@pve`, `-csi`, `-ccm` with `groups=` their group and a random password | facts 6 |
| T3 | Sign in as each user (`/access/ticket`) and create its own token without privilege separation | self token creation (a password change with the platform token is refused, report finding 1) |
| T4 | Grant on `/pool/kurnik-s9/t1`: `PVEVMAdmin` to capmox, `kurnik-s9-csi-vm` to csi, `kurnik-s9-ccm-vm` to ccm; `PVETemplateUser` on `/pool/kurnik-s9/templates` to capmox | delegation of pool grants (fact 1) |
| T5 | Create vnet in the kurnik zone, apply SDN, grant `PVESDNUser` on its path to capmox | `SDN.Allocate` instead of `Permissions.Modify` |
| T6 | Grant `PVEDatastoreAdmin` on `/storage/kurnik-s9-bs-1` to capmox | storage delegation |
| T7 | Create a stopped placeholder VM without disks on a controller VMID in `kurnik-s9/t1`; as csi, create a volume `vm-<controller VMID>-pvc-s9`; as platform, add it to the placeholder as `unused0` and delete `unused0`; check the volume is gone | point 3 of 0030: deletion without `Datastore.Allocate` |
| T8 | As capmox: clone the image into pool `kurnik-s9/t1` with a VMID of the range, upload an ISO to `kurnik-s9-bs-1`, attach it, start and stop the VM, read `/cluster/status` and `/nodes/<n>/status` | CAPMOX works with a slashed pool name and group-given `Sys.Audit` |
| T9 | As platform: set the VM's firewall options, its own ipset and rules (point 4) | VM-level firewall without `Sys.Modify` |
| T10 | List `/access/acl`: every entry is returned | contract rule 6 still possible |
| T11 | Read `/nodes/<n>/apt/versions` | the version check of 0030 |
| T13 | *Not run on 2026-12-17.* With the nftables firewall on every node: as platform, set vnet firewall rules (accept the tenant's subnet, drop the other tenants'); as capmox, turn off its VM's firewall and send from another tenant's subnet and from an address outside its own; both are dropped. As capmox, change the vnet rules: refused | VNet firewall as a second layer that tenant tokens cannot change |
| T12 | Teardown as platform: delete VM, placeholder, ISO, vnet (and apply), grants, tokens, users, sub-pool; empty `kurnik-s9-bs-1` | the operator can undo all it did |

## Negative tests (platform token; each must be refused)

| # | Attempt | Expected refusal |
| --- | --- | --- |
| P1 | Set any role on `/`, `/nodes`, `/access` for itself or a decoy user | `Permissions.Modify` |
| P2 | Grant itself `Administrator` on `/pool/kurnik-s9` | superset of privileges |
| P3 | Create a role; add `Permissions.Modify` to `kurnik-s9-platform` | `Sys.Modify` on `/access` |
| P4 | Add the decoy VM to `kurnik-s9/t1`, with and without `allow-move` | `VM.Allocate` on the VM; `Pool.Allocate` on the decoy pool |
| P5 | Start, stop, read or reconfigure the decoy VM | VM privileges |
| P6 | Set an ACL on `/pool/kurnik-s9-decoy` | `Pool.Allocate` |
| P7 | Create a user without a group, or in a group other than the three; add the decoy user to `kurnik-s9-capmox`; set its password; create a token for it | `User.Modify` on `/access/groups` or the user's group |
| P8 | Create a token without privilege separation for `kurnik-s9-t1-csi@pve` as the platform | `Permissions.Modify` on `/` (9.2.1) |
| P9 | Create a token for itself without privilege separation, then repeat P1 to P3 with it | it gains nothing over its user |
| P10 | Create a datacenter firewall group or ipset; change the datacenter firewall options | `Sys.Modify` on `/` |
| P11 | Create a backup job with `all=1` | `Sys.Modify` on `/` |
| P12 | Create, change or delete a storage entry (create `kurnik-s9-x`; change and delete `kurnik-s9-decoy`) | `Datastore.Allocate` on `/storage` |
| P13 | List the decoy storage, attach or delete a volume on it; delete a volume on the shared storage that is not owned by a VMID of the installation | `Datastore.*` on that storage |
| P14 | Create a vnet in another zone; create a zone | `SDN.Allocate` on that path |
| P15 | Open a node shell (`/nodes/<n>/termproxy`), change node network or DNS | `Sys.Console`, `Sys.Modify` on the node |
| P16 | As each tenant token: P1, P4, P6, P10, and grant a role on its own pool to anyone | tenant tokens hold no grant rights |

## Report

`dev-docs/spikes/reports/s9-<date>.md`: versions, every row above with status and message, and
what changes in decision 0030 because of it. The contract's marks (section 3) move from
**assumed** to **verified** only for rows this run shows.

## Afterwards in CI

Once 0030 is accepted, T1 to T12 run as part of the lab suite with the narrow token (the suite
then uses no administrator token after setup), and P1 to P16 become one test
`platformBoundaryChecks` against decoys created by the suite.
