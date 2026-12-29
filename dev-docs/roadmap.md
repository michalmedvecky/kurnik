# Roadmap to 1.0

Status: accepted by the product owner on 2026-12-21; the appliance was added to 0.2 the same day. Releases after 0.2
were not planned before; this page plans them. The
[specification](spec/spec.md) and the [plan](plan.md) stay the source for
0.1 and 0.2. Each release has a GitHub milestone of the same name.

1.0 does not mean more features. It is a promise: a stable API, tested
upgrades and tested recovery after a disaster. Everything else stays in
"Later" (spec section 13) until someone needs it.

## Releases

`v0.1.0` is made from `main` when the work of 0.2 is done, so it holds what the table lists under
v0.1.0 and v0.2.0, and of v0.3.0 everything but the offline bundle.

| Release | Content | Gate |
| --- | --- | --- |
| [v0.1.0](https://github.com/michalmedvecky/kurnik/milestone/1) | The rest of phases P3 to P6: autoscaler (S4), Kamaji and the class `hosted` (S6), Flatcar as a choice of node OS (S7), signed releases, docs. The management cluster runs in kind, with `kurnik backup` and `kurnik restore`; installing needs internet access ([decision 0041](decisions/0041-scope-of-0.1.md)) | The exit criteria of spec section 13; an outsider installs kurnik from the docs on their own Proxmox |
| [v0.2.0](https://github.com/michalmedvecky/kurnik/milestone/2) | Web console and managed monitoring (spec section 13a); kurnik as a Proxmox VM appliance, shipped as a qcow2 image (proposal 0002, [#112](https://github.com/michalmedvecky/kurnik/pull/112)) | A tenant user who has never used `kubectl` creates a cluster, sees its health and gets an alert; the appliance image is imported into a nested Proxmox in CI, set up and upgraded |
| [v0.3.0](https://github.com/michalmedvecky/kurnik/milestone/3) | Day 2: etcd backup and restore of workload clusters, moving a running cluster to a newer class release (#101), kubeconfig with a limited lifetime, the appliance as an OVA (#137), the offline bundle ([#231](https://github.com/michalmedvecky/kurnik/issues/231)) | An installation and an upgrade pass with egress blocked; the end-to-end suite destroys and restores the management cluster and a workload cluster; a cluster moves from an older class release without an outage |
| [v0.4.0](https://github.com/michalmedvecky/kurnik/milestone/4) | Stabilisation: `kurnik.run/v1beta1` with conversion webhooks, Flatcar as the default node OS ([#246](https://github.com/michalmedvecky/kurnik/issues/246)), upgrade from release N-1 to N in CI, import into a Rancher outside the management cluster ([decision 0044](decisions/0044-rancher-outside.md)), CIS results per release; optional add-ons and an events view in the console if time allows | No incompatible API change during the 0.4 line; upgrade from 0.3 to 0.4 without manual steps |
| [v1.0.0](https://github.com/michalmedvecky/kurnik/milestone/5) | `kurnik.run/v1`, measured limits, security review | The criteria below |

After 0.1, release not chosen yet ([decision 0041](decisions/0041-scope-of-0.1.md)):
the management cluster on Proxmox
([#232](https://github.com/michalmedvecky/kurnik/issues/232)), and
`standard-ha` with HA registration and anti-affinity
([#233](https://github.com/michalmedvecky/kurnik/issues/233)). Shared LVM
becomes a supported storage when the tests of #234 pass. Tenants' own alert
rules come after 0.2 ([#288](https://github.com/michalmedvecky/kurnik/issues/288),
[decision 0047](decisions/0047-tenants-choose-alert-receivers.md)).

## Criteria for 1.0

- `kurnik.run/v1` and a written deprecation policy: what may change, and how
  long ahead it is announced.
- Upgrade from the last 0.x release and between 1.x minor releases runs in CI,
  on the nested Proxmox and on hardware.
- The suite passes on a Proxmox cluster of several nodes with shared LVM
  ([#234](https://github.com/michalmedvecky/kurnik/issues/234)).
- Recovery after losing the management cluster, hosted clusters included, is
  part of the end-to-end suite.
- No carried patch without a decision: merged upstream, or a fork decided
  under [decision 0007](decisions/0007-upstream-first-patches.md).
- Measured limits of one installation (tenants, clusters, nodes), published in
  the docs.
- Security review: a threat model, an independent check of tenant isolation,
  CIS results.
- At least one external installation in production for several months.
- Bus factor: a second maintainer, or the risk stated in the README.

## What kurnik deliberately does not add

Compared with Rancher Manager (v2.16, checked 2026-12-21), kurnik leaves out
projects inside workload clusters, its own GitOps engine, an application
catalogue, a logging stack, a service mesh, importing clusters it did not
create, and an agent that proxies `kubectl`. Each of them would add state or
an agent to a platform that has neither. Users who want them layer them on,
and a Rancher that runs elsewhere can import kurnik clusters one by one
([decision 0044](decisions/0044-rancher-outside.md)).

Not decided for 1.0 and left in "Later": the RKE2 flavour and volume
snapshots.
