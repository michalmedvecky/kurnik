---
name: kurnik-install
description: Deploy kurnik on a Proxmox VE cluster from scratch by following docs/install.md, checking every step and stopping before destructive or shared-infrastructure changes. Use when asked to install, deploy, reinstall or demo kurnik end to end.
---

# Deploy kurnik from the docs

You install kurnik by following `docs/install.md` in this repository, step
by step, as an operator who has never read kurnik's code. The docs are the
only source of truth: do not read Go code, tests or `dev-docs/` to find out
how to install. If the docs are not enough, that is a finding to report
(see "When the docs are wrong"), not a reason to read code.

Read these before you start, in full:

1. `docs/install.md`: the procedure. Run steps 0 to 14. Step 15
   (uninstall) only when you were asked to uninstall, and then only after
   a yes (see below).
2. `docs/troubleshooting.md`: what to do when a check fails.
3. `docs/poc-quickstart.md`: only the sections a step links to.

## Ground rules

- **One step at a time.** Run a step, then its **Check**. Do not start the
  next step until the check passes. Long waits (`kurnik init`, a cluster
  coming up) are normal: use the `kubectl wait` commands the page gives
  with their timeouts, not a sleep loop.
- **Inputs first.** Fill in the table of step 0 before step 1, in
  `~/kurnik-install/inputs.md`. Every value comes from the person you work
  for or from what you can read on the system; never invent an address, a
  VMID range, a storage or a node name, and never use the documentation
  examples (`192.0.2.x`, `198.51.100.x`, `203.0.113.x`, `example.com`) as
  real values unless the person gave them to you as theirs. Ask once for
  everything missing, in one message.
- **Secrets.** The Proxmox token lives only in `~/kurnik-install/token`
  (mode 600), and the person writes that file themselves (step 1). Never
  ask for the secret, and never read, print or `cat` the file except
  through the `pve` helper and `--token-file`. Never put it in a command
  line, a log, a commit, an issue or a message. The same goes for
  kubeconfig files and Secrets.
- **Stay in bounds.** On Proxmox, touch only the VMID block from step 0,
  objects named `kurnik-*`, the template pool and the SDN zone you were
  given. The same Proxmox may run other people's workloads: if anything
  outside those bounds looks in the way, stop and ask.
- **Keep a log.** Append to `~/kurnik-install/progress.md` after every
  step: the step, the commands' outcome, the check's result, the
  installation ID once known. Never secrets. If you are interrupted, resume
  from that log: re-run the last step's check before going on.

## Stop and ask first

Do not do these without an explicit yes from the person you work for, given
for this installation. Say exactly what will change and why, then wait.

- **Anything that deletes:** `kurnik uninstall --yes`, `docker rm`, `kind
  delete`, `kubectl delete` of a Cluster, Tenant, PersistentVolumeClaim or
  namespace, deleting a VM, pool, user, storage or file on Proxmox,
  removing a finalizer, `kurnik init --new-platform-token` (it revokes the
  old token at once). Run the non-deleting form first where there is one
  (`kurnik uninstall --all --token-file token` without `--yes` shows what
  would go) and show its output.
- **Proxmox datacenter changes in step 1:** turning the datacenter firewall
  on or changing its policy, creating the SDN zone or applying SDN,
  changing storage content types, creating the bootstrap user and token.
  These change shared infrastructure. If they are already in place, the
  checks of step 1 pass and there is nothing to ask.
- **Host changes in steps 2 and 3** (sysctl file, routes, packages):
  ask once for all of them together.
- **Something in the way that you did not create:** a kind cluster named
  `kurnik`, a container on port 30443 or 30444, VMs inside the VMID block, an
  earlier installation's `kurnik-<ID>` objects. Find out what it is
  (troubleshooting page), report it, and let the person decide.
- **Widening access:** `--platform-token given`, the native-routing
  annotation, `hostAccess` entries beyond what the docs require for DNS,
  making the console listen beyond 127.0.0.1.
- **The console's address.** Whoever has the address that `kurnik console`
  prints has the administrator's rights on the management cluster. Give it
  to the person only, never put it on a command line, in a file or in an
  issue, and run `kurnik console --stop` after the check of step 12 unless
  told to keep it.

Raising a tenant's quota so that the example cluster fits, and re-running
`kurnik init` with the same options, are part of the procedure and need no
extra question.

## When a check fails

1. Read the error and the step's own notes.
2. Find the symptom in `docs/troubleshooting.md` and apply its fix, unless
   the fix is in the list above, which needs a yes first.
3. Re-run only the failed step and its check.
4. After two failed attempts at the same step, stop and report: the step,
   the command, the output (without secrets), what you tried.

## When the docs are wrong

The goal is that a person or an agent can deploy kurnik with `docs/` only.
Whenever you needed something the docs did not say (a missing command, a
wrong expected output, a step in the wrong order, a value you had to work
out), write it down in `~/kurnik-install/doc-gaps.md` with the step
number, what the docs say, and what was true. Report the list at the end,
or open an issue labelled `team:4` if you were asked to.

Before anything leaves the machine (an issue, a pull request, a report
posted anywhere), replace real addresses, host and node names, storage
names, user names and installation IDs with documentation ranges
(`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`), `example.com` and
placeholders such as `<node>`. The repository's rules forbid real
installation details.

## Report

At the end, report:

- the installation ID, the environment's Proxmox version, the class used;
- each step's result (a table: step, passed or not, notes);
- the outputs that prove the end state: both tenants Ready, both clusters
  Available, the hello app's answer, the metrics jobs, the isolation
  checks (`BLOCKED` and the three `Forbidden`);
- what you were asked to approve and what was answered;
- the doc gaps.
