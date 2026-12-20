# test/nested

Runs the lab suite (`test/lab`) in CI against a throwaway Proxmox VE 9 that
runs as a KVM virtual machine on the GitHub-hosted runner, so a pull request
shows regressions without the real lab. Workflow:
`.github/workflows/e2e-proxmox.yml`. Owned by team 5.

Three levels of virtual machines: the runner, Proxmox in it, the cluster
nodes in Proxmox. GitHub's standard Linux runners have `/dev/kvm` with nested
virtualization. A public repository's runner has 4 vCPUs and 16 GB: Proxmox
gets 4 vCPUs and 9 GiB, and every node 3 GiB (`KURNIK_LAB_NODE_MEMORY_GIB`).
The rest stays for the management cluster in kind: with less, the runner
swaps and nodes boot too slowly for kubeadm. Proxmox returns memory its VMs
freed to the runner (free page reporting).

CPU is the scarce part: nodes at the third level boot slowly. So CI installs
without managed monitoring (`--monitoring=false`); its collector checks were
skipped anyway, because no gateway address reachable from tenant networks is
given (`--monitoring-address`).

Not covered here yet (follow-ups): managed monitoring; OIDC, as no identity
provider is installed; the narrow platform token, as the setup token is
Administrator on `/`, like the quick start's. The workflow skips pull
requests that change only documentation, so do not make its check required
as it is.

| Script | Does |
| --- | --- |
| `enable-kvm.sh` | Opens `/dev/kvm` to the runner user. |
| `node-image.sh` | Builds the node image with image-builder, as the quick start does. The workflow caches it per Kubernetes version and image-builder release. |
| `pve-up.sh` | Debian 13 VM at 192.0.2.10 on bridge `kurnikbr0`, Proxmox VE installed in it; thin LVM `ci-thin`, SDN zone `kurnik`, firewall on, token `kurnik@pve!ci`. Writes `environment.yaml` and `token` to `$WORK`. |
| `foreign.sh` | Tenant `ci-foreign` and a VM answering HTTP on 203.0.113.20, behind the firewall kurnik writes for node VMs (`foreignfw/` calls the operator's own code): the other tenant the isolation check needs. |
| `collect.sh` | Diagnostics on failure, uploaded as the artifact `e2e-diagnostics`. |

Networks are documentation ranges: 192.0.2.0/24 between the runner and
Proxmox, 198.51.100.0/24 for the suite's tenant, 203.0.113.0/24 for the
foreign one. The runner routes both tenant subnets through Proxmox, so the
kind management cluster reaches the workload clusters as in the lab.

The scripts change the machine's network and need root: run them only on a
throwaway machine with KVM.
