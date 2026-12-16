# Patches

Patch files kurnik carries against other projects, one folder per project
and release, applied in name order. Each is listed in
[PATCHES.md](../PATCHES.md) with its upstream pull request.

Apply to a checkout of the release, for example:

```shell
git clone --branch v0.9.2 https://github.com/ionos-cloud/cluster-api-provider-proxmox capmox
git -C capmox apply "$PWD/patches/capmox-v0.9.2/"*.patch
```
