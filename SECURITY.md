# Security policy

## Reporting a vulnerability

Report privately through
[GitHub private vulnerability reporting](https://github.com/michalmedvecky/kurnik/security/advisories/new),
not in a public issue. The project has one part-time maintainer and promises
no response time; reports are read before anything else.

## Supported versions

kurnik is pre-release. `v0.1.0-rc.1` is a candidate to try: fixes land on
`main` and in the next candidate or release. No release is supported until
`v0.1.0`.

## What counts

In scope:

- A tenant that reads, reaches or changes anything outside its pool, network
  or namespace, or exceeds its quota.
- A Proxmox credential readable from inside a workload cluster or by another
  tenant.
- Bypassing the admission webhooks.
- Unsigned or unverified content accepted by `kurnik load`.

Not vulnerabilities here: flaws in the projects kurnik ships (Cluster API,
CAPMOX, Kamaji, Cilium and others). Report those upstream; tell us too if a
kurnik release pins an affected version.
