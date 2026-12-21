# Resources

Owned by team 5. What the teams may use: test systems, storage, address
ranges, accounts, registries. Nobody touches a system that is not listed here.

| Resource | What it is | Who may use it | How to reach it |
| --- | --- | --- | --- |
| Nested Proxmox VE in CI | Proxmox VE 9 installed in a privileged container on a GitHub-hosted runner (4 vCPUs, 16 GB, shared with the kind management cluster), made and thrown away by every run of `.github/workflows/e2e-proxmox.yml`; documentation addresses only. See `test/nested/README.md`. | Everyone, through the workflow | Only from that run's runner |

The spikes of phase P0 need a real Proxmox VE 9 cluster (spec
section 13, "Test environment"); team 5 asks the product owner for it with an
issue. Credentials never go into this file: it names where they are kept.
