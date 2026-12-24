# test

`e2e/` is the smoke test that deploys the operator to a kind cluster
(`make test-e2e`). It is not the end-to-end suite of the plan (work package
W2), which runs against a real Proxmox. Owned by team 5.

`lab/` is the PoC of that suite: `go test -tags=lab ./test/lab/` creates a
tenant, checks that an over-quota cluster is refused, creates a cluster,
serves a page from a volume behind a `LoadBalancer`, replaces the worker that
announces the address and measures how long the address is silent
(`lab/handover_test.go`), deletes the cluster and the tenant, and checks on Proxmox that nothing is left. It needs a
management cluster made by `kurnik init`; the environment variables are in
`lab/lab_test.go`.

With `KURNIK_LAB_RESTORE=1` (set in CI) the lab test also destroys the kind
management cluster after its workload checks and restores it with
`kurnik backup` and `kurnik restore` (`lab/restore_test.go`); deleting the
cluster and the tenant then runs against the restored cluster. With
`KURNIK_LAB_RESTORE_ROTATION=1` as well (CI on `main` and on manual runs),
the CSI token is rotated after the backup and its old token deleted on
Proxmox, so the restored cluster names a token Proxmox no longer knows and
the operator must make a new one (issue #143); this adds about 17 minutes.
`backup/kind.sh` checks backup and restore on kind alone, without Proxmox.

`lab/etcd_backup_test.go` and `lab/etcd_restore_test.go` run within the lab
test: they open a snapshot of the test's cluster from the object store, change
the cluster, restore it with `kurnik cluster restore` and check that the old
state is back, that the worker and the volume's data stayed and that the
download is closed. Then they restore the state from before that restore.

`lab/etcd_loss_test.go` (`KURNIK_LAB_ETCD_RESTORE=1`, a leg of its own in CI)
does the same with a cluster of its own, then deletes the data of most of its
etcd members and brings the dead cluster back from the newest snapshot. CI
gives it three control-plane nodes (`KURNIK_LAB_CONTROL_PLANES=3`) and an S3
store outside the installation.

`lab/move_test.go` (`KURNIK_LAB_MOVE=1`, a leg of its own in CI) moves a
running cluster from the oldest class release the newest one takes to a copy of
the newest one:
first to a copy with a broken chart, where no node may change, then on to a
good one. An application and the API are asked all the while. CI runs it with
one control-plane node and with three; three start from `standard-v0.3.0`, the
first class whose kubeadm waits long enough for a slow machine, so a move of
three from an older class is not tested. The one with one control-plane node has
two workers; after the move the worker that announces an address is restarted at
once, and another must take the address over. The cluster with three then loses a
control-plane node and its worker, one after the other: the VMs are switched
off, and the class's health checks must replace them
(`lab/node_failure_test.go`).

`lab/cis_test.go`, a step of the lifecycle test, runs kube-bench on a
control-plane node and a worker and compares what does not pass with the table in
`docs/cis-benchmark.md`. A class release that changes the results changes the
table.

`lab/upgrade_test.go` checks that `kurnik init` of a new version leaves a
running cluster alone (decision 0033): run it with `KURNIK_LAB_UPGRADE=before`
against the old installation, run `kurnik init` of the new version, then run
it with `KURNIK_LAB_UPGRADE=after`. The steps are in the test's comment.

`lab/kube_upgrade_test.go` moves a running cluster to the Kubernetes version
in `KURNIK_LAB_UPGRADE_TO`, for which the environment needs node templates,
(`KURNIK_LAB_KUBERNETES_VERSION` sets another version to start from; the
lifecycle test uses it too) and measures how long the API and a LoadBalancer address are silent. Then it
restores the snapshot from before the upgrade or, with
`KURNIK_LAB_MIXED_OS=1`, adds a pool of the other operating system. The
hosted cluster's test upgrades its workers with the same variable.

`lab/conformance_test.go` (`KURNIK_LAB_CONFORMANCE=1`) runs the conformance
tests of Kubernetes with
[hydrophone](https://github.com/kubernetes-sigs/hydrophone) against a new
cluster with two workers. `.github/workflows/conformance.yml` runs it weekly
for the classes `standard` and `hosted`.

`lab/rancher_test.go` (`KURNIK_LAB_RANCHER=<kubectl context>`) follows
`docs/rancher.md` with a Rancher outside the management cluster.
`.github/workflows/rancher.yml` runs it weekly.

`lab/sizing_test.go` (`KURNIK_LAB_SIZING=1`) measures what managed monitoring
costs on an installation, for `docs/monitoring-sizing.md`: series and
collector memory per cluster, and memory, CPU and volume use of Mimir, the
object store and the gateway, optionally under synthetic load
(`KURNIK_LAB_SIZING_LOAD`). The test's comment lists its options; run it
alone.

`lab/privileges_test.go` probes, with each of the tenant's Proxmox tokens,
that Proxmox refuses what the contract
"Proxmox privileges per component" (section 4) says it must: lines N1, N2,
N4, N5, N9, N10a and N10b, and the controls of N3 and N13. Every probe is
safe if Proxmox wrongly allows it (see the file's header). Its logic has
unit checks against a fake Proxmox that need no lab:
`go test -tags=lab -run 'TestPrivilege|TestClassify|TestForeign|TestChangeForm' ./test/lab/`, run by
`scripts/check`.

`full-install/` follows `docs/install.md` from its first step to its last in
one installation of the default size, weekly in CI; see its README.

`nested/` runs `lab/` in CI against a Proxmox VE that runs in a virtual
machine on the runner; see its README.
