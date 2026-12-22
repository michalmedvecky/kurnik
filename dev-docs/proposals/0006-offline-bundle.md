# Proposal 0006: installing without internet

Status: **draft**, waits for the product owner (section 7). Nothing is built.

Date: 2026-12-22. Work package W17, release 0.1, spec section 10.

## 1. Summary

Spec section 10 promises `kurnik bundle` and `kurnik load`: one archive that
installs and upgrades kurnik with egress blocked. None of it exists, and today
an installation pulls from nine hosts on the internet (section 2).

**Recommendation:** one mechanism for every image, a **containerd registry
mirror**. The site names one OCI registry. `kurnik load` fills it; the
management cluster's node and every workload node get a containerd
configuration that sends pulls of `docker.io`, `registry.k8s.io`, `quay.io` and
`ghcr.io` there. No image reference changes, so manifests, released classes
and digests stay as they are.

Charts cannot go that way and need an address of their own (section 4). This
is the one part to try first.

## 2. What is pulled today

Read from the manifests and the code on `main`, not from a blocked run.

| What | From | Pulled by |
| --- | --- | --- |
| Cluster API, its kubeadm providers, CAPMOX, IPAM, Helm add-on and Kamaji providers, cert-manager: manifests | GitHub releases | `clusterctl`, on the management host |
| Their images | `registry.k8s.io`, `quay.io`, `ghcr.io`, `docker.io` | the management cluster's node |
| kind's node image | `docker.io` | Docker, on the management host |
| The operator, the console | built on the host today, `ghcr.io` with the first release | the management cluster's node; Docker |
| Mimir, SeaweedFS, Kamaji | `docker.io` | the management cluster's node |
| CSI and cloud controller, their sidecars, the autoscaler, etcd of hosted clusters | `ghcr.io`, `registry.k8s.io` | the management cluster's node |
| Charts: cilium, raw, proxmox-csi-plugin, kubelet-csr-approver, metrics-server | five chart repositories, one of them OCI | the Helm add-on provider, in the management cluster |
| Images of those charts and of the metrics collector | `quay.io`, `registry.k8s.io`, `docker.io`, `ghcr.io` | **every workload node** |
| Kubernetes' own images | in the node image, except etcd 3.6.17, which `standard-v0.6.0` sets for Kubernetes 1.36 | control-plane nodes |
| The node image | built by the user, with packages from the internet | image-builder |

So a cluster that already runs keeps running without internet, but no new node
becomes Ready: Cilium's image is not in the node image.

## 3. Images: a mirror, not new names

containerd reads `/etc/containerd/certs.d/<registry>/hosts.toml`. With a host
entry that has `override_path`, `docker.io/grafana/mimir:3.2.7` comes from
`registry.example.com/kurnik/docker.io/grafana/mimir:3.2.7`.

| | Mirror | Rewriting every reference |
| --- | --- | --- |
| Released classes and add-on sets (decision 0033) | unchanged | a second version of each |
| Provider manifests | unchanged | `clusterctl`'s image override, and patches for the rest |
| Images a tenant uses | the same mirror serves them, if the site puts them there | not covered |
| Digests | stay valid, if whole image indexes are copied | the same |

Rules that follow:

- `kurnik load` copies the whole index of a multi-platform image, or a
  reference by digest no longer matches.
- `server` in `hosts.toml` is the mirror too. Otherwise containerd tries the
  internet after a miss and a missing image shows up as a time-out, not as "not
  found".
- `kurnik cluster restore` pulls etcd with `ctr`, which reads the mirror only
  with `--hosts-dir`; the restore script has to pass it.

**The workload nodes** need a class release with a platform variable for the
mirror's address and CA, written by the operator like `kurnik.network`. A
cluster gets it when it is made or moved to that class.

**The management cluster's node** gets the same files from `kurnik init`, on a
new installation before anything is pulled, on an existing one by writing into
the node. Whether kind's containerd reads that directory by default is part of the
trial.

## 4. Charts

The Helm add-on provider runs in a pod and takes its address from
`repoURL` in the add-on set. A containerd mirror does not help it. Options:

1. `kurnik init --registry` replaces the chart's host when it applies the
   add-on sets: `repoURL: oci://registry.example.com/kurnik/charts`. The
   released files do not change; the installed objects differ between sites.
   To check: that the provider upgrades a release in place when only `repoURL`
   changes, and does not install it again.
2. Charts from inside the management cluster, served by kurnik. Nothing for the
   site to do, but one more thing to run.

Recommended: 1, after a trial on kind.

## 5. The two commands

- `kurnik bundle --kubernetes-version v1.37.4 [--node-os ubuntu] -o FILE`
  writes a tar with an OCI image layout (images and charts), the providers'
  manifests as a `clusterctl` repository, the CLI, and a list of everything
  with digests, signed with the release. It needs internet, no Proxmox.
- `kurnik load --file FILE --registry registry.example.com/kurnik` checks the
  signature and every digest, then pushes. It refuses what is not signed.
- `kurnik init --registry registry.example.com/kurnik [--registry-ca-file F]`
  installs from there.

The list of images is made from the manifests and the constants in the code.
A test renders all add-on charts and fails on an image that is not listed.

Rough size: 3 to 4 GB of images and charts for one Kubernetes version, plus
about 2 GB for each node image. Estimated, not measured.

## 6. Test

A leg of the nested Proxmox suite: a registry beside the management cluster as
`s3.sh` runs one for backups, `kurnik bundle` and `load`, then the firewall
drops everything else from the tenant's network and from the kind node, and
`TestKubernetesUpgrade` runs: a new cluster, a page behind an address, an
upgrade. That is the exit criterion of phase P5.

## 7. Decisions for the product owner

1. **Is the offline bundle still part of 0.1?** It is the largest piece of 0.1
   that does not exist. Recommended: move it to 0.3, and say in 0.1's notes that
   it needs internet access. An outsider's first installation, which is the
   gate of 0.1, does not need it. Moving it changes spec sections 10 and 13.
2. **Tenant nodes reach the site's registry.** Every workload node must open a
   connection to it, which is a new thing a tenant can reach. Recommended:
   allow it, pull only, without a password; a password would have to be inside
   every workload cluster.
3. **May kurnik hand out node images?** The bundle is complete only with them,
   and they contain Ubuntu. Whether a changed Ubuntu image may be published
   depends on Canonical's rules for its trademarks; this needs someone to read
   them. The appliance image has the same question. Until then the user builds
   node images on a machine with internet and carries them over.

## 8. Order of work

1. Trial on kind: the provider with a changed `repoURL`, `hosts.toml` in the
   kind node.
2. Contract of the archive in `dev-docs/contracts/bundle.md`.
3. `kurnik bundle` and `kurnik load`.
4. `kurnik init --registry` for the management cluster and the charts.
5. The class release with the mirror variable.
6. The test leg, then `docs/offline.md`.
