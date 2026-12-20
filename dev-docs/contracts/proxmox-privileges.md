# Contract: Proxmox privileges per component

Status: **draft 1**, matching the code of 0.2. It replaces the skeleton of
pull request 19. Owner: team 2. Consumers: teams 1 and 3 (their components
run with these tokens), team 4 (`kurnik init`, `kurnik image`, docs), team 5
(tests).

This contract says which credentials kurnik holds on Proxmox, what each may
do and where, and what each must not be able to do. The tenant operator's
code is the implementation: `internal/proxmox/tenant.go`, function `acls`.
A change to either changes the other in the same pull request.

Every row carries a mark:

- **verified**: run on the lab, with the report or test that shows it;
- **documented**: taken from an upstream document, not run by us;
- **assumed**: our reading, no source.

## 1. The credentials

| Credential | Held by | Lives in | Number |
| --- | --- | --- | --- |
| Platform token | the tenant operator, `kurnik init`, `kurnik image` | Secret in `kurnik-system`; a file given to the CLI | one per `ProxmoxEnvironment` |
| Tenant token `capmox` | CAPMOX | Secret `proxmox-capmox` in the tenant namespace | one per tenant |
| Tenant token `csi` | the CSI controller and the volume guard | Secret `proxmox-csi` in the tenant namespace, copied to `<cluster>-proxmox-csi` per cluster | one per tenant |
| Tenant token `ccm` | the cloud controller | Secret `proxmox-ccm` in the tenant namespace, copied to `<cluster>-proxmox-ccm` per cluster | one per tenant |

- A tenant made after [0030](../decisions/0030-delegated-platform-role.md)
  has one user per token, `kurnik-<installation ID>-<tenant>_<token>@pve`
  (the token named after the component, `capmox`, then `capmox-2` and so
  on as it is replaced), in the group `kurnik-<installation ID>-<component>`.
  The operator makes the user with a random password, signs in as it to
  have it create its one token, named like it, without privilege
  separation, and forgets the password. The token's rights are exactly
  its user's: the ACLs set for the user and those of its groups (section
  3). A new token is a new user; the
  old user goes with its token and grants. The user's comment marks it as
  kurnik's for that tenant. A realm that requires a second factor cannot
  hold these users. The tenant's status names no user; its tokens name
  their users. The `_` is in no Kubernetes name, so no tenant's user can
  have the name of another tenant's component user. Grants go only to the
  users, never to their tokens. **assumed** (Proxmox rules read from
  source, access-control 9.2.1: a token without privilege separation may
  be made by its own user; lab run pending)
- A tenant made before 0030 keeps its one user,
  `kurnik-<installation ID>-<tenant>@pve`, whose three tokens are named
  after the component and have privilege separation on; every ACL is set
  for the user and for the token, so a token's rights are exactly its own
  ACLs. **verified** ([S3a](../spikes/reports/s3a-2026-12-15.md), lab
  end-to-end test)
- The tenant's owners cannot read these Secrets: the owner role grants no
  access to Secrets. Only the controllers that use them read them.
- CAPMOX has no credential of its own: every cluster names its tenant's
  Secret ([decision 0019](../decisions/0019-capmox-without-global-credentials.md)).
- No Proxmox credential exists in a workload cluster
  ([decision 0010](../decisions/0010-proxmox-credentials-stay-in-management-cluster.md)).
- There is no separate setup credential in 0.2: the person who installs
  kurnik creates the platform token and gives it to `kurnik init`.

## 2. Rules

1. **Each tenant token's rights are its own**: a user per token for tenants
   made after 0030, privilege separation for older ones (section 1).
2. **Installation roles.** Where no built-in role fits, kurnik defines a
   role named `kurnik-<installation ID>-<name>`. `kurnik init` creates it,
   with the groups `kurnik-<installation ID>-capmox`, `-csi` and `-ccm` (no
   ACLs yet) and the parent pool `kurnik-<installation ID>`
   ([0030](../decisions/0030-delegated-platform-role.md), points 1, 5 and 6).
   Until the platform token is the narrow one, the operator also creates it
   and corrects its privileges on every tenant reconcile. Two installations on
   one Proxmox cluster therefore do not change each other's roles.
3. **Scoped paths.** A tenant token has ACLs only on the paths of section 3.
   Only CAPMOX holds an ACL on `/`, and only for `Sys.Audit`, without
   propagation.
4. **Every privilege has a reason.** Each row of section 3 names what needs
   it. A privilege nobody can name a call for is removed.
5. **Every boundary has a test.** Section 4 lists what each token must not
   be able to do, and where that is shown.
6. **Nothing is granted by hand.** The operator sets every tenant ACL on
   each reconcile and removes every grant of the tenant's users and tokens
   that this section does not give them: a storage taken from the tenant, a
   changed template pool or bridge, a storage the environment no longer
   lists, a grant of an earlier version. It finds them in `/access/acl`,
   which lists every entry only to a token with `Sys.Audit` on `/access`;
   a narrower platform role must keep that (section 7, point 1).
7. **The platform token is bounded by kurnik's own guard, not by Proxmox**
   in 0.2 (section 3.4). This is a departure from the specification,
   section 8 (section 8 here).

## 3. What each credential may do

Placeholders: `<pool>` is the tenant's pool `kurnik-<ID>/<tenant>`, a
sub-pool of the installation's parent pool (a tenant made before
[0030](../decisions/0030-delegated-platform-role.md) keeps its flat pool
`kurnik-<ID>-<tenant>`),
`<templates>` the environment's template pool, `<storage>` each storage ID
the tenant may use, `<bs>` the tenant's own bootstrap storage
`kurnik-<ID>-<tenant>-bs`, `<vnet path>` the tenant's vnet
`/sdn/zones/<zone>/<vnet>` (or the bridge the tenant was given with
`existingVnet`), and `<controller VMID>` each of the tenant's reserved
controller VMIDs: the top of its range, one per cluster. The CSI
controller names a cluster's volumes after its controller VMID, so the
volumes have an owner inside the tenant's range. On each cluster's
controller VMID the operator keeps a placeholder VM, stopped and without
disks, in the pool `kurnik-<ID>/volume_owners`, on which no tenant token has
a grant: it is the volumes' owner on Proxmox, and the operator deletes a
released volume through it ([0027](../decisions/0027-operator-deletes-released-volumes.md),
amendment).

Installation roles:

| Role | Privileges |
| --- | --- |
| `kurnik-<ID>-audit` | `Sys.Audit` |
| `kurnik-<ID>-space` | `Datastore.AllocateSpace`, `Datastore.Audit` |
| `kurnik-<ID>-csi-vm` | `VM.Audit`, `VM.Config.Disk` |
| `kurnik-<ID>-ccm-vm` | `VM.Audit`, `VM.GuestAgent.Audit` |
| `kurnik-<ID>-capmox-vm` | every privilege of `PVEVMAdmin` except `VM.Config.Network`, `VM.Snapshot`, `VM.Snapshot.Rollback` and `VM.Backup` ([0032](../decisions/0032-platform-writes-vm-network-devices.md)) |

For a tenant with a user per token (section 1), the grants on `/`, `/nodes`
and `/storage/<storage>` below are not set on the tenant's users, since
they need `Permissions.Modify`, which the platform does not hold. `kurnik
init` grants them once to groups: the audit role on `/` and `/nodes` to
`kurnik-<ID>-capmox`, and the space role on each storage of the environment
to that storage's group `kurnik-<ID>-storage-<storage>`. The operator puts
a tenant's `capmox` and `csi` users into the groups of the storages the
tenant was given, and takes them out when a storage is taken from the
tenant, so a tenant still reaches only its own storages. For a storage
added to the environment later, the person runs `kurnik init` again (or
creates the group and its grant by hand); until then the operator makes or
changes no component user of a tenant given that storage, and says which
grant is missing. **assumed** (lab run pending)

### 3.1 Tenant token `capmox`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/` | `kurnik-<ID>-audit` | no | `/cluster/status`, to find a VM's node | verified ([0028](../decisions/0028-task-log-access.md)) |
| `/nodes` | `kurnik-<ID>-audit` | yes | `/nodes/<n>/status`, to choose a node | verified (0028) |
| `/pool/<pool>` | `kurnik-<ID>-capmox-vm` | yes | creating, changing and deleting the tenant's VMs | verified (S3a, with `PVEVMAdmin`); not yet reduced further |
| `/pool/<templates>` | `PVETemplateUser` | yes | cloning node images | verified (S3a) |
| `<vnet path>` | `PVESDNUser` | yes | attaching VMs to the tenant's network | verified for a vnet of kurnik ([S8](../spikes/reports/s8-2026-12-15.md)); not tested with `existingVnet` |
| `/storage/<bs>` | `PVEDatastoreAdmin` | yes | uploading and removing bootstrap ISOs | verified (S3a) |
| `/storage/<storage>` | `kurnik-<ID>-space` | yes | disks of cloned VMs | verified (S3a) |

- `Sys.Audit` on `/` and on a node also shows that node's task log, which
  lists every tenant's tasks. The product owner accepted this for CAPMOX
  (0028).
- **No `VM.Config.Network`.** Proxmox guards a VM's network devices and
  also its firewall options, rules and ipsets with that one privilege
  (`pve-firewall`, `rules_modify_permissions`). With it the token could
  switch off the firewall of the tenant's VMs; the lab run of PR 58 showed
  it with `PVEVMAdmin`, and the product owner decided on 2026-12-17 that
  this is a defect. So the platform writes every network device of a
  tenant VM, with the firewall flag on, right after CAPMOX clones it (the
  VM firewall reconciler, from the `ProxmoxMachine`'s devices, on the
  tenant's bridge only). CAPMOX compares the devices with its spec, finds
  them in place and writes none; until the platform has written them,
  CAPMOX's first configuration call is refused and retried, and the VM is
  not started. Snapshots, rollbacks and backups are left out of the role
  too: a rollback or a restore would bring back an older device
  ([0032](../decisions/0032-platform-writes-vm-network-devices.md)).
- `PVEDatastoreAdmin` on `<bs>` includes `Datastore.Allocate` there. That
  storage is the tenant's own, so it reaches only the tenant's own ISOs.
  Whether it also lets the token change or remove that storage entry is not
  tested (section 7, point 8).

### 3.2 Tenant token `csi`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `kurnik-<ID>-csi-vm` | yes | attaching and detaching volumes on the tenant's VMs | verified ([S3](../spikes/reports/s3-2026-12-15.md)) |
| `/vms/<controller VMID>` | `kurnik-<ID>-csi-vm` | no | reading volumes named after the controller VMID, which is their owner; granted once the VMID holds its placeholder VM (decision 0030) | verified (S3) |
| `/storage/<storage>` | `kurnik-<ID>-space` | yes | creating and growing volumes | verified (S3) |

- The token cannot delete a volume through the storage: that needs
  `Datastore.Allocate` on it, which would reach every tenant's volumes on a
  shared storage. With `VM.Config.Disk` on the controller VMID it could
  delete its own clusters' volumes through their placeholder VM; the product
  owner accepted that on 2026-12-17. The CSI plugin never deletes: the
  volume guard asks the operator, which deletes through the placeholder after
  its own checks ([0027](../decisions/0027-operator-deletes-released-volumes.md)).
- The volume guard reads Proxmox with this token, read only.

### 3.3 Tenant token `ccm`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `kurnik-<ID>-ccm-vm` | yes | finding a node's VM, its addresses and its Proxmox node | verified (S3, 0028) |

- Without `Sys.Audit` on `/` the cloud controller cannot read HA groups: it
  logs that and sets no HA group label. kurnik must not turn on its feature
  `ha_group` (0028).

### 3.4 Platform token

The person who installs kurnik gives `kurnik init` a token with
`Administrator` on `/`. With it, `kurnik init` makes the platform user
`kurnik-<ID>-platform@pve`, in no group, grants it exactly the ACLs of
[decision 0030](../decisions/0030-delegated-platform-role.md) ("The platform
user's ACLs", plus `SDN.Audit` propagated on `/sdn` for every zone's subnet
gateways, and the platform role on the template pool when it is not under
the parent pool, as the narrower role `kurnik-<ID>-templates`), and makes its
token without privilege separation, which the operator uses. An installation
with tenants made before 0030 keeps the administrator token
(`--platform-token given`). *Assumed (lab run on a fresh installation
pending).* The calls kurnik makes need, among others (the last column says
how the narrow user gets each):

| What | Privileges | Where |
| --- | --- | --- |
| tenant pools, users, tokens and ACLs | `Pool.Allocate`, `Realm.AllocateUser`, `User.Modify`; ACLs without `Permissions.Modify` (the matching `*.Allocate` on `/pool`, `/vms`, `/storage`, `/sdn` paths, and only roles the platform fully holds) | `/pool/kurnik-<ID>`, `/access/realm/pve`, `/access/groups/kurnik-<ID>-*` |
| installation roles | `Sys.Modify` on `/access`: only `kurnik init`, with the administrator's token | `/access` |
| tenant vnets and subnets; applying SDN | `SDN.Allocate`, `SDN.Audit` | `/sdn/zones/<zone>`; `/sdn` for the apply; for `existingVnet`, `PVESDNAdmin` on that vnet's path, granted to the platform user by the Proxmox administrator |
| removing datacenter firewall groups and ipsets of tenants made before 0030 point 4 | `Sys.Modify` | `/`: only the given token; the narrow one leaves them and logs them |
| each tenant VM's network devices, firewall options, rules and ipset | `VM.Config.Network`, `VM.Audit` | `/vms/<id>` |
| bootstrap storages: emptying, granting to their tenant (0030 point 7) | `Datastore.Allocate`, `Datastore.Audit` | `/storage/kurnik-<ID>-bs-<n>` (made by `kurnik init`); `Datastore.Allocate` on `/storage` only while tenants made before 0030 point 7 have storages of their own |
| placeholder VMs; deleting volumes through them | `Pool.Allocate`; `VM.Allocate`, `VM.Config.Disk`, `VM.Migrate`, `VM.Audit`; `Datastore.Audit` | `/pool/kurnik-<ID>` (the parent pool, to create the sub-pool), `/pool/kurnik-<ID>/volume_owners`, and `/pool/kurnik-<ID>-volume_owners` while placeholders made before 0030 move out of it; `/vms/<controller VMID>`; `/storage/<storage>` |
| reading usage, nodes and host addresses | `Sys.Audit`, `VM.Audit`, `Datastore.Audit` | `/`, `/nodes`, `/vms`, `/storage` |
| node images (`kurnik image`) | `Datastore.AllocateTemplate`, `VM.Allocate`, `VM.Config.*` | the import storage, `/pool/<templates>` |

- With `--platform-token given`, `Permissions.Modify` and `Sys.Modify` on `/` let the token grant itself
  anything, so Proxmox does not bound it. kurnik's guard
  (`internal/proxmox/guard.go`) refuses, before the call is sent, any
  change outside the installation's VMID range, pools, zone, users, roles,
  storages and firewall objects. When it grants an ACL it also checks the
  role against the roles section 3 grants on that kind of path, and lets a
  tenant's own pool and bootstrap storage be granted only to that tenant's
  subjects; it lets the installation's own subjects lose a grant on any
  path, and any subject lose a grant on a tenant's pool, bootstrap storage
  or VM (section 7, point 10). It refuses an ACL parameter given twice. A controller VMID or a
  vnet is checked against the installation, not against one tenant
  (section 7, point 9). Elsewhere it checks object names,
  not every parameter. It is a safety net against kurnik's own bugs, not a
  privilege boundary: whoever holds the token's secret goes around it.
- The Secret holding this token, in `kurnik-system`, is the most sensitive
  object of an installation.

## 4. What each credential must not be able to do

| # | Credential | Must be refused | Shown by |
| --- | --- | --- | --- |
| N1 | any tenant token | list, read, start, stop, change or delete a VM outside its pool | S3, S3a; lab test `privilegeChecks` |
| N2 | any tenant token | create a VM outside its pool | S3a; lab test `privilegeChecks` |
| N3 | `capmox` | create a VM in its pool with a VMID outside its range | **allowed by Proxmox.** Control: tenants never write `ProxmoxMachine`; the operator sets the range in the class variable `kurnik`, which the webhook protects (S3 step 7); lab test `credentialChecks` |
| N4 | `capmox` | attach a VM to another tenant's vnet, or to a bridge it was not given | S3 (`SDN.Use`), S8; without `VM.Config.Network` it attaches no VM to any bridge; lab test `privilegeChecks`. A tenant given a bridge with `existingVnet` shares it with whoever else uses that bridge (section 5) |
| N5 | `capmox` | read another tenant's bootstrap ISO | S3a (one ISO storage per tenant); lab test `privilegeChecks` |
| N6 | `csi` | read, attach or delete another tenant's volume | S3 (owner VMID privilege); the volume guard refuses volumes of other owners; lab test `volumeGuardCheck` |
| N7 | `csi` | delete a volume through the storage, or one of another tenant | S2, S3 ("What was learned", item 2): deleting through the storage needs `Datastore.Allocate`, which is not granted; another tenant's placeholder is out of its reach (N1). It can delete its own clusters' volumes through their placeholder VM: accepted by the product owner (2026-12-17). Lab test `releasedVolumeCheck` shows deletion through the operator |
| N8 | `csi`, `ccm` | read the task log | lab test `taskLogCheck` (0028) |
| N9 | `ccm` | change anything | lab test `privilegeChecks` (its effective privileges, and a refused change) |
| N10a | any tenant token | read VMs, users, ACLs or pools of others. ACL entries held by the platform user or the tenant's own component users on the tenant's own VMs and bootstrap storage do not count as of others; capmox sees them through VM.Allocate and Datastore.Allocate there (N10b) | S3; lab test `privilegeChecks` |
| N10b | any tenant token | change an ACL, a storage entry, a vnet, a firewall rule or a VM's firewall | lab test `privilegeChecks`. Exception: Proxmox lets `capmox` change the ACL of its own VMs and bootstrap storage; kurnik removes every grant there that it did not make within a minute and records the event `ForeignGrantRemoved` (section 7, point 10; lab test `foreignGrantCheck`) |
| N11 | a VM or pod of a tenant | reach another tenant's network, or anything on a Proxmox host address beyond what the environment's `hostAccess` allows | lab test `isolationChecks` probes another tenant, the API on the endpoint and the gateway, and pings the gateway: closed, opened by `hostAccess`, closed again ([0026](../decisions/0026-tunnel-routing-and-ip-filter.md), [0029](../decisions/0029-proxmox-api-closed-to-tenant-vms.md)) |
| N12 | the platform token, through kurnik | act on a VMID, pool, zone, user, role, storage or firewall object outside the installation; grant a role that section 3 does not give on that kind of path; grant a tenant's own pool or bootstrap storage to another tenant | guard unit tests (`internal/proxmox/guard_test.go`); not a Proxmox refusal |
| N13 | a tenant's cluster | use another tenant's `capmox` Secret through a `credentialsRef` to another namespace | [S3a](../spikes/reports/s3a-2026-12-15.md) ("What was learned", item 3): CAPMOX allows it. Control: the tenant role allows only `Cluster` objects, the class writes the reference without a namespace, and only the operator may set the variable that names the Secret (webhook, S3a item 6); lab test `credentialChecks` |
| N14 | `capmox`, `csi` | delete a placeholder VM; `capmox` also: change one | lab test `privilegeChecks` (`n14`); the placeholders' pool is granted to no tenant subject (guard unit test) |

The lab tests `privilegeChecks` and `credentialChecks` (`test/lab/privileges_test.go`)
probe these lines with each tenant token; every probe is harmless if
Proxmox wrongly allows it.

## 5. Shared paths

| Path | Shared by | What is visible or reachable | Control |
| --- | --- | --- | --- |
| `/pool/<templates>` | every tenant, clone only | the node images | none needed |
| `/storage/<storage>` | tenants that name the same storage | volumes are listed per owner VMID only | VMID privileges (N6), the volume guard |
| `/` and `/nodes` with `Sys.Audit` | every tenant's `capmox` token | node names, cluster status, every node's task log | accepted (0028) |
| The VMID space | every installation and the site | a foreign VM inside a tenant's range | CAPMOX takes only free VMIDs. A foreign VM, or volumes left by an earlier cluster, on a cluster's controller VMID stop its CSI controller with the event `PlaceholderBlocked`; on other VMIDs nothing reports one yet (section 7, point 7) |
| The SDN zone's pending changes | every tenant and the site | applying one tenant's vnet applies everything pending | the operator applies only when nothing foreign is pending |
| The datacenter firewall | everyone | tenant isolation needs it on | a prerequisite in the docs |
| A bridge given with `existingVnet` | the tenant, and anyone else on that bridge | other VMs on the bridge | the site's choice; the tenant's VM firewall still applies |

## 6. Life of a token

- The operator creates the tokens with the tenant. The secret is written
  once into its Secret and never logged.
- A token whose Secret is lost is replaced: the operator deletes it on
  Proxmox, creates one under the next name (`csi-2`, `csi-3`, ...;
  conventions, section 4) and rewrites the Secret.
- Rotation by age: at nine tenths of the Tenant's `tokenMaxAgeDays`
  (default 90) the operator creates the next token of the component, grants
  it what the old one has, and writes it to the Secret with the annotations
  `kurnik.run/token-creation-time` and `kurnik.run/previous-token`. Both
  tokens hold the grants until the old one is deleted, which happens when
  every consumer uses the new one: for `capmox` 15 minutes after the switch
  (CAPMOX reads the Secret on every reconcile, S3a), for `csi` and `ccm`
  once every cluster's copy `<cluster>-proxmox-<component>` holds the new
  token and its Deployment has rolled out. `status.proxmox.tokens` and the
  condition `TokensRotated` show the state; `TokenTooOld` says a consumer
  kept the old token past the maximum age.
- When a later step fails after tokens were created, their secrets are
  still written, except a rotation's new token: the old one still works,
  and the new one is replaced once a reconcile succeeds.
- The tokens, the user or users and their ACLs are removed with the
  tenant.
- The installation roles of section 3, the component groups and the parent
  pool stay when the last tenant goes. `kurnik uninstall --all` deletes them,
  with the platform user and the bootstrap storages, using the token
  `kurnik init` was given; plain `kurnik uninstall` leaves them.

## 7. Open points

| # | Point | Owner |
| --- | --- | --- |
| 1 | A platform role narrower than `Administrator`, and how to grant tenant ACLs without `Permissions.Modify` on `/` | team 2 |
| 2 | Reducing `kurnik-<ID>-capmox-vm` further, to the privileges CAPMOX uses; `PVESDNUser` on the vnet may no longer be needed now that the platform writes the network devices, but a clone checks `SDN.Use` on every device of its source, so that holds only while node templates have no device | team 3 |
| 3 | Privileges for HA registration and anti-affinity | team 3, P3 |
| 4 | ~~Rotation by age~~: done (section 6); a lab run of a real rotation is still due | team 2, team 5 |
| 5 | Done: lab tests `privilegeChecks` and `credentialChecks` | team 5 |
| 6 | The tokens of the tenant `system` when the management cluster moves onto Proxmox ([0012](../decisions/0012-management-cluster-grows-in-steps.md)); its VMs must not carry the rule of 0029 | teams 2 and 4 |
| 7 | A condition that reports a VM of someone else inside a tenant's VMID range | team 2 |
| 8 | Answered by the lab run of PR 58: `capmox` cannot change its own storage entry | team 2 |
| 9 | The guard ties a `/vms/<id>` or vnet ACL to one tenant: today a bug that granted one tenant's token another tenant's controller VMID or vnet would pass it (N4, N6) | team 2 |
| 10 | `capmox` may change the ACL of its own VMs and bootstrap storage: Proxmox accepts `VM.Allocate` and `Datastore.Allocate` there instead of `Permissions.Modify` (lab run of PR 58), limited to roles the token itself holds, but for any subject, another tenant's token included: a leaked `capmox` token could give another tenant access to its own VMs. **Decided 2026-12-18 by the product owner: fix.** The operator checks each tenant's pool, VMs and bootstrap storage every minute and removes any grant it did not make, for any subject, with the event `ForeignGrantRemoved` on the Tenant; the guard lets it remove any subject's grant on those paths only. Between the grant and the next check (at most a minute, longer while Proxmox does not answer) the grant works. A grant kurnik cannot remove, such as one on a VM the token put into the pool outside the installation's VMIDs, gives the event `ForeignGrantNotRemoved` and does not hold back the others | team 2 |

## 8. Departures from the specification

- **The platform role.** The specification, section 8, publishes the
  required privileges as role definitions, and section 12 asks for a token
  with the platform role. kurnik's operator uses the platform user that
  `kurnik init` makes (section 3.4); an installation with tenants made
  before decision 0030 keeps an `Administrator` token, bounded only by
  kurnik's guard.
- **Who uses the platform token.** Section 8 says only the tenant operator
  uses it. `kurnik init` and `kurnik image` use it too.
- **One role per tenant token.** Section 8 gives each tenant token its own
  role. CAPMOX holds `kurnik-<ID>-capmox-vm` and the built-in roles
  `PVETemplateUser`, `PVESDNUser` and `PVEDatastoreAdmin`, and the role `kurnik-<ID>-space` is
  shared by `capmox` and `csi`.
- **VMID ranges.** Section 3.3 says a tenant's tokens act only on the
  tenant's pool and VMID range. Proxmox cannot limit a token to a VMID range
  (N3); the range is enforced by the class and the webhook.
- **Tenant ACLs.** Section 3.1 lists the tenant ACLs as pool, storage,
  bootstrap storage, template pool and vnet. CAPMOX also needs `Sys.Audit`
  on `/` and `/nodes`, and the CSI token needs the controller VMIDs
  (section 3).
