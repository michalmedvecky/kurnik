# 0036 A cluster picks its node OS with the class variable `nodeOS`

Status: proposed by team 1, 2026-12-22. The variable is public API, so the product owner decides.

## Context

Decision [0014](0014-ubuntu-first-flatcar-track.md) keeps Ubuntu LTS and brings Flatcar beside it.
Spike [S7](../spikes/reports/s7-2026-12-22.md) showed what differs: the node template, Ignition
instead of cloud-init, where the provider ID comes from, and a drop-in for `kubeadm.service`. Nothing
says how a cluster asks for one or the other.

## Decision

- The class has a variable `nodeOS`: `ubuntu` (default) or `flatcar`, for the cluster or as an
  override of one worker pool. It comes with class release `standard-v0.4.0`.
- A Flatcar template has the tag `os-flatcar` besides `kurnik-node-image` and `kube-v<version>`.
  Ubuntu's get no third tag: CAPMOX matches the exact set of tags, so the older class releases go on
  finding the Ubuntu template and never see the Flatcar one.
- `kurnik image import --os flatcar` makes that template. Its image is built from Flatcar's Proxmox VE
  image (`test/nested/node-image-flatcar.sh`), at a fixed Flatcar version, without console autologin.
- `kurnik init` turns on the feature gate `KubeadmBootstrapFormatIgnition` in the kubeadm bootstrap and
  control-plane providers, also in an existing installation.
- CI runs the lab suite on both.

## Alternatives

- **A class per OS** (`standard-flatcar`): no variable, but every later class (`standard-ha`, `hosted`)
  doubles, a cluster cannot mix pools, and the console lists families, not operating systems.
- **The administrator picks one OS per installation:** simplest for tenants, but changing the default
  before v1 (roadmap, v0.4.0) would then change existing installations.

## Consequences

- Flatcar becomes the default later by changing the variable's default in a new class release;
  existing clusters keep theirs.
- The gate is alpha in Cluster API. With it on, Ubuntu nodes are unaffected: their bootstrap format
  stays cloud-init.
- An installation has up to two templates per Kubernetes version.
- CI needs a second runner of about 40 minutes per run.
