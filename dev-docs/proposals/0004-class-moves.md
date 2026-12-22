# Proposal 0004: moving a running cluster to a newer class release

Status: **accepted** by the product owner on 2026-12-22, all three points of
section 9 as recommended ([decision 0038](../decisions/0038-class-moves.md)).
Until it is built, the webhook still refuses the move (`[ClassChange]`).

Date: 2026-12-21. Issue #101, release 0.3.

## 1. Summary

A cluster keeps the class release it was made with, so it never gets new
add-ons or node settings. Spec section 4 promises the move. What stops it is
one thing: the Helm add-on provider (CAAPH) uninstalls a chart when a cluster
leaves its add-on set, Cilium included.

**Recommendation:** build the move as an operator-driven sequence with an
**add-on hand-over**. The operator takes the old chart records out of CAAPH's
hands before it switches the cluster to the new set. CAAPH then finds the
existing Helm releases and upgrades them in place. No fork or patch of CAAPH
or Cluster API is needed, and the released classes and add-on sets stay as
they are.

A tenant starts the move by changing one line, `topology.classRef.name`. The
add-ons are upgraded first, then the nodes are replaced as in a Kubernetes
upgrade. The move goes forward only, to a newer release of the same class
family.

**It works.** In a throwaway run on a nested Proxmox, a running cluster was
moved from `standard-v0.1.0` to a test class newer than `standard-v0.3.0`. The
charts were upgraded in place, the control plane was replaced, then the
worker, in about six minutes. A volume kept its data.

**It is not yet free of an outage.** In all three runs a web application with
two replicas did not answer for 12 to 37 seconds. The cause seems not
to be the class move itself. The address of a `LoadBalancer` service is
announced by one node, and nothing hands it over before that node is removed.
So every Kubernetes upgrade and node replacement should have the same gap
today (not measured). The roadmap asks for a move
"without an outage", so the fix is part of this work (section 5).

*Update, 2026-12-22:* measured and fixed in class `standard-v0.3.1` (issue
#176, PR 177). The gap was 13 to 15 seconds in a Kubernetes upgrade and is now
under one second. During a move, the old nodes are still of the old class: a
cluster that leaves a release before `standard-v0.3.1` has the gap once more,
unless the operator adds the hook to its old machines.

## 2. Facts (checked 2026-12-21, in the sources of the pinned versions)

| Question | Finding | How checked |
| --- | --- | --- |
| What happens to charts on a plain switch of the add-on label? | CAAPH v0.6.6 deletes the `HelmReleaseProxy` of a cluster that stopped matching, and its finalizer uninstalls the chart. The new set installs it again from revision 1. | Source (`deleteOrphanedHelmReleaseProxies`) and a run of the real controller: the chart's objects were deleted and came back with new UIDs |
| Does CAAPH take over an existing Helm release? | Yes. A new `HelmReleaseProxy` with the same release name and namespace runs `helm upgrade` on what it finds. | Source (`InstallOrUpgradeHelmRelease`) and the same run |
| Can the old record go without an uninstall? | Yes. CAAPH uninstalls only while its finalizer is on the record, and it ignores changes to a record with the `cluster.x-k8s.io/paused` annotation. | The same run: same UIDs, Helm revision 2 |
| What if CAAPH restarts in the middle? | It puts the finalizer back even on a paused record. The upgrade still happened in place. The old record then hangs in deletion until the finalizer is removed again. | The same run, with CAAPH restarted between the two steps |
| Does Cluster API 1.15 allow the class change? | Yes, when the new class has the same kinds of templates, still has the worker classes in use, and accepts the cluster's variables. The old class must exist at that moment. | Source (`ClusterClassesAreCompatible`, Cluster webhook) |
| Can every node setting change? | No. The control-plane webhook allows files, commands, kubelet arguments, timeouts, API server settings and etcd settings. It refuses, among others, networking and the certificates directory. Everything changed between v0.1.0 and v0.3.0 is allowed. | Source (`KubeadmControlPlane` webhook) |
| Are nodes replaced control plane first? | Only for a change of the Kubernetes version. For a class change alone nothing holds the workers back. | Source (`computeMachineDeploymentVersion`) and the run: control-plane and worker machines were made at the same time (section 10) |
| Does CAPMOX v0.9.2 object? | No. Its webhook does not compare the old and new `ProxmoxCluster` beyond the endpoint rules, and new templates make new VMs. | Source |

## 3. How a move looks to a tenant

```yaml
spec:
  topology:
    classRef:
      name: standard-v0.4.0   # was standard-v0.3.0
```

1. `kubectl apply`. The webhook refuses at once what can never work, and says
   why: another class family, a release that does not list the present one
   (annotation `kurnik.run/moves-from` on the class, section 5), a class that does not offer
   the cluster's Kubernetes version, or a Kubernetes version change in the
   same edit. One step at a time keeps the cause of a failure clear.
2. The cluster shows what it waits for or is doing (section 4).
3. Add-ons are upgraded in place. Then every node is replaced, control plane
   first, with the usual drain and disruption budgets.
4. The cluster reports `Available` on the new release.

It works the same from GitOps, from `kubectl` and from the console, which can
add an "a newer release is available" hint and a button. Nobody moves a
cluster but its owner or an administrator. `kurnik init` of a new version
still touches no running cluster.

**What it costs.** Every node is replaced once. A cluster with three
control-plane nodes keeps its API. A cluster with one has the short API
interruption that every Kubernetes upgrade of it has. Workloads with two
replicas and a disruption budget stay up once the address problem of section
5 is fixed. A single pod with a volume restarts
on another node.

## 4. How it works

The admission webhook already pauses a cluster until the operator has granted
it (`kurnik.run/paused-by-platform`). The move reuses that.

| Step | What the operator does | If it stops here |
| --- | --- | --- |
| 1. Check | The webhook admits the new class and pauses the cluster. A cluster on which something is being rolled out is refused, because a paused cluster could never finish it. The operator checks again that all machines are up to date, and that all chart records are Ready. The quota covers the surge machine (it already reserves one per pool). | The cluster stays as it was, paused, with the reason shown. Setting the old class name back cancels the move; until step 5 the webhook allows that, and the operator then takes back what steps 3 and 4 did: nodes are no longer paused, and CAAPH makes its records again for the charts, which kept running. |
| 2. Snapshot | Takes an etcd snapshot if proposal 0005 (issue #115) is built. | As above. |
| 3. Hold nodes | Puts `cluster.x-k8s.io/paused` on the control plane and every `MachineDeployment`, so new templates replace nothing yet. | As above. |
| 4. Detach add-ons | On each old chart record whose release name and namespace are also in the new set: pause it, remove CAAPH's finalizer, and delete the record on the condition that it has not changed since. All are gone before step 5. Charts that the new set no longer has are left alone, so CAAPH uninstalls them properly. | The charts keep running. The operator goes on after a restart: each step can be repeated. |
| 5. Switch | In one update: the label `kurnik.run/addon-set`, the platform variables the new class declares, and no pause. CAAPH makes the new records and upgrades the charts. | A failed chart upgrade leaves the nodes held on the old release. The cluster works. The condition names the chart. |
| 6. Clean up | Repeats step 4 for an old record that CAAPH made at the last moment, and step 3 for a pool added since. | |
| 7. Release nodes | When every new record is Ready: releases the control plane, waits for it, then releases the pools. | A node that does not come up stops the rollout as in any upgrade. The old nodes stay. |

Step 7 gives the order that Cluster API gives only for version upgrades, and
it means new add-ons always run before new nodes ask for them. For example,
the approver of kubelet certificates runs before the first kubelet asks.

The phase is kept on the `Cluster` as an annotation the tenant cannot change
(the webhook already protects `kurnik.run/` annotations), and shown in its
conditions and as events.

**The dangerous moment.** CAAPH uninstalls a chart when it finds the chart's
record being deleted with its finalizer on. The first design left the deletion
to CAAPH, after the switch. The review of the implementation found that this
does not hold: when a cluster is unpaused, CAAPH reconciles every record it
has, without looking at the record's own pause, and puts the finalizer back.
The trial missed it because its cluster was never paused. So the operator now
deletes the records itself while the cluster is paused, when CAAPH makes no
new ones. If the finalizer came back in between, the deletion fails and is
tried again. This needs the right to delete chart records. An "adopt or
orphan" option in CAAPH would replace all of this. We offer that upstream
(decision 0007) and do not wait for it.

## 5. Rules for class releases

They add to decision 0033:

- **Each release names the releases a cluster may come from**, in the
  annotation `kurnik.run/moves-from` of its `ClusterClass`. Its add-on set must
  work on nodes of every one of them, because add-ons move first. If the
  add-on step of a move to release N fails, the nodes are still on N-1, so the
  fixed release N+1 names both.
- **A move is tested for each pair the release supports.** Helm cannot change
  some fields in place (a Deployment's selector, for example), and Cilium
  supports upgrades of one minor version at a time. If a chart needs a step
  in between, the release notes and the webhook name the release to go
  through.
- **A release may only change control-plane fields that the Cluster API
  webhook allows.** A unit test compares each class with the previous one.
- **Chart release names and namespaces stay the same** between releases. A
  renamed chart would be a removal plus an install.

**Load balancer addresses.** One node holds the lease that announces a service's
address (Cilium L2 announcements). When Cluster API removes that node, the
address is silent until the lease runs out and another node takes it. In run 3 the
lease was on the old worker, and the gap began when that worker was removed.
In run 2 the gap began when the old control-plane node was removed. Its lease
holder was not recorded, but in run 3, where the test class kept
control-plane nodes from announcing, their replacement went unnoticed.

Two changes, to be proven by the same probe:

1. The announcement policy skips control-plane nodes (tested in run 3) and
   nodes that are being removed. The operator marks such a node before its
   drain, through Cluster API's pre-drain hook, and waits until the lease has
   moved. Built since, in class `standard-v0.3.1` (PR 177).
2. If that is not enough, a shorter lease. It costs more API writes and only
   shortens the gap.

This also helps every Kubernetes upgrade, so it is worth its own issue and can
ship before class moves.

## 6. Going back

The recommendation is forward only. Until step 5 a move can be cancelled.
After that the way out is a fixed newer release, and the operator accepts a
move to it from a cluster whose add-on step failed.

Going back would need each add-on set to work on nodes of the *newer* release
as well, and Helm downgrades of Cilium and of custom resources, which upstream
does not promise. It would double the test matrix. The etcd snapshot of step 2
is not a way back either: it restores objects, not node settings.

## 7. Removing old releases

An installation keeps every release it ever had. `kurnik init --prune-classes`
would remove the class, its templates and its add-on set when no cluster uses
them. It is a flag and never happens on its own, because a tenant's manifests
in git may still name the old class. It refuses while any cluster uses the
release or is moving away from it, since Cluster API needs the old class
during the change.

## 8. Options not recommended, and the work

- **Changing charts in the released add-on set.** Breaks decision 0033: every
  cluster would change at once, on `kurnik init`, without its owner.
- **One `HelmChartProxy` per cluster, edited in place.** Clean for CAAPH, but
  each cluster's charts become operator-written objects, and existing clusters
  need this same hand-over once anyway to get there.
- **Re-parenting the old chart records to the new set.** The records' names
  and owners are CAAPH internals, and its own deletion of orphans races with
  the change.
- **Stopping CAAPH during a move.** Stops add-ons for every tenant.
- **The operator running Helm itself.** Replaces an upstream component we
  chose to reuse.
- **Staying with "make a new cluster and move the workloads".** Costs nothing
  to build. But volumes do not move between clusters today, so every tenant
  with data is stuck on an old release, including its security fixes.

| Step | Team | Size |
| --- | --- | --- |
| Webhook: replace the refusal with the rules of section 3 | 2 | 2 days |
| Operator: sequence of section 4 with conditions, events, restarts | 2 | 1-1.5 weeks |
| Unit tests against the real CAAPH binary (the rig used here), restart at every step | 2 | 3 days |
| Class rules of section 5 and their unit test | 1 | 1 day |
| e2e in the nested-Proxmox CI: a cluster of the previous release moves while an application and the API are probed every second; a chart that fails; an operator restart in the middle | 5 | 1 week |
| `kurnik init --prune-classes` | 4 | 2 days |
| Console: titles for the refusals (contract C6), newer-release hint, button | 4 | 2-3 days |
| Docs: how to move, what is interrupted | 4 | 1 day |
| Addresses move before a node is removed (section 5), with its own test | 1, 2 | 3-5 days |
| Upstream proposal to CAAPH | 3 | 2 days, then review time |

About five to six person-weeks (an estimate).

**Done when** the roadmap's gate holds: in CI a cluster moves from an older
release while its two-replica application answers throughout, and the refusal
test of `test/lab/upgrade_test.go` is replaced by the move.

## 9. Decisions for the product owner

Decided on 2026-12-22: yes to 1, forward only, and the cluster's owner may
start it.

1. **Build the move with the hand-over of section 4?** Recommended: yes, in
   0.3. It replaces your decision of 2026-12-19 to refuse.
2. **Forward only?** Recommended: yes (section 6). The alternative, going
   back one release, roughly doubles the release tests.
3. **Who may start it?** Recommended: the cluster's owner, by changing the
   class name, and never automatically. The alternative is that an
   administrator must first allow a release for a tenant.

## 10. Evidence

The code is on the throwaway branch `claude/spike-class-move-etcd-restore`,
which must not be merged: it switches the refusal off. It adds a test class
`standard-v0.3.1` (not the release of that name, which came later), which is
`standard-v0.3.0` with a restore hook and one
changed Cilium value, so that the chart is really upgraded.

**Local**, the real CAAPH v0.6.6 against an API server without nodes:

| Case | Chart objects | Helm revision |
| --- | --- | --- |
| Plain label switch | deleted, made again with a new UID | 1 |
| Hand-over | same UID | 2 |
| Hand-over, CAAPH restarted after the detach | same UID; old record hung until its finalizer was removed | 2 |

**Nested Proxmox VE 9 in CI**, one control-plane node and one worker, two
replicas of a web server behind a `LoadBalancer` service with a disruption
budget of one, one pod with a volume. Each address was asked once a second.

| | Run 1: everything released at once | Run 2: nodes held, then control plane, then worker | Run 3: as run 2, control-plane nodes announce no addresses |
| --- | --- | --- | --- |
| Charts | upgraded in place, Cilium's `DaemonSet` kept its UID, the approver was added | the same | the same |
| Order | control plane and worker replaced together | control plane first, worker after it | the same |
| Duration | 246 s | 372 s, of it 30 s an added wait | 397 s, the same wait included |
| Application down | 32 s, once | 37 s, once, while the old control-plane node was removed | from the removal of the old worker until the probe ended 12 s later, so at least 12 s |
| API down (one control-plane node) | 59 s in total, 16 s at most | 47 s in total, 14 s at most | 45 s in total, 14 s at most |
| Pod with a volume | back on the new node with its data | the same | the same |

Runs [1](https://github.com/michalmedvecky/kurnik/actions/runs/50888138012),
[2](https://github.com/michalmedvecky/kurnik/actions/runs/50911225936) and
[3](https://github.com/michalmedvecky/kurnik/actions/runs/50930299042). They
are marked failed or cancelled because of the later etcd part of the script,
not the move.

Not tested: three control-plane nodes, several pools, a chart whose upgrade
fails, an operator (the sequence was a shell script), pools under the
autoscaler (draft PR 171), and Cilium across a
minor version.
