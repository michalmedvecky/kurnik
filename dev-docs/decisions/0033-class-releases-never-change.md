# 0033 Class releases never change; a running cluster keeps its release

Status: accepted. The product owner chose on 2026-12-19 to refuse moving a running cluster to
another class release until an add-on hand-over exists (follow-up: issue 101). On 2026-12-22 the product
owner decided to build that hand-over: decision [0038](0038-class-moves.md) replaces the refusal once it is
released. The rest is to be approved by the leads of teams 1 and 4.

## Context

The lab run of the kubelet serving certificates (PR 95) changed the templates of class release
`standard-v0.1.0` in place. `kurnik init` on the lab installation stopped halfway: Cluster API
refused the change to the `KubeadmControlPlaneTemplate` ("spec.template.spec field is immutable"),
after the operator and the worker template were already updated and before the add-on set was.
The workers of a running cluster rolled to kubelets that ask for serving certificates, with no
approver to sign them.

Each class release also has its own add-on set, chosen by the label `kurnik.run/addon-set`, which
the operator sets only when it grants a cluster. Moving a running cluster to another class today
keeps the old add-on set under the new templates (for `standard-v0.2.0`: kubelets that ask for
serving certificates and no approver). Changing the label as well would not help: the Cluster API
add-on provider uninstalls a chart from a cluster that stops matching its `HelmChartProxy`, so the
cluster would lose its add-ons, Cilium among them, before the new set installs them.

## Decision

- A class release and its add-on set never change once they are on `main`. A change goes into a
  new release (here `standard-v0.2.0`). `classes/released.sha256` lists every released file with
  its checksum; a unit test fails when one changes or when a class or add-on file is not listed.
- `kurnik init` applies the add-on sets before the classes, applies every file even when one
  fails, and reports all failures at the end.
- The operator writes `kurnik.network.nodePrefixes` only for a cluster whose class declares the
  field: Cluster API refuses a variable value with a field its class does not declare.
- The admission webhook refuses to move a granted cluster to another class (`[ClassChange]`),
  with what to do instead (create a cluster of the new class and move the workloads). A cluster
  not granted yet may pick another class.
- The lab suite checks an upgrade: a cluster made before `kurnik init` of the new version keeps
  its machines, its class objects keep their resource versions, it keeps working, and the move to
  the new release is refused (`test/lab/upgrade_test.go`).

## Consequences

- An installation carries every class release it ever had; clusters stay on theirs. The
  administrator removes old releases that no cluster uses with `kurnik class prune` (issue 101).
  The installation ConfigMap lists them (`removedClassReleases`), so `kurnik init` leaves them out.
- Moving a running cluster to a new release (spec section 4, "move the cluster to a new release
  of the class") is not possible yet. It needs a hand-over of the add-on set that upgrades the
  charts in place instead of uninstalling them, and its own end-to-end test. Until then a tenant
  gets new add-ons and node settings only on a new cluster.
- Every later change to a class or an add-on, even a chart version, is a new release name.
