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
Every node gets 3 GiB (`KURNIK_LAB_NODE_MEMORY_GIB`).

CI installs without managed monitoring (`--monitoring=false`): its collector
checks are skipped anyway, because no gateway address reachable from tenant
networks is given (`--monitoring-address`).

Not covered here yet (follow-ups): managed monitoring; OIDC, as no identity
provider is installed; the narrow platform token, as the setup token is
Administrator on `/`, like the quick start's. The workflow skips pull
requests that change only documentation, so do not make its check required
as it is.

| Script | Does |
| --- | --- |
| `enable-kvm.sh` | Opens `/dev/kvm` to the runner user. |
| `node-image.sh` | Builds the node image with image-builder, as the quick start does. The workflow caches it per Kubernetes version and image-builder release. |
| `pve-up.sh` | Debian 13 container at 192.0.2.10 on bridge `kurnikbr0`, Proxmox VE installed in it; thin LVM `ci-thin` on a loop device, SDN zone `kurnik`, firewall on, token `kurnik@pve!ci`. Writes `environment.yaml` and `token` to `$WORK`. |
| `foreign.sh` | Tenant `ci-foreign` and a VM answering HTTP on 203.0.113.20, behind the firewall kurnik writes for node VMs (`foreignfw/` calls the operator's own code): the other tenant the isolation check needs. |
| `appliance-e2e.sh IMAGE` | The appliance end to end (issue #134), run by `.github/workflows/appliance.yml` after the image is built: vnet `kapp` (203.0.113.0/24) for it, the VM made with the `qm create` of `docs/appliance.md` (without a pool, with a cloud-init user and SSH key for the test), the setup wizard's API driven as its page does (setup code read through the guest agent, fingerprint compared with Proxmox's, a token that expires in an hour, discovery, `kurnik init`, the printed delete command run), a tenant in the installed kurnik, then the upgrade of `docs/appliance.md` (OS disk replaced, the wizard in upgrade mode, platform token unchanged, a second tenant). Not covered yet (issue #148): a workload cluster from the appliance, and uploading the image through the Proxmox API instead of copying it into `/var/lib/vz`. |
| `collect.sh` | Diagnostics on failure, uploaded as the artifact `e2e-diagnostics`. |

Networks are documentation ranges: 192.0.2.0/24 between the runner and
Proxmox, 198.51.100.0/24 for the suite's tenant, 203.0.113.0/24 for the
foreign one. The runner routes both tenant subnets through Proxmox, so the
kind management cluster reaches the workload clusters as in the lab.

The scripts change the machine's network and need root: run them only on a
throwaway machine with KVM.
