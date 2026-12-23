# Proposal 0002: installing kurnik from inside Proxmox, as an appliance

Status: **accepted in direction** by the product owner on 2026-12-21: the
appliance becomes the default install path, work starts now with a short lab
spike ([S10](../spikes/s10-appliance-import.md)), the appliance is only the
seed of the management cluster, and it runs kind inside (section 10). The
spike ran the same day ([report](../spikes/reports/s10-2026-12-21.md)); this
version takes its results in: **qcow2, not OVA, is the documented path**.
It ships in **0.2, qcow2 only** (decided after the spike). Nothing is built
yet. The temporary departure from spec section 11 (section 5) is
recorded in the spec only when the appliance ships.

Date: 2026-12-21. Asked by the product owner: can installing kurnik be
integrated into the Proxmox interface?

## 1. Summary

Proxmox VE has no supported way to add pages or buttons to its web interface,
and its developers have said they do not intend to add a generic one
(section 2). What Proxmox does support well is importing a ready-made VM:
its web interface (since the 8.x series) downloads an OVA from a URL and
imports it with a wizard, and PVE 9 imports qcow2 disks the same way.

**Recommendation:** ship kurnik as a **VM appliance** (a qcow2 disk image,
built and signed in CI) that the administrator imports with the Proxmox
Create VM wizard, gives a cloud-init drive for its address, and starts. The
VM's console shows an address and a one-time setup code; a small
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

**What spike S10 found on PVE 9.3.1**
([report](../spikes/reports/s10-2026-12-21.md)):

- An OVA imported with only what Proxmox proposes does not boot: Proxmox
  does not take the SCSI controller from the OVF, and its default controller
  (LSI 53C895A) has no driver in the Ubuntu initramfs. Setting VirtIO SCSI by
  hand fixes it. The OVA import also takes about 195 s against 9 s for qcow2.
- The OVA brings no network configuration, and many management networks have
  no DHCP. The qcow2 path takes a Proxmox cloud-init drive (address, gateway,
  DNS, SSH key), which worked.
- With qcow2, VirtIO SCSI and cloud-init, the console showed address,
  fingerprint and setup code before login, and kind was Ready about 45 s
  after start. The appliance is 1.4 GB without node templates.

## 3. How an install would look

1. **Get the appliance.** Datacenter, Storage, a storage with content
   `Import`, *Download from URL*: paste the release URL of
   `kurnik-appliance-<version>.qcow2`; in the dialog's checksum field pick
   SHA-256 and paste the value from the release page.
2. **Create the VM.** Create VM: VMID (outside the range kurnik will use),
   a pool that only Proxmox administrators may see, **before** the first
   start (section 6); SCSI controller VirtIO SCSI single; Disks, Import, the
   qcow2 as the first disk and an empty data disk (40 GiB) as the second;
   a VirtIO network device on a bridge that reaches the Proxmox API and will
   reach the tenant networks; then a cloud-init drive with the address,
   gateway, DNS and, if wanted, an SSH key (none is needed with DHCP). Start
   the VM. The docs give the same as one `qm create` command.
3. **Open its console** (Proxmox, VM, Console). It shows the appliance's
   address, the TLS certificate fingerprint and a one-time setup code. With
   no address (no DHCP, no cloud-init), it says so and names a small
   console dialog, `kurnik-appliance-network`, to set one.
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
... --scsihw virtio-scsi-single --scsi0 <storage>:0,import-from=<path>
--scsi1 <storage>:40 --ide2 <storage>:cloudinit --ipconfig0 ...`) and steps 4-5 with `kurnik init`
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
| Data | A second disk mounted at `/var/lib/kurnik-data`, with bind mounts for `/var/lib/docker`, `/var/lib/containerd`, the appliance's own state (setup code, certificate, wizard state), the kubeconfig and the SSH host keys | OS disk can be replaced on upgrade. S10: with only `/var/lib/docker` there, the swap failed (Docker 29 keeps images and container file systems under containerd); with this layout kind was Ready 13 s after boot and kept its objects. |
| Network | Cloud-init drive; else DHCP; else the console dialog `kurnik-appliance-network` | Many management networks have no DHCP. |
| Shutdown | A unit that stops the kind node container cleanly before Docker stops | S10: Docker killed it at shutdown (exit 137); etcd recovered, but that is luck, not design. |

Size (S10): 1.4 GB compressed without node templates; each node template
adds its own compressed size, a few GB for an image-builder image. If that
makes the download too large, templates can be a separate download that
`kurnik image import` takes.

**OVA** (issue #137): offered next to the qcow2 since it boots unchanged
after the Proxmox import. Its disks are on a SATA controller in the OVF,
which Proxmox takes over and the Ubuntu initramfs can drive; CI imports and
boots it. It still has no network configuration without DHCP and imports
about twenty times slower, so qcow2 stays the documented path.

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
  on the console), and the wizard delays the address that sends wrong codes; it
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
- **Supply chain.** The qcow2 is built in CI from pinned inputs, signed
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
  OS disk and keeps the data disk. Proven in S10 with the data-disk layout
  of section 4: the kind cluster came back with its objects, and the setup
  code and certificate were kept.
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
| Spike S10 (done 2026-12-21) | 5 | |
| Appliance build in CI from the S10 scripts (two-step build: one boot with a NoCloud seed to install packages, then offline `virt-customize`; preloaded images, node template, signing) | 5 | 1 week |
| Console network dialog, clean kind shutdown, SSH host keys on the data disk | 4 | 2-3 days |
| `kurnik setup` wizard (setup code, TLS, discovery from the Proxmox API, streaming `kurnik init`) | 4 | 1-2 weeks |
| e2e: the nested-Proxmox CI imports the appliance through the API, drives the wizard's API, creates a tenant and a cluster | 5 | 3-4 days |
| `kurnik upgrade` (signed fetch or uploaded bundle, token prompt, re-run of init) | 4 | 1 week |
| Backup: etcd snapshots and objects off the appliance, and a restore test | 5 | 3-4 days |
| Docs: install with the appliance (web wizard and `qm`), security notes | 4 | 2 days |
| Later, optional: OVA that boots unchanged (initramfs or SATA), with its own S10-style test | 5 | 2-3 days |

About six to seven person-weeks, without `kurnik bundle`/`load` (spec
section 10), which the offline appliance depends on. The nested-Proxmox CI
(`.github/workflows/e2e-proxmox.yml`, `test/nested/`) can run the
import end to end (S10 notes for it: the upload task runs on the node that
took the HTTP request, so read the node from the UPID; `import-metadata`
wants the volume without the storage prefix), so the claim "imports and installs from the Proxmox
interface" is tested on every release, not only in the lab.

## 10. Decisions for the product owner

Answered on 2026-12-21: yes to 1 (default path, after the spike); 2:
start now with a spike; whether it ships in 0.2 is decided after the
spike; 3 seed; 4 kind. After the spike, also on 2026-12-21: the appliance
ships in 0.2, as qcow2 only; the OVA comes later.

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
