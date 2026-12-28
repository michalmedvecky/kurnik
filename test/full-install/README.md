# test/full-install

Runs [Install kurnik, step by step](../../docs/install.md) as its reader would: every step in one
installation, five node VMs of the class's default sizes, the console in a browser, a cluster's backup and
restore, the uninstall. Workflow: `.github/workflows/full-install.yml`, every Saturday, by hand (**Actions**,
**Full install**, **Run workflow**) and for pull requests that change it. Owned by team 5. What a run proves,
and what it cannot, is in [install-proof.md](../../dev-docs/install-proof.md).

By default it builds kurnik from the commit that started it. To install a published release as the page's step 4
does, start it on the release's tag with the input `release` set to that tag; that is part of
[making a release](../../dev-docs/releasing.md).

Two jobs run side by side, on the Proxmox of [`test/nested`](../nested/README.md) and without one:

| Path | Does |
| --- | --- |
| `prepare.sh` | What the page expects to find: Proxmox, prepared by `test/nested/pve-up.sh`. The runner has 16 GiB of memory and the machines ask for 32, so this Proxmox says that it has 64, and swap, merging of equal pages and dropping the guests' page caches make up for it. |
| `steps/` | One script per step of the page, with its commands and its checks. `13b` follows [cluster-backup.md](../../docs/cluster-backup.md), `14b` opens the console in Chrome. A comment `DEVIATION` marks what the page does not say. |
| `browser/` | What `14b` clicks and expects, with Puppeteer. |
| `vm/` | The other job: steps 2 to 4 on an empty Ubuntu 24.04 in a VM of its own, then again after a restart. |
| `run.sh` | Runs a script, keeps its transcript, and shows its start and end as notices. |
| `diagnostics.sh` | Collects logs and objects after a failure, before the uninstall. |
| `verdict.sh` | Fails the job if any check failed. A step goes on after a failed check where it can, so that the uninstall is still tried. |

**When you change `docs/install.md`, change the step's script too.** The scripts read the Kubernetes version,
the class and the CAPMOX image from the page, and `vm/` runs the page's own blocks for the tools, the inotify limits
and the routes; the other commands are copies. A new Kubernetes version on the page also needs the default of
`.github/workflows/node-image.yml`, which builds the image. A run tests the commit
that started it.

**When a run fails,** GitHub writes to whoever last changed the schedule. The run's annotations name the failed
checks; its artifacts `transcripts-install` and `transcripts-host` hold every step's output and the console's
screenshots for 30 days.
