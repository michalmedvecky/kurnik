# Security policy

## Reporting a vulnerability

Report privately through
[GitHub private vulnerability reporting](https://github.com/michalmedvecky/kurnik/security/advisories/new),
not in a public issue. The project has one part-time maintainer and promises
no response time; reports are read before anything else.

## Supported versions

The newest release, now `v0.1.0`, gets security fixes: they land on `main` and
in the next release. Older releases and candidates get none.

## What counts

In scope:

- A tenant that reads, reaches or changes anything outside its pool, network
  or namespace, or exceeds its quota.
- A Proxmox credential readable from inside a workload cluster or by another
  tenant.
- Bypassing the admission webhooks.
- Unsigned or unverified content accepted by `kurnik load` (planned for 0.3).

Not vulnerabilities here: flaws in the projects kurnik ships (Cluster API,
CAPMOX, Kamaji, Cilium and others). Report those upstream; tell us too if a
kurnik release pins an affected version.
