# Proposal 0002: installing kurnik from inside Proxmox, as an appliance

Status: **accepted in direction** by the product owner on 2026-12-21: the
appliance becomes the default install path, work starts now with a short lab
spike ([S10](../spikes/s10-appliance-import.md)), the appliance is only the
seed of the management cluster, and it runs kind inside (section 10). Nothing
is built yet. The temporary departure from spec section 11 (section 5) is
recorded in the spec only when the appliance ships.

Date: 2026-12-21. Asked by the product owner: can installing kurnik be
integrated into the Proxmox interface?

## 1. Summary

Proxmox VE has no supported way to add pages or buttons to its web interface,
and its developers have said they do not intend to add a generic one
(section 2). What Proxmox does support well is importing a ready-made VM:
its web interface (since the 8.x series) downloads an OVA from a URL and
imports it with a wizard, and PVE 9 imports qcow2 disks the same way.

**Recommendation:** ship kurnik as a **VM appliance** (OVA and qcow2, built
and signed in CI) that the administrator imports with the Proxmox wizard and
starts. The VM's console shows an address and a one-time setup code; a small
web wizard in the appliance asks for a short-lived Proxmox token, offers the
nodes, storages, zones and free VMIDs it reads from Proxmox, and runs the same
`kurnik init` as today. The appliance then holds the management cluster, as
the jump host does now, until the move of the management cluster onto
Proxmox (spec section 11) is built; from then on it is the seed and,
optionally, the operator's station. Integration with the Proxmox interface is
limited to what Proxmox supports: tags and a Markdown note with a link to the
kurnik console on the appliance VM.

## 2. What Proxmox VE 9 offers (checked 2026-12-21)

| Question | Finding | Source |
| --- | --- | --- |
| A supported extension point for the web interface? | No. A generic plugin system (Perl endpoints and JavaScript UI) was proposed on pve-devel on 2025-12-22; Fabian Grünbichler (Proxmox) answered that "such a generic and invasive extension mechanism" is not acceptable upstream, and listed the extension points that exist: vzdump and guest hook scripts, storage plugins, backup provider plugins. | [pve-devel: PVE Plugin System](https://lore.proxmox.com/all/1766491248.mykdhok069.astroid@yuna.none/t/) |
| Anything newer? | July 2026, forum: a Proxmox staff member said GUI support for *storage* plugins is being worked on, with no date. Nothing for other add-ons; patching `index.html.tpl` or the API modules was not endorsed, and a partner warned it breaks on updates. | [Proxmox forum thread](https://forum.proxmox.com/threads/supported-way-to-extend-the-pve-web-ui-for-a-third-party-package.185017/latest) |
| Community workarounds | Overlay projects that patch the UI files (e.g. "pve-ui-overlays", "pve-modkit") exist; every `pve-manager` update can undo or break them. Not an option for a product that wants to be supported on production clusters. | [forum post](https://forum.proxmox.com/goto/post?id=875437) |
| Import a ready VM through the web interface | A file-based storage with content type `Import` takes OVA/OVF files, uploaded or downloaded from a URL in the web interface, and the import wizard creates the VM. OVF files often lack settings: the SCSI controller is usually undefined and the default does not boot with OVMF. | [docs patch, OVA/OVF import](https://lore.proxmox.com/all/20241119083958.513287-5-d.csapak@proxmox.com/t) |
| Import a disk image | In PVE 9 the same `Import` content accepts `.qcow2`, `.raw`, `.vmdk`, `.img` (`.img` is mis-handled, Proxmox bug 7929); the Create VM wizard has Disks, Import, Import Storage. | [forum thread](https://forum.proxmox.com/threads/disk-import-drop-down-stays-empty.185742/) |
| Containers from OCI images | PVE 9.1 (2025-11-19) creates LXC containers from OCI images. Not a fit: a management cluster in a container needs nesting and kernel privileges that an unprivileged container does not get. | [PVE 9.1 press release](https://proxmox.com/en/about/company-details/press-releases/proxmox-virtual-environment-9-1) |
| Links and labels in the interface | Nodes and guests have a Notes field in Markdown (links are clickable); guests carry tags, with colours set under Datacenter, Options. Pools have only a plain description. | [PVE GUI chapter](https://pve.proxmox.com/pve-docs/chapter-pve-gui.html) |

So "integrated into the Proxmox interface" can honestly mean: imported and
started from it, found in it by tag, and opened from it by a link. Nothing
more without patching Proxmox.

## 3. How an install would look

1. **Get the appliance.** Datacenter, Storage, a storage with content
   `Import`, *Download from URL*: paste the release URL of
   `kurnik-appliance-<version>.ova`; in the dialog's checksum field pick
   SHA-256 and paste the value from the release page.
2. **Import it.** Select the OVA, *Import*: choose VMID (outside the range
   kurnik will use), storage, bridge (one that reaches the Proxmox API and
   will reach the tenant networks), and a pool that only Proxmox
   administrators may see, **before** the first start (section 6). Start the
   VM.
3. **Open its console** (Proxmox, VM, Console). It shows the appliance's
   address, the TLS certificate fingerprint and a one-time setup code.
4. **Open the wizard** at `https://<address>`, enter the code. Paste a
   Proxmox API token; the wizard shows the exact `pveum` command to make one
   that expires in an hour, with `Administrator` on `/` (privilege separation
   off, or the same ACL on the token). The wizard reads the cluster and offers nodes,
   storages, SDN zones, free VMID blocks and the template pool, then asks only
   what it cannot read (DNS servers, optional OIDC, monitoring size).
5. **Install.** The wizard writes `environment.yaml`, runs `kurnik init` and
   streams its output. Node templates are made the same way (`kurnik image
   import`) from images shipped in the appliance, so no image-builder run is
   needed.
6. **Finish.** The wizard tells the administrator to delete the token (and
   checks that it is gone), offers the admin kubeconfig for download, writes
   the link to the kurnik console into the appliance VM's Notes, tags the VM
   `kurnik-appliance`, and switches itself off. From then on
   `https://<address>` can serve the kurnik console (the Headlamp plugin,
   decision 0024) for administrators; whether tenant owners reach it there is
   a separate question (section 6, Network).

An administrator who prefers a shell does steps 1-2 with `qm` (`qm create
... --scsi0 <storage>:0,import-from=<path>`) and steps 4-5 with `kurnik init`
over SSH into the appliance; the wizard is a front end, not a second install
path. For that, the SSH key can also be given without the wizard: typed on the
VM console at first boot, or through Proxmox cloud-init on the qcow2 path.

## 4. What is inside the appliance

| Part | Proposal | Why |
| --- | --- | --- |
| Base OS | Ubuntu 24.04 minimal (same as node images), unattended security updates on | One OS to know; image-builder experience reused. Flatcar is an option once S7 decides. |
| Management cluster | **kind**, exactly as `kurnik init` makes it today | No new code path; the lab, CI and docs already prove it. k3s would be the better single-VM cluster, but it is a second management-cluster flavour to test. |
| kurnik | CLI, operator and patched CAPMOX images, cluster classes | What `kurnik init --load-images` loads today, preloaded. |
| Node image | One template image per supported Kubernetes version | Removes the image-builder step, the slowest part of the quick start. |
| Offline | Later: the appliance carries the `kurnik bundle` content (spec section 10; `bundle`/`load` are not built yet, a dependency) | An air-gapped install becomes the same install. |
| Wizard | `kurnik setup --listen :443` (new): a small Go web server in the same binary | Calls the same init code; nothing to keep in step. Headlamp cannot be the wizard, it needs a cluster first. |
| Data | A second disk for the kind state, registry and backups | OS disk can be replaced on upgrade. |

Rough size: 6-10 GB compressed with one node image (to measure in the spike).

## 5. Compared with today

| | Jump host + kind (today) | Appliance |
| --- | --- | --- |
| Steps before `kurnik init` | Make a VM, install Docker, kind, kubectl, clusterctl, Go; build CLI and two images; build a node image with image-builder | Download, import, start |
| Environment file | Written by hand | Generated from what Proxmox reports |
| Where the management cluster lives | A workstation or a VM someone made | A VM with known contents, restartable by Proxmox HA; a vzdump/PBS image of it is only crash-consistent, so etcd snapshots off the VM stay the backup (spec section 11) |
| Upgrade | `git pull`, rebuild, re-run `kurnik init` | Signed new version, re-run of init by the wizard (section 7) |
| New code | none | wizard, appliance build in CI, an e2e that imports the appliance |
| Flexibility | Any machine | Must run on the Proxmox it manages (or another one) |
| Fault domain | Same as today: one VM | One VM; HA only after the move onto Proxmox (spec section 11) |

The appliance does not make the management cluster more available than the
jump host; it makes it easier to get and to rebuild.

**Spec section 11.** The spec calls kind a *temporary* local cluster that
`kurnik init` uses only to create the management cluster on Proxmox. That
move is not built yet. Shipping the appliance before it means a long-lived
kind cluster becomes the documented default for a while, which departs from
section 11 even if the appliance is meant as a seed (decision 3 in section
10).

## 6. Security

- **Setup code.** The wizard answers only after the code from the VM
  console is entered. Whoever has `VM.Console` on the appliance (directly or
  through its pool) can read it, so the appliance must be in an
  administrators-only pool before its first start, and the docs say so in
  step 2. The code is single use, expires after an hour (a new one appears
  on the console), and the wizard locks out after a few wrong attempts; it
  is gone when the wizard switches itself off.
- **TLS.** The appliance makes a self-signed certificate on first boot and
  shows its fingerprint on the console, so the administrator can check it
  before pasting a token. A certificate of the site's own can be uploaded.
- **Bootstrap token.** With the default `--platform-token narrow`,
  `kurnik init` uses the administrator token and stores only the narrow
  platform token (decision 0030). The wizard always uses `narrow` and never
  offers `given`. It keeps that: the administrator token lives in memory only, never on disk or in the
  cluster, and the wizard asks for a token with `--expire` and ends by asking
  the administrator to delete it, checking that it no longer works. It never
  asks for a password.
- **The appliance is the management cluster.** It holds every tenant's
  Proxmox tokens. Whoever has `VM.Console`, `VM.Monitor`, `VM.Config.*` or
  `VM.Backup` on the appliance, read access to its backups, or `Sys.Console`
  or root on a node that holds its disk, has all tenants. The docs must
  say so: put the appliance in a pool only Proxmox administrators may touch,
  encrypt its backups (PBS client-side encryption), keep its VMID outside
  every tenant's range.
- **Network.** The appliance sits on the management network. Its flows:

  | From | To | What |
  | --- | --- | --- |
  | appliance | Proxmox API (8006) | operator, CAPMOX, CSI/CCM controllers |
  | appliance | tenant clusters' API servers (tenant networks) | Cluster API, add-ons, volume guard |
  | tenant VMs | appliance, monitoring gateway port only | metrics (decision 0031) |
  | administrators | appliance 443 (wizard, then console), SSH if a key is given | install and operation |
  | tenant owners (people) | appliance 443, only if the console is offered to them | the 0.2 console |

  The VM firewall of the appliance allows exactly these. The last row is a
  trade-off: a console for tenant owners on the same VM that holds every
  tenant's tokens widens what is exposed on that VM. Until the console has
  its own place (the later "console in the management cluster with OIDC"
  issue), recommended: console on the appliance for administrators only.
- **Supply chain.** OVA and qcow2 are built in CI from pinned inputs, signed
  with cosign, with an SBOM (spec section 8); the release page lists the
  SHA-256 that step 1 checks.

## 7. Upgrades

- **kurnik:** a new `kurnik upgrade` (from the wizard page or over SSH)
  fetches a signed newer kurnik, verifies it, loads its images and runs
  `kurnik init` again, which is already safe to re-run and adds class
  releases without changing existing clusters (decision 0033). `kurnik init`
  reads an administrator token on every run, so each upgrade asks for a new
  short-lived one, with the same flow and the same deletion check as the
  install (section 6). Splitting init into an administrator part and an
  upgrade part that needs only the platform token would avoid that, but
  changes how init works; not proposed here. Offline: the same from an
  uploaded bundle, once `kurnik bundle` exists.
- **OS:** unattended security updates; a new appliance version replaces the
  OS disk and keeps the data disk. This needs the kind state on the data
  disk, to be proven in the spike.
- **After the move onto Proxmox** (spec section 11), upgrades are those of
  the management cluster itself, and the appliance only runs the upgrade.

## 8. Options not recommended

- **Patching the Proxmox web interface** (an extra tab or menu). Unsupported,
  undone by updates, would make kurnik a reason not to update Proxmox.
- **A script run on a Proxmox node** (`curl ... | bash` in the node shell, as
  some community projects do). Fast, but runs as root on the hypervisor that
  also runs production; kurnik's principle is to know only an API endpoint and
  a token. The docs may show the two `qm` commands of section 3 instead.
- **An LXC container** from an OCI image (PVE 9.1). kind or k3s need a
  privileged container with nesting; weaker isolation for the component that
  holds every tenant's token.
- **k3s instead of kind inside the appliance.** Better for a long-lived single
  node, but a second management-cluster flavour; revisit if the move onto
  Proxmox is delayed past 0.2.

## 9. Work and how it is proven

| Step | Team | Size |
| --- | --- | --- |
| Spike S10: build a qcow2/OVA by hand, import it with the wizard on PVE 9.3 (BIOS vs OVMF, SCSI controller, NIC), measure size and first-boot time | 5 | 2-3 days |
| Appliance build in CI (image, preloaded images and node template, signing) | 5 | 1 week |
| `kurnik setup` wizard (setup code, TLS, discovery from the Proxmox API, streaming `kurnik init`) | 4 | 1-2 weeks |
| e2e: the nested-Proxmox CI imports the appliance through the API, drives the wizard's API, creates a tenant and a cluster | 5 | 3-4 days |
| `kurnik upgrade` (signed fetch or uploaded bundle, token prompt, re-run of init) | 4 | 1 week |
| Backup: etcd snapshots and objects off the appliance, and a restore test | 5 | 3-4 days |
| Docs: install with the appliance, the shell path, security notes | 4 | 2 days |

About six to seven person-weeks, without `kurnik bundle`/`load` (spec
section 10), which the offline appliance depends on. The nested-Proxmox CI
(`.github/workflows/e2e-proxmox.yml`, `test/nested/`) can run the
import end to end, so the claim "imports and installs from the Proxmox
interface" is tested on every release, not only in the lab.

## 10. Decisions for the product owner

Answered on 2026-12-21: yes to 1 (default path, after the spike); 2:
start now with a spike; whether it ships in 0.2 is decided after the
spike; 3 seed; 4 kind.

1. **Go or no go:** make the appliance the documented default install path
   (the jump host + kind path stays for development)? Recommended: yes, after
   the spike.
2. **When:** 0.2 (with the console) or after it? Recommended: spike now, ship
   with 0.2 if the spike is clean, since the console and the wizard share the
   address.
3. **Long-lived or seed:** is the appliance allowed to stay the management
   cluster for good (single VM, HA only through Proxmox HA), or only until the
   move onto Proxmox of spec section 11? Both depart from section 11 for a
   while (section 5); the first does for good. Recommended: seed, as the
   spec says, and the appliance stays the management cluster only until that
   move exists.
4. **Inside the appliance:** kind (recommended, no new path) or k3s.
