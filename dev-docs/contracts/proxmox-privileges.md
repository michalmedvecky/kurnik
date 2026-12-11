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
| Tenant token `capmox` | CAPMOX | Secret `proxmox-capmox` in the tenant namespace | one per tenant |
| Tenant token `csi` | the CSI controller behind the volume guard | Secret `proxmox-csi` in the tenant namespace | one per tenant |
| Tenant token `ccm` | the cloud controller | Secret `proxmox-ccm` in the tenant namespace | one per tenant |

No credential for Proxmox exists in a workload cluster (decision 0010).

Names follow the [conventions](../conventions.md), section 4: user
`kurnik-<installation ID>@pve` for the platform, `kurnik-<installation
ID>-<tenant>@pve` for a tenant, tokens named after the component.

## 2. Rules

1. **Tokens with privilege separation.** Every token is created with
   privilege separation on. Its rights are then the overlap of the user's
   and the token's own, so each ACL is set for both. **(documented:
   Proxmox VE administration guide, "API Tokens")**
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
   must not be able to do; each line is an end-to-end test that expects
   Proxmox to refuse.
6. **The platform token cannot hand out what it does not hold.** Proxmox
   lets a principal with `Permissions.Modify` grant only privileges it has
   itself on that path **(documented: Proxmox VE 8.0 release notes;
   verify in S3)**. The platform role is therefore at least the union of
   the tenant roles, on the paths where it grants them.
7. **Nothing is granted by hand.** The setup credential creates the platform
   user, role and token; from then on the tenant operator creates and
   corrects everything else, and reports drift as a condition.
8. **Roles belong to an installation.** Role names carry the installation
   ID, so two installations with different releases on one Proxmox cluster
   do not change each other's roles **(open, point 1)**.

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
anything about other tenants (S3); whether a VM can be created only inside
the pool and only with a VMID from the tenant's range (S3a, S3); HA
registration and anti-affinity rules need further privileges (P3, team 3).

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
guard exists (S3). The replication privileges of upstream's larger role are
never granted.

### 3.3 Tenant token `ccm`

Starting point: proxmox-cloud-controller-manager `docs/install.md` (v0.16).

| Path | Role or privileges | Propagate | Needed for | Mark |
| --- | --- | --- | --- | --- |
| `/pool/<pool>` | `VM.Audit`, `VM.GuestAgent.Audit` | yes | finding a node's VM, its addresses and its Proxmox node | assumed (upstream grants on `/`) |
| `/nodes` | `Sys.Audit` | yes | region and zone of a node | assumed (upstream grants on `/`) |

To settle: whether the controller works with these privileges on the pool
instead of `/` (S3); it is read-only either way.

### 3.4 Platform token

No upstream source: this is kurnik's own component.

| Path | Role or privileges | Needed for | Mark |
| --- | --- | --- | --- |
| `/pool` | `Pool.Allocate`, `Pool.Audit` | creating and deleting tenant pools | assumed |
| `/access` | `User.Modify`, `Permissions.Modify` (and what creating a role needs) | tenant users, tokens, roles and ACLs | assumed |
| `/sdn/zones/<zone>` | `SDN.Allocate`, `SDN.Audit` | a vnet and subnet per tenant; applying the SDN configuration | assumed; S8 |
| the vnet's firewall | to be found | rules that keep tenants apart | open; S8 |
| `/pool/<pool>` of every tenant | everything the three tenant roles hold (rule 6), plus `VM.Audit` | granting; measuring what a tenant uses | assumed |
| `/storage/<storage>`, `/storage/<bootstrap>` | everything the tenant roles hold there, plus `Datastore.Audit` | granting; measuring volumes; deleting retained volumes | assumed |
| `/nodes` | `Sys.Audit` | version, nodes and storage of the environment; prerequisites | assumed |

To settle: whether the platform token can do its work without being able to
start a VM itself, or whether rule 6 forces it to hold `PVEVMAdmin` on every
pool (S3). If it does, the Secret that holds it is the most sensitive object
of the installation and the contract says so.

### 3.5 Setup credential and image token

| Credential | What it does | Privileges | Mark |
| --- | --- | --- | --- |
| Setup | creates the platform user, role, token and its ACLs; creates the template pool | an administrator of the Proxmox cluster; never stored by kurnik | assumed |
| Image | uploads a node image and turns it into a template in `<templates>` | VM creation and disk import in `<templates>`, space on the storage that holds templates | open; S1, S7 |

## 4. What each credential must not be able to do

Each line becomes a test that expects a refusal from Proxmox. "Another
tenant" also covers the management cluster's own pool.

| # | Credential | Must be refused | Mark |
| --- | --- | --- | --- |
| N1 | any tenant token | list, read, start, stop, change or delete a VM outside its pool | to verify, S3 |
| N2 | any tenant token | create a VM outside its pool, or with a VMID outside its range | to verify, S3a, S3 |
| N3 | `capmox` | attach a VM to a bridge or vnet other than its tenant's | to verify, S8 |
| N4 | `capmox` | read or delete another tenant's bootstrap ISO | to verify, S3 |
| N5 | `csi` | create, resize, attach or delete a volume named after a VMID outside its tenant's range | expected to be **allowed** on a shared storage ID; the volume guard closes it (decision 0011). S3 records what Proxmox does |
| N6 | `csi` | create or change a VM | to verify, S3 |
| N7 | `ccm` | change anything | to verify, S3 |
| N8 | any tenant token | read users, tokens, ACLs or pools of others; change any ACL | to verify, S3 |
| N9 | any tenant token | create or change a storage entry, a vnet or a firewall rule | to verify, S3, S8 |
| N10 | platform token | act outside `/pool`, `/access`, the environment's zone and the named storage IDs (for example change a Proxmox node or another zone) | to verify, S3 |
| N11 | a revoked or rotated-out token | anything | to verify, S3a |

## 5. Shared paths

| Path | Shared by | Risk | Settled by |
| --- | --- | --- | --- |
| `/pool/<templates>` | every tenant, read and clone only | none expected | S3 |
| `/storage/<bootstrap>` | every tenant with `PVEDataStoreAdmin`, if shared | one tenant reads another's join secrets from an ISO | S3 decides: shared, or a directory storage per tenant |
| `/storage/<storage>` on a shared storage ID | tenants that name the same ID | one tenant's CSI token reaches another's volumes | S3 measures; the volume guard is the control |
| `/nodes`, `/` with `Sys.Audit` | every tenant | names of Proxmox nodes and perhaps of other tenants' objects become visible | S3 |

## 6. Life of a token

- Created by the tenant operator with the tenant; the secret part is written
  once into its Secret and never logged.
- Replaced before it reaches `tokenMaxAgeDays`: the new token is created
  and written, every consumer is seen to use it, then the old one is
  removed. Whether CAPMOX picks up a changed Secret without a restart is
  criterion 3 of S3a.
- Removed with the tenant, together with user, ACLs and role bindings. A
  tenant whose token cannot be removed is not reported as deleted.
- If a token is found changed or missing on Proxmox, the tenant operator
  restores it and says so in the condition `ProxmoxReady`.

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
| 3 | Whether rule 6 holds on Proxmox VE 9 and what it forces into the platform role | S3 |
| 4 | Privileges for vnets, subnets and firewall rules, for the platform token and for `capmox` | S8 |
| 5 | Whether the bootstrap storage is shared | S3 |
| 6 | Where the CSI storage privileges sit when tenants share a storage ID | S3 |
| 7 | Privileges for HA registration and anti-affinity | team 3, P3 |
| 8 | The image token's privileges | S1, S7 |
| 9 | Whether the CSI token is also what the tenant operator uses to delete retained volumes (volume guard contract), or the platform token | teams 2 and 3 |
