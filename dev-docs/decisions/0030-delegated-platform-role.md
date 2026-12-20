# 0030 A delegated platform role instead of Administrator

Status: **accepted** by the product owner on 2026-12-18 (option A chosen on 2026-12-17). Lab test S9 passed with one finding, applied to point 6
([report](../spikes/reports/s9-2026-12-17.md)). Closes open point 1 of the [privileges contract](../contracts/proxmox-privileges.md)
once accepted and tested. Owner: team 2.

## Context

In 0.2 the platform token is `Administrator` on `/`, bounded only by kurnik's own guard
(contract, section 3.4). The specification (sections 8 and 12) asks for a published platform role.
The question is which privileges the operator, `kurnik init` and `kurnik image` really need, and
whether Proxmox can stop that token from making itself administrator.

Read from source (`proxmox/pve-access-control`, `pve-manager`, `pve-firewall`, `pve-storage`,
`pve-network`, master as of 2026-12-17) and run on the lab in S9 (pve-manager 9.3.1,
libpve-access-control 9.2.4):

1. **Setting an ACL** (`PUT /access/acl`) needs `Permissions.Modify` on the path, or one of these
   instead: `Pool.Allocate` on `/pool/...`, `VM.Allocate` on `/vms/...`, `Datastore.Allocate` on
   `/storage/...`, `SDN.Allocate` on `/sdn/...` (the last since libpve-access-control 9.2.3,
   2026-11-20). Without `Permissions.Modify` the caller may only grant a role whose every
   privilege it holds itself on that path, and propagated if the grant propagates. `NoAccess`
   always needs `Permissions.Modify`. On `/`, `/nodes` and `/access` only `Permissions.Modify`
   works. Who receives the grant is not checked. (`ACL.pm`, `RPCEnvironment.pm::check_perm_modify`)
2. **Roles.** Creating or changing a role needs `Sys.Modify` on `/access`. Whoever has it can add
   `Permissions.Modify` to a custom role it holds and so become administrator wherever it holds
   that role. The operator today creates and corrects the installation roles (contract, rule 2).
3. **`Sys.Modify` on `/`** is needed for datacenter firewall groups and ipsets, which kurnik uses
   for tenant isolation (`firewall.go`). The same privilege creates backup jobs; a job with
   `all=1` checks no VM privilege and backs up every VM of the cluster into any storage where the
   caller has `Datastore.Allocate` (`Backup.pm`). So `Sys.Modify` on `/` plus any storage is a
   copy of every VM on the cluster.
4. **`Datastore.Allocate` on a storage** lets its holder delete, and attach to its own VMs, any
   volume on that storage (`Storage.pm::check_volume_access`). kurnik needs it on the shared
   storages today only to delete released volumes ([0027](0027-operator-deletes-released-volumes.md)).
   Without it, a volume named after VMID *n* is reachable with `Datastore.Audit` on the storage
   and `VM.Config.Disk` on `/vms/<n>`.
5. **Storages** are created, changed and removed with `Datastore.Allocate` on `/storage` itself,
   not on `/storage/<id>` (`Config.pm`). Without propagation that reaches no storage's content,
   but it can change or remove every storage entry of the cluster.
6. **Users and tokens.** Creating a user needs `Realm.AllocateUser` on the realm and `User.Modify`
   on every group named in the call; without `User.Modify` on `/access/groups` a group must be
   named. Changing, deleting, setting the password of, or making a token for an existing user
   needs `User.Modify` on one of that user's groups. Since libpve-access-control 9.2.1
   (2026-11-13), a token without privilege separation for another user, or a new secret for
   another user's token, also needs `Permissions.Modify` on `/`. A user may always do both for
   itself. (`User.pm`, `AccessControl.pm`)
7. **A token with privilege separation** has exactly its own ACLs, intersected with its user's.
   It never receives a group's ACLs. So the `capmox` token's `Sys.Audit` on `/` and `/nodes`
   ([0028](0028-task-log-access.md)) can only be granted with `Permissions.Modify` there.
8. **Pools nest** (`a/b`, up to three levels). Roles on a pool propagate to its sub-pools and to
   their members: VMs, storages and, with pve-manager 9.2.34 or newer on all nodes, SDN vnets.
   Adding a VM to a pool needs `VM.Allocate` on that VM, and taking it from another pool needs
   `Pool.Allocate` there (`Pool.pm`). A role on a parent pool therefore reaches only VMs that are
   already in the tree.
9. Applying, rolling back and locking SDN need `SDN.Allocate` on `/sdn`.

Facts 1, 6 and 7 together mean: with tokens as kurnik makes them today, a platform token that
grants the tenant tokens' ACLs needs `Permissions.Modify` on `/`, and that is administrator.

## Decision (proposed)

The platform user gets a fixed set of ACLs that the person installing kurnik sets once with an
administrator credential (`kurnik init` does it and does not keep that credential). The operator
then works only by delegation: everything it grants, it holds itself, on paths it was given.
Nothing it holds lets it change a role, an ACL on `/`, `/nodes` or `/access`, or a user outside
kurnik's groups.

### What changes in how kurnik uses Proxmox

1. **One parent pool per installation.** Tenant pools become sub-pools `kurnik-<ID>/<tenant>`, the
   template pool `kurnik-<ID>/templates`. The platform's VM rights come from its role on the
   parent pool, so they reach only kurnik's VMs (fact 8). **Existing tenants keep their flat
   pool** `kurnik-<ID>-<tenant>` (product owner, 2026-12-18): the pool is part of their clusters'
   machine templates, so moving them would replace every node once. Only tenants made after this
   change get a sub-pool; a tenant's status names its pool, and the operator keeps a flat pool it
   finds there. Such an installation keeps the `Administrator` platform token until its old
   tenants are recreated, since the parent pool's role does not reach their VMs.
2. **A placeholder VM per controller VMID.** The operator creates a stopped VM without disks,
   named `kurnik-<ID>-<tenant>-<cluster>-volumes`, on each cluster's controller VMID, in the
   sub-pool `kurnik-<ID>/volume_owners`, on which no tenant token has a grant: the `capmox` token,
   `PVEVMAdmin` on the tenant's sub-pool, can neither delete nor change it. The CSI token keeps its
   grant on `/vms/<controller VMID>`, and the VMID can no longer be taken by anyone else (contract,
   open point 7). Implemented in PR 65 with a top-level pool `kurnik-<ID>-volume_owners`; with
   point 1 the operator moves each placeholder into `kurnik-<ID>/volume_owners` and deletes the
   emptied top-level pool. The CSI token's `VM.Config.Disk` on the placeholder
   lets it delete its own clusters' volumes the same way as point 3; the product owner accepted
   that on 2026-12-17 (only its own tenant, through placeholder VMs).
3. **Released volumes are deleted through their owner VM.** The operator puts the volume into
   the placeholder VM's configuration as an unused disk and removes it from there, which needs
   `VM.Config.Disk` on the placeholder and `Datastore.AllocateSpace` on the storage, not
   `Datastore.Allocate` (fact 4). The checks of 0027 stay. *To be tested (T7); if Proxmox refuses,
   the platform keeps `Datastore.Allocate` on the shared storages, with fact 4 as a known risk.*
4. **Firewall on the VM only.** The tenant's rules and ipsets move from datacenter groups and
   ipsets into each VM's own firewall (`VM.Config.Network` on the VM). Adding a tenant updates
   every VM of the installation. No `Sys.Modify` anywhere (fact 3). The datacenter firewall must
   still be on; the operator only reads that.
   *Status:* done. The rules name VM ipsets `kurnik-<ID>-own`, `-tenants` and `-proxmox` as
   `+guest/<name>` (pve-firewall skips a rule whose ipset is missing, so the ipsets are written
   first). The VM firewall reconciler lists all tenants and is woken by any tenant or environment
   change. A new tenant becomes Ready only once every other tenant's VMs drop its subnets
   (reason `FirewallPending`), which keeps the old guarantee that a tenant is isolated before it
   can run anything. Tenants made earlier keep their datacenter group and ipsets, unused, until
   they are deleted; the operator lists them first and deletes only what exists, and where the
   token may not (no `Sys.Modify`), it logs what is left and the tenant goes anyway.
   Open: every VM drops every tenant subnet of the installation, across environments; a subnet
   is checked against reserved ranges only of its own environment.
5. **Roles are created at install, not by the operator.** `kurnik init` creates the installation
   roles; the operator reads them and reports a condition when one differs, but does not change
   them (fact 2; contract rule 2 changes).
   *Status:* `kurnik init` creates the installation roles, the component groups of point 6
   with their ACLs, a group per storage (point 6) and the parent pool. Until the platform token is the narrow one, the operator still creates and
   corrects the roles too.
6. **One Proxmox user per tenant component.** `kurnik-<ID>-<tenant>_capmox@pve`, `_csi@pve`,
   `_ccm@pve` (an underscore, which no Kubernetes name has, so no name can clash with another
   tenant's), each in the group `kurnik-<ID>-capmox`, `-csi` or `-ccm`. The operator creates each
   user with a random password, signs in as that user and has it create its own token *without*
   privilege separation (allowed for oneself, fact 6), and forgets the password: it is never
   stored. (Proxmox refuses a password change made with an API token, S9 finding 1.) Each token then has its user's rights, and the user gets rights from two places:
   - its groups, for what does not depend on the tenant's own objects: `Sys.Audit` on `/` and
     `/nodes` through `kurnik-<ID>-capmox`; `kurnik-<ID>-space` on a storage through that
     storage's group `kurnik-<ID>-storage-<storage>`, which only the `capmox` and `csi` users of
     tenants given the storage join. These group ACLs need `Permissions.Modify`, so `kurnik init`
     sets them, at install and again when the environment's storages change; the operator only
     changes who is in a group, and stops a tenant's component work (token rotation included)
     with an error naming the missing grant until it exists;
   - its own ACLs on the tenant's sub-pool, vnet and bootstrap storage, granted by the operator.
   This replaces privilege separation as the way the three components are kept apart (fact 7).
   Since the password is gone, a new token for a user (a lost Secret, rotation by age) is made by
   replacing the user: delete it, create it again with a new random password, sign in, create the
   token, grant again. The user's name carries a generation suffix when two must exist at once
   (contract, open point 4).
   *Status:* tenants made from now on get a user per token as described, and `kurnik init`
   grants the groups. The space role is not given to the component groups for every storage,
   which would let every tenant allocate on every storage of the environment: each storage has
   a group `kurnik-<ID>-storage-<storage>` holding it, and a tenant's `capmox` and `csi` users are
   members of its own storages' groups only. Older tenants keep their one user.
   Component users made before the storage groups existed held direct grants on `/`, `/nodes`
   and the storages; the operator removes them as stale. Removing a grant on `/` or `/nodes`
   needs `Permissions.Modify`, so this cleanup must run while the platform token is still the
   Administrator one, before the token narrows. A storage group stays after its storage leaves
   the environment, with no members; uninstall removes it with the other `kurnik-<ID>-*` groups.
7. **Bootstrap storages are made at install.** `kurnik init` creates a set of bootstrap storages
   `kurnik-<ID>-bs-<n>` (default 16) and gives the platform `PVEDatastoreAdmin` on each. The
   operator assigns a free one to each tenant, empties it when the tenant goes, and reports a
   condition when none is free; `kurnik storage add` makes more with an administrator credential.
   The platform gets no `Datastore.Allocate` on `/storage` (fact 5).
   *Status:* done for new tenants. `kurnik init --bootstrap-storages <n>` (default 16) makes
   them and a later run adds more (no separate `kurnik storage add`). The operator picks the
   lowest-numbered one that no tenant of the environment holds (its status names it, read past the
   cache), empties it on every node first and skips one whose node is offline (a bootstrap ISO holds
   a join secret). The guard lets a storage be granted only to the tenant whose status holds it, and
   lets kurnik delete any file on it. Because the tenant's `PVEDatastoreAdmin` there lets its token
   grant that role to anyone (lab probe N10b), kurnik takes away every grant on the storage but the
   platform user's when it empties the storage for a new tenant and when the tenant is deleted, so a
   grant made by one tenant never shows the next tenant's join secrets. Tenants made before keep `kurnik-<ID>-<tenant>-bs`; an
   installation whose init made none keeps the old behaviour. The grant of `PVEDatastoreAdmin` on
   each to the platform user comes with the platform user (step 6); the foreign-grant sweep must
   then leave that grant alone. Known limits: the tenant's status is the only record of who holds
   a storage (as for VMID ranges; two statuses naming one storage stop both tenants); owners are
   counted per environment, so two environments on one Proxmox cluster would share names; and
   the tenant's `PVEDatastoreAdmin` on its storage lets its token disable or delete the storage
   entry, which only `kurnik init` can make again.
8. **SDN.** `SDN.Allocate` on the installation's zone (propagated) and on `/sdn` (not propagated,
   for applying). Grants on a vnet use `SDN.Allocate` there (fact 1). A bridge given with
   `existingVnet` needs the person to grant the platform `PVESDNAdmin` on that bridge's path.
   *Status:* `kurnik init` leaves the platform user's `PVESDNAdmin` grants on vnets outside the
   installation's zone alone, so a re-run keeps them; the quickstart says how to make one.

### A tenant's own token can switch off its VMs' firewall

The lab run of the privilege checks (PR 58) showed that the `capmox` token changes its own VMs'
firewall options: Proxmox guards a VM's firewall options, rules and ipsets with
`VM.Config.Network`, which `PVEVMAdmin` holds and which CAPMOX needs anyway to set the network
device of every clone. So whoever holds a leaked `capmox` token can turn off the firewall or the
IP filter of that tenant's VMs, and with that the tenant's side of isolation (0023). This is
true today as well; point 4 makes it slightly easier, since the rules themselves then sit on the
VM instead of in a datacenter group that the token cannot edit. Proxmox has no separate firewall
privilege, so no role fixes it.

How the design handles it:

- **What a leaked `capmox` token cannot do.** Other tenants' VMs keep their own firewalls, so they
  still drop the leaking tenant's traffic: isolation *towards* every other tenant holds. What is
  lost is the leaking tenant's own protection and the IP filter of its VMs, so its VMs can send
  from addresses outside their subnet.
- **The operator puts it back.** The VM firewall reconciler already corrects a changed VM, but
  only every 10 minutes and without saying so (`internal/controller/vm_firewall.go`). With 0030 it
  checks every tenant VM at least once a minute, and when it had to correct one it records a
  warning event and sets `Isolated=False` with reason `FirewallChanged` until the next clean pass.
  The window is then up to a minute (PR 63). kurnik remembers what it wrote only while it runs,
  so a change made while the operator restarts is put back without the warning, and while the
  environment's datacenter firewall is off or unknown, that reason replaces `FirewallChanged`.
- **Recommended second layer, not yet tested: the VNet firewall.** Proxmox VE 9 filters traffic
  forwarded through an SDN vnet with rules on the vnet itself (`/cluster/sdn/vnets/<vnet>/firewall`).
  Changing them needs `SDN.Allocate` on the vnet, which the platform has and the tenant tokens do
  not. A vnet rule that accepts only sources from the tenant's subnet and drops the other tenants'
  subnets would hold even if a VM's firewall is off. It needs the nftables firewall
  (`proxmox-firewall`) on every node, which is opt-in, and does not cover a bridge given with
  `existingVnet`. It would be test T13 of S9.

Open risk for the product owner: without the VNet firewall, a leaked `capmox` token removes its
own tenant's isolation and IP filter for up to a minute at a time. The alternative is to accept
it, or to require the nftables firewall as a prerequisite and add the vnet layer.

Update, 2026-12-17: the product owner decided to treat this as a bug to fix. PR 68 (decision
0032) gives the `capmox` token a role without `VM.Config.Network` and has the operator write the
VM's network device itself, so Proxmox refuses the change described above. Once it is merged, a
changed VM firewall can come only from the platform token or a person; the resync and warning of
PR 63 stay for that. The platform role of point 4 keeps `VM.Config.Network` on tenant VMs through
its role on the parent pool.

### The platform user's ACLs

`<ID>` is the installation ID. All roles are created by `kurnik init`.

| Path | Role (privileges) | Propagate | For |
| --- | --- | --- | --- |
| `/` | `kurnik-<ID>-audit` (`Sys.Audit`) | no | cluster status, firewall options, version |
| `/nodes` | `kurnik-<ID>-audit` | yes | node status, host addresses, package versions |
| `/access` | `kurnik-<ID>-audit` | no | listing every ACL (contract rule 6) |
| `/access/realm/pve` | `kurnik-<ID>-users` (`Realm.AllocateUser`) | no | creating tenant users |
| `/access/groups/kurnik-<ID>-capmox`, `-csi`, `-ccm`, and `kurnik-<ID>-storage-<storage>` for each storage | `kurnik-<ID>-group` (`User.Modify`) | no | creating, changing and removing tenant users, and their storage groups |
| `/pool/kurnik-<ID>` | `kurnik-<ID>-platform` (`Pool.Allocate`, `Pool.Audit`, every privilege of `PVEVMAdmin`, `VM.GuestAgent.Audit`) | yes | sub-pools, placeholder VMs, VM firewalls, node images, delegating pool grants |
| `/sdn` | `kurnik-<ID>-sdn` (`SDN.Allocate`, `SDN.Audit`) | no | applying SDN |
| `/sdn` | `kurnik-<ID>-sdn-audit` (`SDN.Audit`) | yes | every zone's subnet gateways, for the host-address ipset (added in implementation) |
| `/sdn/zones/<zone>` | `PVESDNAdmin` | yes | tenant vnets and their grants |
| `/pool/<templates>`, when not under `kurnik-<ID>` | `kurnik-<ID>-templates` (`Pool.Allocate`, `Pool.Audit`, `VM.Audit`, `VM.Clone`) | yes | granting tenants `PVETemplateUser` (added in implementation) |
| `/storage/kurnik-<ID>-bs-<n>` | `PVEDatastoreAdmin` | yes (a propagated grant needs a propagated superset, fact 1) | bootstrap storages and their grants |
| `/storage/<storage>`, each of the environment | `kurnik-<ID>-space` (`Datastore.AllocateSpace`, `Datastore.Audit`) | no | placeholder VM volumes (point 3) |
| the import storage | `PVEDatastoreUser` plus `Datastore.AllocateTemplate` | no | `kurnik image` |

*Status:* `kurnik init` makes the user, the roles `kurnik-<ID>-platform`, `-users`, `-group`,
`-sdn` and `-sdn-audit`, exactly these ACLs (others it holds are taken away) and a token without
privilege separation for the operator (`--platform-token narrow`, the default). The two rows
marked "added in implementation" were not in the first table: the host-address ipset needs every
zone's subnet gateways, and a template pool outside the parent pool may hold VMs that are not
kurnik's, so the platform gets only enough there to clone and to grant `PVETemplateUser`.
`Pool.Allocate` there still lets a leaked platform token change that pool and move into it VMs it
already administers. The import storage row is left
out: `kurnik image` runs with the person's own token. The operator finds groups in the group list
and reports a missing role or group as "run kurnik init again". The CSI grant on a controller VMID
is made once the VMID holds its placeholder (the platform has `VM.Allocate` there only through the
placeholders' pool); the cluster controller wakes the tenant when it makes one. An installation
with tenants made before 0030, found from tenants' status or, with the administrator's token, from
flat pools and tenant users on Proxmox, keeps the given token. Before switching, `kurnik init`
removes the direct grants that component users got before group ACLs (point 6).
`--new-platform-token` replaces a working token, for example after a leak. Known limits: the
platform token stays when the installation is switched to `given`, or uninstalled without
`--all` (delete the user on Proxmox); a tenant's `capmox` user can remove the platform's grant on its bootstrap storage,
which stops that storage's emptying until `kurnik init` runs again; and a foreign grant of a role
the platform does not fully hold (for example `Administrator`) can only be removed by a Proxmox
administrator, as the operator's error says.

*Lab, 2026-12-19:* a fresh installation with the narrow token ran the whole suite: tenant, a
cluster with its placeholder and a CSI volume, load balancer, isolation and firewall restore,
foreign-grant removal, every privilege probe, and deletion, with no refusal left in the
operator's log. The run found four Proxmox behaviours the narrow token has to live with:
- A new VM's tags are checked on `/vms/<id>` only, not on the pool it is created into, so
  placeholders are created untagged and tagged once they are in their pool.
- A cloned VM joins its pool only when the clone ends; until then its firewall cannot be read.
  The operator retries quietly for ten minutes from first seeing the VMID; the VM stays closed.
- Looking up a pool outside the parent pool (a tenant's flat pool from before 0030) is refused,
  and counts as absent: an installation with such pools keeps the given token.
- The token can list its groups but not read a single group.

### What the platform token can still do that a tenant token cannot

- Read the whole cluster: every task, ACL, node, storage entry and configuration (`Sys.Audit`).
- Apply, lock or roll back SDN changes that are pending anywhere (`SDN.Allocate` on `/sdn`). The
  operator already applies only when nothing foreign is pending.
- Act on every VM, user, vnet and bootstrap storage of the installation.
- Grant those rights to any user of the cluster (fact 1: the receiver is not checked). It can
  give away only what it holds.

### What it can no longer do

Make itself or anyone administrator; set any ACL on `/`, `/nodes` or `/access`; create or change
a role; touch a VM, pool, user, vnet or volume outside the installation; open a node shell; change
node, datacenter or cluster firewall settings; create backup jobs; create, change or remove a
storage entry.

## Options for the product owner

| | Option | Gain | Cost |
| --- | --- | --- | --- |
| A | **This proposal** | Proxmox bounds the platform token; the guard becomes a second line | Points 1 to 8: a pool rename, per-VM firewall, three users per tenant, bootstrap storages at install. About two to three weeks of team 2 and 3 work after the lab test |
| B | As A, but tenant tokens keep privilege separation; CAPMOX is changed upstream to need no `Sys.Audit` on `/` and `/nodes` (it reads `/cluster/status` and `/nodes/<n>/status`) | Keeps one user per tenant; also ends 0028's task-log exposure | Depends on an upstream change not yet proposed; until it lands, no narrow role is possible |
| C | **Keep `Administrator` in 0.2** and document it (contract, section 8) | No work | The guard stays the only bound; a leaked platform token is a leaked root |

Recommended: **A**; propose B's CAPMOX change upstream in parallel, since it would remove 0028's
exposure either way. The product owner chose A on 2026-12-17; S9 then passed.

## Consequences (if A is accepted)

- Contract changes: section 1 (three users per tenant; tokens without privilege separation),
  rule 2 (roles made by `kurnik init`), rule 7 and section 3.4 (this table), section 8 (the
  platform role departure is closed; new departure: one user per component instead of one per
  tenant), section 5 (no datacenter firewall objects).
- Spec departures: pool names gain a level (`kurnik-<ID>/<tenant>`); `kurnik init` needs an
  administrator credential once, which section 12 does not foresee.
- Minimum Proxmox versions: libpve-access-control 9.2.3, and pve-manager 9.2.34 only if vnets
  become pool members. The operator checks the package versions (`/nodes/<n>/apt/versions`) and
  refuses to start below them, saying which package to update.
- A site with a TFA requirement on the `pve` realm breaks point 6; the operator must report it.
- The guard (`guard.go`) stays: it now protects against kurnik's bugs inside the installation.
- Proxmox answers some refusals (S9, P2 and P4) with HTTP 500 and the permission message, not
  403. Checks and error handling must recognise both.
- Test plan: [narrow platform role](../spikes/s9-narrow-platform-role.md); result: [S9 report,
  2026-12-17](../spikes/reports/s9-2026-12-17.md).
