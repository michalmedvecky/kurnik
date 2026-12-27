# appliance

The kurnik appliance: a disk image (qcow2, or an OVA made from it) that an
administrator imports into Proxmox VE and starts, to install kurnik from
inside Proxmox
([proposal 0002](../dev-docs/proposals/0002-proxmox-appliance.md)). Built and tested in CI by
[`.github/workflows/appliance.yml`](../.github/workflows/appliance.yml).
Owned by team 5 (build, CI, signing); the console parts are team 4's.

| Path | Does |
| --- | --- |
| `build.sh VERSION OUT` | Builds `kurnik-appliance-VERSION.qcow2`, its `.sha256`, the SBOMs and `.env` (what it ships). |
| `smoke.sh IMAGE WORK` | Boots the image in QEMU as Proxmox would, checks it, replaces the OS disk, checks that state survived. |
| `make-ova.sh IMAGE OVA` | Makes the OVA from the qcow2: both disks on SATA, which is what lets it boot with what Proxmox proposes (issue #137). `test/nested/ova-e2e.sh` imports and boots it. |
| `versions.env` | Every pinned input: Ubuntu cloud image (URL and SHA-256), kind, kubectl, clusterctl, CAPMOX. |
| `test-network.sh` | Checks the network dialog against a scratch directory; runs in seconds, no VM. |
| `guest/install.sh` | Runs once inside the build VM: packages, payload, units, clean-up. |
| `rootfs/` | Files copied into the image as they are: units, scripts, cloud-init settings. |

## What is in the image

- Ubuntu 24.04 cloud image (pinned release), `docker.io`,
  `qemu-guest-agent`, unattended security updates on.
- `/usr/local/bin`: `kurnik` (built with the image's version), `kind`,
  `kubectl`, `clusterctl`.
- `/opt/kurnik/images`: the operator image
  (`ghcr.io/michalmedvecky/kurnik-operator:VERSION`), the patched CAPMOX
  image and kind's node image, as archives.
- `/etc/kurnik/appliance.env`: `KURNIK_VERSION`, `KURNIK_OPERATOR_IMAGE`,
  `KURNIK_CAPMOX_IMAGE`, `KIND_NODE_IMAGE`. `kurnik setup` takes its
  defaults from these and passes them on to `kurnik init`. Running
  `kurnik init` by hand, load them first (`set -a; . /etc/kurnik/appliance.env`)
  or kind pulls its own node image.
- Default user `kurnik` (sudo, no password; SSH key from the cloud-init
  drive).

No node template image yet: `kurnik image import` still needs one built with
image-builder (docs/poc-quickstart.md).

## The data disk and the units

Everything that must outlive the OS disk is on the second disk, so a new
appliance version replaces the OS disk and keeps the data (S10 test T6).

| Unit | Does |
| --- | --- |
| `kurnik-appliance-disk` | Before Docker, SSH and cloud-init: finds the data disk (label `kurnik-data`, or the first empty non-OS disk, formatted then), mounts it at `/var/lib/kurnik-data` and binds `/var/lib/docker`, `/var/lib/containerd`, `/var/lib/kurnik-appliance` and `/root/.kube` from it. Restores the SSH host keys from it, or saves new ones to it. Writes `formatted`, `kept`, `missing` or `failed` to `/run/kurnik-appliance/disk`. |
| `kurnik-appliance-images` | Loads `/opt/kurnik/images/*.tar` into Docker, once per appliance version. |
| `kurnik-appliance-kind` | Starts the kind node `kurnik-control-plane` at boot, if `kurnik init` made it, and stops it cleanly before Docker stops: kubelet, then the node's containers, then the node, within 120 s (else Docker kills it, exit 137). Logs to `/var/lib/kurnik-appliance/appliance.log`: `node stopped cleanly in N s` or `node did not stop cleanly`. |
| `kurnik-appliance-network` | Restores network settings saved on the data disk. With no address 60 s after boot (no DHCP, no cloud-init drive), runs the network dialog on the Proxmox console (tty1) before the login prompt. See below. |
| `kurnik-appliance-banner` | Writes the address part of the VM console banner, `/etc/issue.d/10-kurnik-address.issue`. |
| `kurnik-backup.timer` | Runs `kurnik-backup.service` hourly: `kurnik backup --config /var/lib/kurnik-appliance/backup/config.json` (decision 0034, issue #145). The service does nothing until that file exists; the setup wizard writes it after a first backup that works. Enabled in every image. |
| `kurnik-setup` | The setup wizard, `kurnik setup --listen :443 --state-dir /var/lib/kurnik-appliance` (issue #132). Enabled only when the `kurnik` binary has the `setup` command. It runs at every boot and exits at once when there is nothing to do; after a new OS disk with a newer version it serves the upgrade wizard (#133). It writes its own banner part, `50-kurnik-setup.issue`. |

## Network without DHCP or cloud-init

The usual way to give the appliance an address is a Proxmox cloud-init drive
(IP Config, DNS, SSH key). Without one, and without DHCP, the appliance asks
on its console: open the VM's Console in Proxmox after start. The dialog,
`kurnik-appliance-network`, asks for:

- the network device, if the VM has more than one;
- address with prefix length (`192.0.2.10/24`), gateway, DNS servers;
- optionally an SSH public key for the user `kurnik` (the only way to sign in
  without cloud-init).

It writes `/etc/netplan/60-kurnik-appliance.yaml` (the device matched by MAC
address), turns cloud-init's network configuration off, applies the settings
and saves them and the key under `/var/lib/kurnik-data/network`, so a
replaced OS disk gets them back. IPv4 only; anything else through cloud-init.
Ctrl-C skips it; the console banner then says how to get it back.

With neither saved settings nor a cloud-init drive, it first tries DHCP on
every device (Ubuntu turns cloud-init off then, and nothing else would). That
file is under `/run/netplan`, so a drive added later wins at the next boot.

```sh
sudo kurnik-appliance-network                       # ask
sudo kurnik-appliance-network --address 192.0.2.10/24 --gateway 192.0.2.1 \
  --dns "192.0.2.53 192.0.2.54" --ssh-key "ssh-ed25519 AAAA... admin" --yes
sudo kurnik-appliance-network --reset && sudo reboot # back to cloud-init/DHCP
```

The image does not create the kind cluster: `kurnik init` does, as
everywhere else, with the shipped node image (`KIND_NODE_IMAGE`).

## Build it yourself

On Linux with KVM:

```sh
sudo apt-get install qemu-system-x86 qemu-utils cloud-image-utils e2fsprogs
appliance/build.sh dev-local /tmp/appliance-out
appliance/smoke.sh /tmp/appliance-out/kurnik-appliance-dev-local.qcow2 /tmp/appliance-smoke
appliance/make-ova.sh /tmp/appliance-out/kurnik-appliance-dev-local.qcow2 /tmp/appliance-out/kurnik-appliance-dev-local.ova
```

Docker and Go are needed too; `syft` on `PATH` adds the SBOMs. The build
takes about 15 minutes, most of it the two image builds and compression.

## Releases

On a `v*` tag the workflow builds and smoke-tests the image and, when the
repository variable `PUBLISH_APPLIANCE` is `true`
([releasing](../dev-docs/releasing.md)), signs it with
cosign (keyless, the workflow's GitHub identity) and attaches to the tag's
release (made as a draft when missing): the qcow2 and the OVA, each with its
`.sha256` (pasted into Proxmox's Download from URL dialog) and
`.sigstore.json` bundle, the SBOMs
(`.sbom.tar.gz`: SPDX for the OS and each shipped image) and the `.env`.
Check a download:

```sh
cosign verify-blob --bundle kurnik-appliance-v0.2.0.qcow2.sigstore.json \
  --certificate-identity-regexp '^https://github.com/michalmedvecky/kurnik/.github/workflows/appliance.yml@refs/tags/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  kurnik-appliance-v0.2.0.qcow2
```
