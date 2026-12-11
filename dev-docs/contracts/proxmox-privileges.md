# Contract: Proxmox privileges per component

Status: **skeleton**. The structure and the rules are proposed; the privilege
lists are starting points taken from upstream documentation and are not
verified. Spikes S3a, S3 and S8 fill them in. Owner: team 2. Consumers:
teams 1 and 3 (their components run with these tokens), team 4 (`kurnik
init` checks and docs), team 5 (tests). Due at the end of P0
([plan](../plan.md), section 3).

This contract fixes which credentials kurnik holds on Proxmox, what each may
do and where, and what each must not be able to do. It is the source for the
role definitions that a release publishes
([specification](../spec/spec.md), section 8).

Every cell in sections 3 and 4 carries one of three marks:

- **documented**: taken from the named upstream document, not run by us;
- **assumed**: our reading of what is needed, no source;
- **verified**: run on a test system, with a link to the spike report.

Nothing is **verified** yet.

## 1. The credentials

| Credential | Held by | Lives in | Number |
| --- | --- | --- | --- |
| Setup credential | the person or agent who runs `kurnik init` | not stored; used once | one per installation, short-lived |
| Platform token | the tenant operator | Secret in `kurnik-system` | one per `ProxmoxEnvironment` |
| Image token | `kurnik image` | the caller's environment | one per `ProxmoxEnvironment`, optional |
| CAPMOX's own credential | the CAPMOX controller, for clusters without `credentialsRef` | Secret in CAPMOX's namespace | none, or a token of a user without any ACL. No kurnik cluster uses it; spike S3a proves that CAPMOX never falls back to it |
| Tenant token `capmox` | CAPMOX | Secret `proxmox-capmox` in the tenant namespace | one per tenant |
| Tenant token `csi` | the CSI controller behind the volume guard | Secret `proxmox-csi` in the tenant namespace | one per tenant |
| Tenant token `ccm` | the cloud controller | Secret `proxmox-ccm` in the tenant namespace | one per tenant |

No credential for Proxmox exists in a workload cluster (decision 0010).

The tenant `system`, which owns the management cluster, has the same three
tokens as any tenant. Before a tenant operator exists (`kurnik init`, phase
P1) they are created with the setup credential through the same code the
tenant operator uses later (decision 0012); where they are kept while the
temporary local cluster runs is **(open, point 10)**.

Names follow the [conventions](../conventions.md), section 4: user
`kurnik-<installation ID>@pve` for the platform, `kurnik-<installation
ID>-<tenant>@pve` for a tenant, tokens named after the component.

## 2. Rules

1. **Tokens with privilege separation.** Every token is created with
   privilege separation on. Its rights are then the overlap of the user's
   and the token's own, so each ACL is set for both. **(assumed: the
   documents of CAPMOX and of the cloud controller create their tokens with
   privilege separation off; S3 shows that both work with it on)**
2. **One role per component**, custom, holding exactly the privileges of
   section 3. No built-in role where it grants more than the component
   uses; where upstream documents a built-in role (`PVEVMAdmin`,
   `PVEDataStoreAdmin`), the spike S3 reduces it to a privilege list or
   records why it cannot be reduced.
3. **Scoped paths.** A tenant token has ACLs on the tenant's pool, on the
   storage IDs and the vnet named in its `Tenant`, and on the shared paths
   of section 5. No tenant token has an ACL on `/` with propagation.
4. **Every privilege has a reason and a test.** A row in section 3 names the
   API call that needs it. A privilege nobody can name a call for is
   removed.
5. **Every boundary has a negative test.** Section 4 lists what each token
   must not be able to do; each line is an end-to-end test. A line marked
   "expected allowed" names the control that closes it outside Proxmox.
6. **The platform token must not be able to make itself administrator.**
   Proxmox has, as far as we read it, two ways to change an ACL on a path
   **(assumed; S3 tests both)**: with `Permissions.Modify` on that path,
   which allows granting any role there, also to oneself; or with the
   allocate privilege of that kind of object (`Pool.Allocate`,
   `Datastore.Allocate`, `SDN.Allocate`, `VM.Allocate`), which allows
   granting only what one holds oneself. The aim is that the platform token
   holds `Permissions.Modify` nowhere and grants tenant roles by the second
   way. It then holds, on the paths where it grants, at least the union of
   the tenant roles. What cannot be granted that way (the tenant ACLs on
   `/` and `/nodes`, section 3.1) is prepared once by the setup credential
   as a group that tenant users join **(open, point 3)**.
7. **Nothing is granted by hand.** The setup credential creates the platform
   user, group, roles and token; from then on the tenant operator creates
   and corrects everything else, and reports drift as a condition.
8. **Roles belong to an installation.** Role names carry the installation
   ID, so two installations with different releases on one Proxmox cluster
   do not change each other's roles **(open, point 1)**.
9. **What the platform token may touch is bounded on Proxmox**, not only by
   its code: it works under a parent pool and a user group that carry the
   installation ID, so that it cannot reach a pool or a user of another
   installation or of the Proxmox administrator **(open, point 11)**.

## 3. What each credential may do

Paths use these placeholders: `<pool>` the tenant's pool, `<templates>` the
template pool of the environment, `<storage>` each storage ID of the tenant,
`<bootstrap>` the bootstrap storage, `<zone>/<vnet>` the tenant's vnet.

### 3.1 Tenant token `capmox`

Starting point: CAPMOX `docs/advanced-setups.md`, "Proxmox RBAC with least
privileges" (v0.9).

| Path | Role or privileges | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/` | `Sys.Audit` | no | reading cluster and node state | documented |
| `/nodes` | `Sys.Audit` | yes | choosing a Proxmox node | documented |
| `/pool/<pool>` | `PVEVMAdmin` | no | creating, changing and deleting the tenant's VMs | documented; to be reduced |
| `/pool/<templates>` | `PVETemplateUser` | no | cloning node images | documented |
| `/sdn/zones/<zone>/<vnet>` | `PVESDNUser` | no | attaching a VM to the tenant's vnet | documented |
| `/storage/<bootstrap>` | `PVEDataStoreAdmin` | no | uploading and removing bootstrap ISOs | documented; see section 5 |
| `/storage/<storage>` | `Datastore.AllocateSpace` | no | disks of cloned VMs | documented |

To settle: whether `Sys.Audit` on `/` and `/nodes` shows a tenant token
anything about other tenants, and who can write that ACL (S3, rule 6);
whether a VM can be created only inside the pool (S3a, S3); HA registration
and anti-affinity rules need further privileges (P3, team 3).

Known limit: a Proxmox ACL cannot express a VMID range. A token that may
create VMs in its pool may use any free VMID. Ranges are kept apart by the
admission rules and by the class, which sets the range CAPMOX draws from
(line N2b in section 4).

`PVEDataStoreAdmin` on a storage path includes `Datastore.Allocate` there,
which also allows changing the storage entry and, by rule 6, its ACLs. S3
looks for a way to hand over bootstrap data without it.

### 3.2 Tenant token `csi`

Starting point: proxmox-csi-plugin `docs/multi-tenancy.md` and
`docs/install.md` (v0.23).

| Path | Role or privileges | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `VM.Audit`, `VM.Config.Disk`, `Datastore.Allocate`, `Datastore.AllocateSpace`, `Datastore.Audit` | yes | creating and deleting volumes on the pool's storage, attaching them to the tenant's VMs | documented |

To settle: upstream scopes the token to a pool that also holds the tenant's
storage, one storage entry per tenant. kurnik lets tenants share a storage
ID, so the storage privileges may have to sit on `/storage/<storage>`, and
then one tenant's token may reach another's volumes; that is why the volume
guard exists (S3). Upstream notes that `Datastore.Allocate` on a pool does
not allow changing a storage entry, while on a `/storage` path it does; S3
compares the placements (ACL on the storage path, the storage as a member
of each tenant's pool, a storage entry per tenant). The replication
privileges of upstream's larger role are never granted.

### 3.3 Tenant token `ccm`

Starting point: proxmox-cloud-controller-manager `docs/install.md` (v0.16).

| Path | Role or privileges | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `VM.Audit`, `VM.GuestAgent.Audit` | yes | finding a node's VM, its addresses and its Proxmox node | assumed (upstream grants on `/`) |
| `/nodes` | `Sys.Audit` | yes | region and zone of a node | assumed (upstream grants on `/`) |

To settle: whether the controller works with these privileges on the pool
instead of `/` (S3); it is read-only either way.

### 3.4 Platform token

No upstream source: this is kurnik's own component. Every row is assumed,
including the privilege names and the paths they are checked on; S3 and S8
replace this table.

| Path | Role or privileges | Needed for |
| --- | --- | --- |
| the installation's parent pool, or `/pool` | `Pool.Allocate`, `Pool.Audit`, and everything the three tenant roles hold on a pool (rule 6), plus `VM.Audit` | creating and deleting tenant pools; granting; measuring what a tenant uses |
| the installation's user group | `User.Modify` | tenant users and their tokens, only inside the group |
| the `pve` realm | what creating a user needs (`Realm.AllocateUser`) | tenant users |
| `/access` | what creating a role needs (`Sys.Modify`), unless the setup credential creates all roles | roles |
| `/sdn/zones/<zone>`, or `/sdn` | `SDN.Allocate`, `SDN.Audit`, `SDN.Use` | a vnet and subnet per tenant; applying the SDN configuration; granting the use of a vnet |
| the vnet's firewall | to be found | rules that keep tenants apart (S8) |
| `/storage/<storage>`, `/storage/<bootstrap>` | everything the tenant roles hold there, plus `Datastore.Audit` | granting; measuring volumes |
| `/nodes` | `Sys.Audit` | version, nodes and storage of the environment; prerequisites |

To settle (S3): whether the platform token can do its work without being
able to start a VM itself, or whether rule 6 forces it to hold the VM
privileges on every tenant pool. If it does, the Secret that holds it is
the most sensitive object of the installation and the contract says so.
Which credential deletes retained volumes, the platform token or the
tenant's `csi` token, is open point 9.

### 3.5 Setup credential and image token

| Credential | What it does | Privileges | Mark |
| --- | --- | --- | --- |
| Setup | creates the platform user, group, roles, token and ACLs, the parent pool and the template pool; in P1 also the objects of the tenant `system` | a Proxmox administrator's; never stored by kurnik | assumed |
| Image | uploads a node image and turns it into a template in `<templates>` | VM creation and disk import in `<templates>`, space on the storage that holds templates | open; S1, S7 |

## 4. What each credential must not be able to do

Each line becomes a test that expects a refusal from Proxmox. "Another
tenant" also covers the management cluster's own pool.

| # | Credential | Must be refused | Mark |
| --- | --- | --- | --- |
| N1 | any tenant token | list, read, start, stop, change or delete a VM outside its pool | refused; S3 |
| N2a | any tenant token | create a VM outside its pool | refused; S3a, S3 |
| N2b | `capmox` | create a VM in its own pool with a VMID from another tenant's range | **expected allowed**. Control: the admission rules and the range the class gives CAPMOX. S3 records what Proxmox does |
| N3 | `capmox` | attach a VM to a bridge or vnet other than its tenant's | refused; S8 |
| N4 | `capmox` | read or delete another tenant's bootstrap ISO | unknown; S3 decides between a shared storage and one per tenant |
| N5 | `csi` | create, resize, attach or delete a volume named after a VMID outside its tenant's range | **expected allowed** on a shared storage ID. Control: the volume guard (decision 0011). S3 records what Proxmox does |
| N6 | `csi` | create or change a VM, beyond attaching and detaching disks | refused; S3 |
| N7 | `ccm` | change anything | refused; S3 |
| N8 | any tenant token | read users, tokens, ACLs or pools of others; change any ACL | refused, except: a token with `Datastore.Allocate` on a storage path may be able to change that path's ACLs (rule 6). S3 |
| N9 | any tenant token | create or change a storage entry, a vnet or a firewall rule | refused, with the same exception for a storage path. S3, S8 |
| N10 | platform token | act outside its parent pool, its group, the environment's zone and the named storage IDs (for example change a Proxmox node or another zone) | refused; S3 |
| N11 | a revoked or rotated-out token | anything | refused (`401`); S3a |
| N12 | platform token | create a token for, change or delete a user it did not create; grant itself a role it does not hold | refused; S3 |
| N13 | platform token | touch a pool, user, role or vnet of another installation on the same Proxmox cluster | refused; S3 |
| N14 | CAPMOX's own credential | anything | refused; S3a |

## 5. Shared paths

| Path | Shared by | Risk | Settled by |
| --- | --- | --- | --- |
| `/pool/<templates>` | every tenant, read and clone only | none expected | S3 |
| `/storage/<bootstrap>` | every tenant with `PVEDataStoreAdmin`, if shared | one tenant reads another's join secrets from an ISO | S3 decides: shared, or a directory storage per tenant |
| `/storage/<storage>` on a shared storage ID | tenants that name the same ID | one tenant's CSI token reaches another's volumes | S3 measures; the volume guard is the control |
| `/nodes`, `/` with `Sys.Audit` | every tenant | names of Proxmox nodes and perhaps of other tenants' objects become visible | S3 |
| The VMID space | every installation and every VM that is not kurnik's | a VMID taken by someone else inside a tenant's range; nothing on Proxmox reserves a range | S3; the condition `VMIDRangeClean` reports it |
| The SDN zone and its pending configuration | every tenant, and the Proxmox administrator | applying one tenant's vnet also applies whatever else is pending | S8 |
| Firewall settings of the datacentre and of each Proxmox node | everyone | isolation depends on switches kurnik does not own | S5, S8; a prerequisite `kurnik init` checks |
| Names of roles, users and groups | every installation | two installations overwrite each other | rule 8; S3 |
| The template pool | every installation on the Proxmox cluster | one removes a template another uses | conventions, section 4 |

## 6. Life of a token

- Created by the tenant operator with the tenant; the secret part is written
  once into its Secret and never logged.
- Replaced before it reaches `tokenMaxAgeDays`: the new token is created
  and written, every consumer is seen to use it, then the old one is
  removed. Two tokens of one component therefore exist for a while, and
  Proxmox wants token names unique per user: the plain names `capmox`,
  `csi`, `ccm` of the conventions cannot stay as they are **(open, point
  12)**. Whether CAPMOX picks up a changed Secret without a restart is
  recorded by S3a.
- Removed with the tenant, together with user, ACLs and role bindings. A
  tenant whose token cannot be removed is not reported as deleted.
- A token's secret is shown once and cannot be read back. If a token is
  missing on Proxmox or stops working, the tenant operator replaces it,
  rewrites the Secret and says so in the condition `ProxmoxReady`.

## 7. How the result is published

- The roles are data in the release, one file that lists for each role its
  privileges and for each credential its paths. The tenant operator applies
  it; `kurnik init` applies the platform part.
- The user documentation shows the same lists, generated from that file, so
  that a Proxmox administrator can read what they are asked to allow before
  running anything.
- A release note names every privilege added or removed since the last
  release.

## 8. Open points

| # | Point | Settled by |
| --- | --- | --- |
| 1 | Which characters and length Proxmox accepts in role, user and token names; whether roles carry the installation ID | S3 |
| 2 | The reduced privilege list that replaces `PVEVMAdmin` for CAPMOX | S3 |
| 3 | How ACLs can be granted on Proxmox VE 9 (rule 6), what that forces into the platform role, and how tenant users get `Sys.Audit` on `/` and `/nodes` without the platform token holding `Permissions.Modify` | S3 |
| 4 | Privileges for vnets, subnets and firewall rules, for the platform token and for `capmox` | S8 |
| 5 | Whether the bootstrap storage is shared | S3 |
| 6 | Where the CSI storage privileges sit when tenants share a storage ID | S3 |
| 7 | Privileges for HA registration and anti-affinity | team 3, P3 |
| 8 | The image token's privileges | S1, S7 |
| 9 | Whether the CSI token is also what the tenant operator uses to delete retained volumes (volume guard contract), or the platform token | teams 2 and 3 |
| 10 | Where the tokens of the tenant `system` are kept during `kurnik init`, before the management cluster exists | teams 2 and 4, P1 |
| 11 | Whether tenant pools can be nested under a parent pool of the installation, and whether CAPMOX and the CSI plugin accept such pool names; the user group for tenant users | S3 |
| 12 | Token names that allow two tokens of one component during rotation (for example `capmox-2`); needs a change of the conventions | team 2 with team 4 |
| 13 | One user with three tokens per tenant (as here), or three users | S3 |

## 9. Departures from the specification

- The specification, section 3.1, lists the ACLs of a tenant token as pool,
  storage, bootstrap storage, template pool and vnet only. Upstream CAPMOX
  also needs `Sys.Audit` on `/` and `/nodes`, and the cloud controller
  needs it to read Proxmox nodes. Section 3 here carries those rows until
  S3 shows they can go.
- The specification, section 3.3, says a tenant's tokens can act only on
  the tenant's pool and VMID range. Proxmox cannot limit a token to a VMID
  range (line N2b). The range is enforced by admission and by the class.
  If S3 confirms this, the sentence in the specification is corrected with
  the product owner.
