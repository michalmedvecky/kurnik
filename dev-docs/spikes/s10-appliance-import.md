# S10 Appliance import: test plan

Status: **run on 2026-12-21**, report:
[s10-2026-12-21](reports/s10-2026-12-21.md). Approved by the product owner on 2026-12-21 as the
first step of [proposal 0002](../proposals/0002-proxmox-appliance.md). Owner:
team 5, with team 4 for the image contents. Runs on the lab listed for the
proof of concept, from its jump host, inside the lab's kurnik limits.

## Goal

Answer, on a real Proxmox VE 9, the questions the proposal leaves open
before any wizard is written:

1. Does an OVA built by us import through the Proxmox import path and boot
   with no manual change (firmware, SCSI controller, network device)? Which
   OVF settings are needed?
2. Does the qcow2 path (`import-from`) work as the shell alternative?
3. How large is the appliance, and how long from first start to a running
   kind cluster inside it?
4. Can the console of the VM show the address and a setup code before
   anyone logs in?
5. Does the kind cluster survive replacing the OS disk when Docker's state
   is on a second disk (the upgrade path of proposal section 7)?

Out of scope: `kurnik init` against the lab (no new installation is made),
the wizard, signing, the offline bundle.

## Rules for the run

- Every Proxmox object is named `kurnik-s10-*`: pool `kurnik-s10`, storage
  `kurnik-s10-import`, VMs `kurnik-s10-ova-a`, `-ova-b`, `-qcow2`. VMIDs only
  from the lab's system range for kurnik (for example 7090-7092); check that
  they are free first.
- Nothing of the site is changed: no content type is added to an existing
  storage, no datacenter option, no host firewall rule. The import storage
  is a new directory storage of our own, on one node, removed at the end.
- The administrator token is used for setup, the uploads and teardown. Its
  secret is never printed or written to the report.
- Record for each step: the call or command, the HTTP status or exit code,
  Proxmox's message, the time it took.
- Before starting, record `pve-manager` and `qemu-server` versions of the node
  used.

## T1 Build the appliance image (jump host)

Use a scratch directory outside the repository.

1. Start from the Ubuntu 24.04 cloud image (`noble-server-cloudimg-amd64.img`,
   checksum from the release's `SHA256SUMS`).
2. With `virt-customize` (package `libguestfs-tools`; it works without KVM,
   only slower): install `qemu-guest-agent`, Docker, `kind`, `kubectl`, `clusterctl` v1.15 and a
   `kurnik` binary built from `main`; pre-pull the kind node image that
   `kurnik init` uses into the image's Docker (`docker save` on the jump
   host, `docker load` in a first-boot unit if pulling inside
   `virt-customize` is not possible).
3. A first-boot unit `kurnik-appliance-firstboot`:
   - mounts the second disk (`/dev/sdb`, formatted on first use) at
     `/var/lib/docker`;
   - makes a six-word setup code and a self-signed certificate, and writes
     the address, the certificate's SHA-256 fingerprint and the code into
     `/etc/issue` so the login prompt on the VM console shows them;
   - runs `kind create cluster --name kurnik` with the monitoring port
     published as `kurnik init` does, and records the time when the node is
     Ready in `/var/log/kurnik-appliance-firstboot.log`.
4. A user `kurnik` with the jump host's public key, for checking only.
5. Produce:
   - `kurnik-s10.qcow2` (`qemu-img convert -c`);
   - `kurnik-s10-a.ova`: a `streamOptimized` VMDK plus an OVF with BIOS
     firmware and an LSI Logic SCSI controller, a VMXNET3 NIC;
   - `kurnik-s10-b.ova`: the same with a `VirtualSCSI` (PVSCSI) controller
     and no NIC type given.
   Both OVFs declare two disks: the OS disk and an empty 40 GiB data disk.
6. Record the size of each file.

## T2 Prepare the lab (administrator token)

1. Pool `kurnik-s10`.
2. Directory storage `kurnik-s10-import`, on one node only, path under that
   node's local directory storage area, content `import,images`.

## T3 OVA import, as the wizard does it

For each of `kurnik-s10-a.ova` and `-b.ova`:

1. Upload to `kurnik-s10-import` (content `import`) with the API.
2. Read what Proxmox makes of it:
   `GET /nodes/<node>/storage/kurnik-s10-import/import-metadata?volume=kurnik-s10-import:import/<file>.ova`.
   Record the proposed disks, controller, firmware, NIC and any warnings.
3. Create the VM from that metadata the way the web wizard does
   (`import-from` on each disk), on the lab's shared storage, bridge of the
   lab network, pool `kurnik-s10`. Change nothing the metadata did not
   propose; if it does not boot, record why and then the smallest change
   that makes it boot.
4. Start it; note the time.

Optional, five minutes of a person: repeat one import by clicking through
Storage, Import in the Proxmox web interface, and note every field that had
to be changed by hand.

## T4 qcow2 import, the shell path

Upload `kurnik-s10.qcow2` to `kurnik-s10-import`, then create the VM with
`scsi0: <shared storage>:0,import-from=kurnik-s10-import:import/kurnik-s10.qcow2`,
a second empty 40 GiB disk, VirtIO SCSI, a VirtIO NIC. Start it.

## T5 First boot

For each VM:

1. Does the VM console show address, fingerprint and code before login?
   A person's glance in the web interface is enough; without one, read
   `/etc/issue` through the guest agent (`agent/file-read`) and note that
   the console itself was not seen.
2. Time from start to kind node Ready (from the first-boot log).
3. From the jump host: `curl -k https://<address>:30443/` reaches the
   published port (any answer, even 404, counts).
4. Memory and disk use inside the VM after first boot.

## T6 Replace the OS disk

On the qcow2 VM:

1. Create a namespace and a ConfigMap in the kind cluster.
2. Stop the VM, detach and delete the OS disk, import the same qcow2 again as
   a new OS disk (stands for a newer appliance version), keep the data disk.
3. Start it. Does the first-boot unit see the existing data disk and leave
   it alone? Does the kind cluster come back with the ConfigMap? How long?

## Teardown

Delete the three VMs with their disks, the uploads, the storage
`kurnik-s10-import` and its directory, and the pool `kurnik-s10`. List
`kurnik-s10*` objects afterwards; the list must be empty.

## Report

`dev-docs/spikes/reports/s10-<date>.md`: the versions, each step's result,
the OVF settings that worked, sizes and times, what proposal 0002 must
change, and whether the import path is good enough to be the default.
