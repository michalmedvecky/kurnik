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
| Platform token | the tenant operator, `kurnik init`, `kurnik image`, `kurnik uninstall` | Secret in `kurnik-system`; a file given to the CLI | one per `ProxmoxEnvironment` |
| Tenant token `capmox` | CAPMOX | Secret `proxmox-capmox` in the tenant namespace | one per tenant |
| Tenant token `csi` | the CSI controller and the volume guard | Secret `proxmox-csi` in the tenant namespace, copied per cluster | one per tenant |
| Tenant token `ccm` | the cloud controller | Secret `proxmox-ccm` in the tenant namespace, copied per cluster | one per tenant |

- The three tenant tokens belong to one user per tenant,
  `kurnik-<installation ID>-<tenant>@pve`, and are named after the
  component. They are created with privilege separation on, and every ACL
  is set for the user and for the token, so a token's rights are exactly
  its own ACLs. **verified** ([S3a](../spikes/reports/s3a-2026-12-15.md),
  lab end-to-end test)
- CAPMOX has no credential of its own: every cluster names its tenant's
  Secret ([decision 0019](../decisions/0019-capmox-without-global-credentials.md)).
- No Proxmox credential exists in a workload cluster
  ([decision 0010](../decisions/0010-proxmox-credentials-stay-in-management-cluster.md)).
- There is no separate setup credential in 0.2: the person who installs
  kurnik creates the platform token and gives it to `kurnik init`.

## 2. Rules

1. **Privilege separation on** for every tenant token (section 1).
2. **Installation roles.** Where no built-in role fits, kurnik defines a
   role named `kurnik-<installation ID>-<name>`. The operator creates it and
   corrects its privileges on every tenant reconcile. Two installations on
   one Proxmox cluster therefore do not change each other's roles.
3. **Scoped paths.** A tenant token has ACLs only on the paths of section 3.
   Only CAPMOX holds an ACL on `/`, and only for `Sys.Audit`, without
   propagation.
4. **Every privilege has a reason.** Each row of section 3 names what needs
   it. A privilege nobody can name a call for is removed.
5. **Every boundary has a test.** Section 4 lists what each token must not
   be able to do, and where that is shown.
6. **Nothing is granted by hand.** The operator creates and corrects every
   tenant ACL, and removes grants that an earlier version made and this one
   does not (`revoked` in the code).
7. **The platform token is bounded by kurnik's own guard, not by Proxmox**
   in 0.2 (section 3.4). This is a departure from the specification,
   section 8 (section 8 here).

## 3. What each credential may do

Placeholders: `<pool>` is the tenant's pool `kurnik-<ID>-<tenant>`,
`<templates>` the environment's template pool, `<storage>` each storage ID
the tenant may use, `<bs>` the tenant's own bootstrap storage
`kurnik-<ID>-<tenant>-bs`, `<vnet path>` the tenant's vnet
`/sdn/zones/<zone>/<vnet>` (or the bridge the tenant was given), and
`<cp VMID>` each VMID of the tenant's range that the class gives to control
plane machines.

Installation roles:

| Role | Privileges |
| --- | --- |
| `kurnik-<ID>-audit` | `Sys.Audit` |
| `kurnik-<ID>-space` | `Datastore.AllocateSpace`, `Datastore.Audit` |
| `kurnik-<ID>-csi-vm` | `VM.Audit`, `VM.Config.Disk` |
| `kurnik-<ID>-ccm-vm` | `VM.Audit`, `VM.GuestAgent.Audit` |

### 3.1 Tenant token `capmox`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/` | `kurnik-<ID>-audit` | no | `/cluster/status`, to find a VM's node | verified ([0028](../decisions/0028-task-log-access.md)) |
| `/nodes` | `kurnik-<ID>-audit` | yes | `/nodes/<n>/status`, to choose a node | verified (0028) |
| `/pool/<pool>` | `PVEVMAdmin` | yes | creating, changing and deleting the tenant's VMs | verified (S3a); not yet reduced |
| `/pool/<templates>` | `PVETemplateUser` | yes | cloning node images | verified (S3a) |
| `<vnet path>` | `PVESDNUser` | yes | attaching VMs to the tenant's network | verified ([S8](../spikes/reports/s8-2026-12-15.md)) |
| `/storage/<bs>` | `PVEDatastoreAdmin` | yes | uploading and removing bootstrap ISOs | verified (S3a) |
| `/storage/<storage>` | `kurnik-<ID>-space` | yes | disks of cloned VMs | verified (S3a) |

- `Sys.Audit` on `/` and on a node also shows that node's task log, which
  lists every tenant's tasks. The product owner accepted this for CAPMOX
  (0028).
- `PVEDatastoreAdmin` on `<bs>` includes `Datastore.Allocate` there. That
  storage is the tenant's own, so it reaches only the tenant's own ISOs.

### 3.2 Tenant token `csi`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `kurnik-<ID>-csi-vm` | yes | attaching and detaching volumes on the tenant's VMs | verified ([S3](../spikes/reports/s3-2026-12-15.md)) |
| `/vms/<cp VMID>` | `kurnik-<ID>-csi-vm` | no | reading volumes named after a control plane VMID, which is their owner | verified (S3) |
| `/storage/<storage>` | `kurnik-<ID>-space` | yes | creating and growing volumes | verified (S3) |

- The token cannot delete a volume: that needs `Datastore.Allocate` on the
  storage, which would reach every tenant's volumes on a shared storage.
  The volume guard asks the operator, which deletes with the platform token
  after its own checks ([0027](../decisions/0027-operator-deletes-released-volumes.md)).
- The volume guard reads Proxmox with this token, read only.

### 3.3 Tenant token `ccm`

| Path | Role | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `kurnik-<ID>-ccm-vm` | yes | finding a node's VM, its addresses and its Proxmox node | verified (S3, 0028) |

- Without `Sys.Audit` on `/` the cloud controller cannot read HA groups: it
  logs that and sets no HA group label. kurnik must not turn on its feature
  `ha_group` (0028).

### 3.4 Platform token

In 0.2 the platform token is a token the installer creates with the role
`Administrator` on `/`. It needs, among others:

| What | Privileges | Where |
| --- | --- | --- |
| tenant pools, users, tokens and ACLs | `Pool.Allocate`, `User.Modify`, `Permissions.Modify` | `/pool`, `/access` |
| installation roles | `Sys.Modify` | `/access` |
| tenant vnets and subnets, applying SDN | `SDN.Allocate`, `SDN.Audit` | `/sdn/zones/<zone>` |
| tenant firewall groups and ipsets | `Sys.Modify` | `/` (the datacenter firewall) |
| bootstrap storages | `Datastore.Allocate` | `/storage` |
| deleting released volumes | `Datastore.Allocate` | `/storage/<storage>` |
| reading usage, nodes and host addresses | `Sys.Audit`, `VM.Audit`, `Datastore.Audit` | `/`, `/nodes`, `/vms`, `/storage` |
| node images (`kurnik image`) | `Datastore.AllocateTemplate`, `VM.Allocate`, `VM.Config.*` | the import storage, `/pool/<templates>` |

- `Permissions.Modify` and `Sys.Modify` on `/` let the token grant itself
  anything, so Proxmox does not bound it. kurnik's guard
  (`internal/proxmox/guard.go`) refuses, before the call is sent, any
  change outside the installation's VMID range, pools, zone, users, roles,
  storages and firewall objects. The guard checks object names, not every
  parameter. It is a safety net against kurnik's own bugs, not a privilege
  boundary.
- The Secret holding this token, in `kurnik-system`, is the most sensitive
  object of an installation.

## 4. What each credential must not be able to do

| # | Credential | Must be refused | Shown by |
| --- | --- | --- | --- |
| N1 | any tenant token | list, read, start, stop, change or delete a VM outside its pool | S3, S3a |
| N2 | any tenant token | create a VM outside its pool | S3a |
| N3 | `capmox` | create a VM in its pool with a VMID outside its range | **allowed by Proxmox.** Control: tenants never write `ProxmoxMachine`; the operator sets the range in the class variable `kurnik`, which the webhook protects (S3 step 7) |
| N4 | `capmox` | attach a VM to another tenant's vnet or to a bridge | S3 (`SDN.Use`), S8 |
| N5 | `capmox` | read another tenant's bootstrap ISO | S3a (one ISO storage per tenant) |
| N6 | `csi` | read, attach or delete another tenant's volume | S3 (owner VMID privilege); the volume guard refuses volumes of other owners; lab test `volumeGuardCheck` |
| N7 | `csi` | delete any volume | `Datastore.Allocate` is not granted; lab test `releasedVolumeCheck` (deletion goes through the operator) |
| N8 | `csi`, `ccm` | read the task log | lab test `taskLogCheck` (0028) |
| N9 | `ccm` | change anything | S3 (only audit privileges) |
| N10 | any tenant token | read users, tokens, ACLs or pools of others; change an ACL, a storage entry, a vnet or a firewall rule | S3 |
| N11 | a VM or pod of a tenant | reach another tenant's network, or the Proxmox hosts' ports 22, 3128, 8006 and the API endpoint's port | lab test `isolationChecks` ([0026](../decisions/0026-tunnel-routing-and-ip-filter.md), [0029](../decisions/0029-proxmox-api-closed-to-tenant-vms.md)) |
| N12 | the platform token, through kurnik | act on a VMID, pool, zone, user, role, storage or firewall object outside the installation | guard unit tests (`internal/proxmox/guard_test.go`); not a Proxmox refusal |

Lines N1 to N5, N9 and N10 were run by hand in the spikes and are not yet
in the end-to-end suite.

## 5. Shared paths

| Path | Shared by | What is visible or reachable | Control |
| --- | --- | --- | --- |
| `/pool/<templates>` | every tenant, clone only | the node images | none needed |
| `/storage/<storage>` | tenants that name the same storage | volumes are listed per owner VMID only | VMID privileges (N6), the volume guard |
| `/` and `/nodes` with `Sys.Audit` | every tenant's `capmox` token | node names, cluster status, every node's task log | accepted (0028) |
| The VMID space | every installation and the site | a foreign VM inside a tenant's range | CAPMOX takes only free VMIDs; nothing reports a foreign VM yet (section 7, point 7) |
| The SDN zone's pending changes | every tenant and the site | applying one tenant's vnet applies everything pending | the operator applies only when nothing foreign is pending |
| The datacenter firewall | everyone | tenant isolation needs it on | a prerequisite in the docs |

## 6. Life of a token

- The operator creates the tokens with the tenant. The secret is written
  once into its Secret and never logged.
- A token whose Secret is lost is replaced: the operator deletes it on
  Proxmox, creates it again and rewrites the Secret.
- The tokens, the user and its ACLs are removed with the tenant.
- Rotation by age is not implemented in 0.2 (section 7, point 4).

## 7. Open points

| # | Point | Owner |
| --- | --- | --- |
| 1 | A platform role narrower than `Administrator`, and how to grant tenant ACLs without `Permissions.Modify` on `/` | team 2 |
| 2 | Reducing `PVEVMAdmin` for CAPMOX to the privileges it uses | team 3 |
| 3 | Privileges for HA registration and anti-affinity | team 3, P3 |
| 4 | Rotation by age: token names that allow two tokens of one component at once | team 2 with team 4 |
| 5 | Lines N1 to N5, N9 and N10 in the end-to-end suite | team 5 |
| 6 | The tokens of the tenant `system` when the management cluster moves onto Proxmox ([0012](../decisions/0012-management-cluster-grows-in-steps.md)); its VMs must not carry the rule of 0029 | teams 2 and 4 |
| 7 | A condition that reports a VM of someone else inside a tenant's VMID range | team 2 |

## 8. Departures from the specification

- Section 8 of the specification asks for a platform role that cannot make
  itself administrator. In 0.2 the platform token is `Administrator`,
  bounded only by kurnik's guard (section 3.4, open point 1).
- Section 3.3 says a tenant's tokens act only on the tenant's pool and
  VMID range. Proxmox cannot limit a token to a VMID range (N3); the range
  is enforced by the class and the webhook.
- Section 3.1 lists the tenant ACLs as pool, storage, bootstrap storage,
  template pool and vnet. CAPMOX also needs `Sys.Audit` on `/` and
  `/nodes`, and the CSI token needs the control plane VMIDs (section 3).
