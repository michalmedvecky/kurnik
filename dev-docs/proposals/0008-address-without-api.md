# Proposal 0008: LoadBalancer addresses while the API is away

Status: **accepted** by the product owner on 2026-12-23: option D, MetalLB, released
only if the checks of section 6 pass. Nothing is built yet.

Date: 2026-12-23. Issue #197.

## 1. Summary

An application in a cluster can go silent although it runs: its
`LoadBalancer` address is announced by one node, and with Cilium that node
needs the cluster's API to go on announcing. During a restore, or while a
single control-plane node is down, the address may go silent until the API is
back.

**Recommendation: announce addresses with MetalLB instead of Cilium, in the
next class release.** MetalLB does not need the API to go on announcing, and
in our measurements another node also took over from a dead one in 6 to 8
seconds instead of 18 to 22. The price is one more component in each cluster,
about 20 to 70 MiB of memory per node.

The alternative without a new component was option A (leave it): the case is
rare and documented.

## 2. What happens today

A node announces an address only while it holds a lease, an object in the
cluster's API. Without the API it cannot renew the lease, and Cilium stops
answering for the address within 30 seconds. From then on the address works
only as long as the router remembers the node. That depends on the router and
on the traffic, so the result varies.

It concerns every outage of the API: a restore of etcd, a single control-plane
node that is down, lost quorum, and hosted clusters while the management host
is down. An upgrade or a class move is not such a case: the API is away for
some 20 seconds at most.

## 3. Measurements

Nested Proxmox in CI, class `standard-v0.6.0`, one control-plane node and two
workers with one pod each, two requests per second. "Silent" is a gap of two
seconds or more. "Router forgets" means that we removed the address from the
router's neighbour table, as a router does by itself sooner or later. The two
restore rows are from `standard-v0.5.0` and the tests of #194.

| Case | Cilium 1.20.5 (today) | MetalLB 0.16.2 |
| --- | --- | --- |
| Restore of a working cluster, API away about 2 min | none in about half of the runs, else 47 s to 1 min 18 s | not measured |
| Control plane dead, then restored | 8 s to about 4 min | not measured |
| API away for 6 min, router keeps the address | none | none |
| API and etcd stopped for 6 min, router forgets the address after 2 min | 4 min 8 s, until the API was back | none |
| Control-plane VM off for 6 min, router forgets the address after 2 min | 4 min 38 s, until the API was back | none |
| The announcing node dies | 18 s, 20 s and 22 s | 6 s, 7 s and 8 s |
| The announcing node dies while the API is away | no other node can take over (by design, not measured) | 5 s and 7 s |

After a node died there were further gaps of 2 to 7 seconds, with both, until
about 50 seconds after its death: half of the new connections still went to
the pod on the dead node, until Kubernetes marked the node as not ready.
Without the API they go on until it is back. That is Kubernetes, not the
announcement.

Memory of MetalLB, measured shortly after its start: the controller about
20 MiB, the speakers 17 to 68 MiB, one per node.

## 4. Options

**A. Leave it.** Documented since #194. No work and no new component.

**B. Longer leases in Cilium.** They bridge the outage, but the address of a
node that dies is then silent for just as long. The operator would have to
delete the leases of dead nodes, which needs new rights in the tenants'
clusters, and it cannot tell a dead node from a cut-off one well.

**C. Change Cilium** so that a node keeps announcing when the API is away.
Right in principle, but two cut-off nodes could then announce the same
address. That is a design discussion upstream, with no date.

**D. MetalLB in place of Cilium's announcements (recommended).** Its nodes
agree among themselves who announces, without the API. Cilium stays for
everything else.

**E. BGP.** The best answer for a site whose router speaks it, and no answer
for the others. It can come later as an option; both Cilium and MetalLB
have it.

## 5. What option D means

- A new class release, `standard` and `hosted`; released classes do not
  change. Clusters of class `standard` get it by a class move, started by their owner
  as today. Hosted clusters cannot move and get it when they are made anew.
- One more chart in the add-on set, pinned and mirrored like the others.
- The same addresses. The pool still comes from
  `kurnik.loadBalancerAddresses`, and what a tenant can use is still enforced
  on Proxmox. No new rights for the operator or for tenants.
- The speakers run in the host's network with the right to send raw packets,
  in their own namespace. Cilium's agent has more than that already.
- Found while building it: MetalLB picks the node of an address by a hash, so a
  worker that joins can take some addresses over, and connections open through
  them break. With Cilium an address stays until its node goes.
- An address without a ready pod behind it is not announced: clients time out
  instead of being refused.
- When the nodes of a cluster cannot reach each other, more than one may
  announce the same address. With Cilium's leases this cannot happen.
- Leaving workers keep handing their addresses over before they are removed
  (#177): MetalLB can skip nodes by the same label.

## 6. To prove before it is released

1. The restore legs in CI, three control-plane nodes included: no silence of
   the address longer than MetalLB's own hand-over.
2. A class move of a running cluster from Cilium's announcements to MetalLB,
   with the silence of the address measured. Cilium stops only when MetalLB is
   ready; both may answer for a moment.
3. Removing workers and a Kubernetes upgrade stay as quiet as today (under
   one second).
4. The settling time for new nodes in the operator (45 seconds, made for
   Cilium) is measured again for MetalLB.

## 7. Decision of the product owner

Which way for the address while the API is away? The product owner chose 1.

1. **MetalLB in the next class release** (recommended, **chosen**), released only if the
   checks of section 6 pass.
2. Leave it as it is, documented.
3. Leave it now and offer BGP later to sites that have it.

## Sources

- [Cilium: L2 announcements](https://docs.cilium.io/en/stable/network/l2-announcements/)
- [MetalLB: layer 2 mode](https://metallb.io/concepts/layer2/)
- Issue #197 with the first measurements; trial branch
  `claude/spike-address-outage` (`test/lab/address_trial_test.go`).
