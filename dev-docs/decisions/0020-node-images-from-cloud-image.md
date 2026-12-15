# 0020 Node images are built from the Ubuntu cloud image, then imported

Status: proposed by team 1 from the PoC, 2026-12-15.

## Context

image-builder's Proxmox target installs Ubuntu from the server ISO inside a
Proxmox VM. In the PoC lab it failed twice: packer's Proxmox plugin 1.2
dropped the `iso_file` setting the target uses, and with plugin 1.1.8 the
unattended install stopped at the apt mirror step. It also needs the build
machine to reach a DHCP network on the Proxmox side.

## Decision

Node images are built with image-builder's `qemu` target from the Ubuntu
cloud image (`build-qemu-ubuntu-2404-cloudimg`) on the build machine, with
`qemu-guest-agent` added. The image is uploaded to an `import` storage and
turned into a template in the template pool, tagged `kurnik-node-image` and
`kube-v<version>`. This is what `kurnik image` will do.

## Consequences

- Building needs KVM on the build machine, not a Proxmox VM or network.
- The image must contain `qemu-guest-agent`; without it CAPMOX waits for the
  agent forever.
- Tags are set after the VM is created: a token with rights on the pool only
  cannot set tags at creation time.
