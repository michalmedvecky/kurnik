# test/nested

Runs the lab suite (`test/lab`) in CI against a throwaway Proxmox VE 9 on the
GitHub-hosted runner, so a pull request shows regressions without the real
lab. Workflow: `.github/workflows/e2e-proxmox.yml`. Owned by team 5.

Proxmox runs in a privileged systemd container, not in a VM: the runner is
itself a VM, and a cluster node in a VM in a VM booted 5-8 times slower than
one level up (measured: the guest agent answered after 114-326 s instead of
about 20 s), too slow for the class's 15-minute node startup timeout. The
container shares the runner's kernel, so the script loads the modules
Proxmox needs (bridge netfilter, ipset, tun, thin provisioning) there, and
stands in a dummy package for Proxmox's own kernel. GitHub's standard Linux
runners have `/dev/kvm`; a public repository's runner has 4 vCPUs and 16 GB.
Every node gets 3 GiB (`KURNIK_LAB_NODE_MEMORY_GIB`). The legs with three
control-plane nodes give each 2 GiB and leave the foreign tenant's VM out: up
to five node VMs run at a time there. The CPUs are the limit: with the
kernel's memory sharing (KSM) scanning fast, a third control-plane node did not
join in time.

The suite runs in several legs, side by side: with Ubuntu nodes and with
Flatcar nodes (`KURNIK_LAB_NODE_OS`), with the class move test alone
(`TestClassMove`; `move-ha` with three control-plane nodes), with restores of
such a cluster's etcd from a site's own S3 store (`restore-ha`, `TestEtcdRestore`; on Flatcar
in pull requests, on Ubuntu on `main`), with a hosted control plane, and one that upgrades
Kubernetes for each operating system. The last three also import the node
templates of the next version (VMIDs 7003 and 7004) and set
`KURNIK_LAB_UPGRADE_TO`.

In the legs `move` and `upgrade-ubuntu` the tenant's owner works in the web
console (`KURNIK_LAB_CONSOLE`): a browser starts the moves, the upgrade, a new
backup schedule and the restore, follows them on the cluster's page, and
deletes a cluster that has a volume to be kept (`console/scripts/drive.mjs`). The other legs do the same with `kubectl` and
`kurnik`. A change of the console alone does not start this workflow.

In the leg `ubuntu` the console runs in the management cluster
(`kurnik init --console-url`, `KURNIK_LAB_CONSOLE_URL`): the owner, the administrator and the
stranger sign in with a browser (`console/scripts/sign-in.mjs`), and again after
the management cluster is restored.

CI installs what a real installation has: managed monitoring at 192.0.2.1,
sized for 20000 series; an identity provider (Dex, `idp.sh`), at which the
suite signs in to the workload cluster as an owner and as a stranger; and
the narrow platform token, which `kurnik init` makes with the setup token.
Pinned here: the Debian, Dex, Garage and nginx images by digest, `clusterctl` and the
Proxmox keyring by checksum, image-builder and CAPMOX by release tag. The
images kurnik installs are pinned by digest, except those of cert-manager and
of released add-on sets; the suite's own are pinned by tag. Proxmox's packages are not pinned: each run gets the current ones, on purpose.

The workflow skips pull requests that change only documentation, except the two
files the suite reads (the CIS benchmark), so do not
make its check required as it is.

| Script | Does |
| --- | --- |
| `enable-kvm.sh` | Opens `/dev/kvm` to the runner user. |
| `node-image.sh` | Builds the node image with image-builder, as the quick start does. `.github/workflows/node-image.yml` builds it and caches it per Kubernetes version, image-builder release and script, for both workflows that make clusters. |
| `node-image-flatcar.sh` | Builds the Flatcar node image with image-builder from Flatcar's Proxmox VE image. |
| `pve-up.sh` | Debian 13 container at 192.0.2.10 on bridge `kurnikbr0`, Proxmox VE installed in it; thin LVM `ci-thin` on a loop device, SDN zone `kurnik`, firewall on, token `kurnik@pve!ci`. Writes `environment.yaml` and `token` to `$WORK`. |
| `idp.sh` | Dex in a container beside the management cluster, `https://192.0.2.1:5556/dex`, with an owner, a stranger and an administrator. ADDRESS puts it elsewhere. |
| `s3.sh` | Garage behind nginx in containers beside the management cluster, `https://192.0.2.1:8333`, as a site's own S3 store: another product than the bundled SeaweedFS, a region of its own and a certificate of a private CA (`kurnik init --monitoring-s3-endpoint`, `-region`, `-ca-file`). |
| `rancher.sh` | Rancher in a kind cluster of its own, `https://192.0.2.50`, context `kind-rancher`, for `TestRancherImport` (`.github/workflows/rancher.yml`). |
| `foreign.sh` | Tenant `ci-foreign` and a VM (of the node image, Ubuntu or Flatcar) answering HTTP on 203.0.113.20, behind the firewall kurnik writes for node VMs (`foreignfw/` calls the operator's own code): the other tenant the isolation check needs. |
| `appliance-e2e.sh IMAGE NODE-IMAGE VERSION` | The appliance end to end (issues #134, #148), run by `.github/workflows/appliance.yml` after the image is built: vnet `kapp` (203.0.113.0/24) for it, the image downloaded into the Import storage through the Proxmox API as *Download from URL* does (a wrong checksum refused for that reason and nothing kept, the task followed on the node its UPID names), the VM made with the `qm create` of `docs/appliance.md` (without a pool, with a cloud-init user and SSH key for the test), the setup wizard's API driven as its page does (setup code read through the guest agent, fingerprint compared with Proxmox's, a token that expires in an hour, discovery, `kurnik init`, the printed delete command run), the node template imported from the runner with the appliance's environment file at the VMID the wizard suggests, a tenant and a cluster of two 3 GiB nodes made by the appliance (nodes Ready, the cluster's agent sending to the appliance's gateway on port 30443 with no sample refused), then the upgrade of `docs/appliance.md` (the image uploaded through the API, OS disk replaced, the wizard in upgrade mode, platform token unchanged, the cluster still Available and sending metrics, a second tenant). |
| `ova-e2e.sh OVA` | The appliance's OVA imported as the Proxmox UI does it, with only what Proxmox proposes, a storage and a bridge (issue #137): boots, gets an address from DHCP, serves the wizard, keeps its state on the second disk. Own job of `.github/workflows/appliance.yml`. |
| `collect.sh` | Diagnostics on failure, uploaded as the artifact `e2e-diagnostics-<leg>`. |

Networks are documentation ranges: 192.0.2.0/24 between the runner and
Proxmox, 198.51.100.0/24 for the suite's tenant, 203.0.113.0/24 for the
foreign one. The runner routes both tenant subnets through Proxmox, so the
kind management cluster reaches the workload clusters as in the lab.

The scripts change the machine's network and need root: run them only on a
throwaway machine with KVM.
