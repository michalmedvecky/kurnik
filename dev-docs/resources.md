# Resources

Owned by team 5. What the teams may use: test systems, storage, address
ranges, accounts, registries. Nobody touches a system that is not listed here.

| Resource | What it is | Who may use it | How to reach it |
| --- | --- | --- | --- |
| Nested Proxmox VE in CI | Proxmox VE 9 installed in a privileged container on a GitHub-hosted runner (4 vCPUs, 16 GB, shared with the kind management cluster), made and thrown away by every run of `.github/workflows/e2e-proxmox.yml`; documentation addresses only. See `test/nested/README.md`. | Everyone, through the workflow | Only from that run's runner |
| Proxmox VE lab | The product owner's Proxmox VE 9 cluster: two nodes, shared LVM and node-local thin LVM. kurnik may put VMs on one node only. The cluster also runs systems that are not kurnik's. | Only the session the product owner has given the lab to, one end-to-end run at a time; others ask team 5 | Through a jump host in the lab's network. Its address, the API token and the ranges kurnik may use are kept there, not here. |

Rules for the lab: kurnik may touch only the VMIDs, pools, storage and SDN
zone the product owner granted; everything else on the cluster is off
limits. An installation the owner uses is left alone; a test installs its
own, with its own installation ID, and removes it.

What the systems cover, against the spec's test environment (section 13):

| Need | Nested Proxmox in CI | Lab |
| --- | --- | --- |
| Every pull request | yes, except those that change only docs | no |
| Shared LVM | no, thin LVM on one node | yes |
| Ceph or NFS | no | no |
| Two or more Proxmox nodes for kurnik's VMs (migration, HA restart, spreading a control plane) | no | no: one node granted, and the SDN zone is node-local |
| Powering a Proxmox node off | no | no, other systems run on it |
| A CI runner that reaches the Proxmox API | yes, the runner hosts it | no, one session at a time through the jump host |
| A routable address range | no, documentation ranges behind NAT | the range the owner granted |
| Speed and limits worth quoting | no | yes |

The rows without a "yes" are still open: team 5 asks the product owner for
them when a phase needs them.

Credentials never go into this file: it names where they are kept.
