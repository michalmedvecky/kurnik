# S4: autoscaler from zero

Issue #9. Team 1.

## Question

Does the cluster-autoscaler with the Cluster API provider scale a CAPMOX
node pool up from zero nodes and back, using capacity annotations?

## Needs

- A workload cluster as in S1 with two node pools of different size.
  **Leave `replicas` out** of both pools in `spec.topology`: a value there
  is put back by the topology controller and fights the autoscaler. One
  pool starts empty through a minimum of zero.
- The cluster-autoscaler running in the management cluster with a
  kubeconfig for the workload cluster, limited to that cluster.

## Steps

1. Put the autoscaler's minimum and maximum annotations on both node pools
   through `spec.topology` (minimum 0, maximum 3), and the capacity
   annotations (CPU, memory, labels, taints) on the pool that starts at
   zero.
2. Create a deployment whose pods fit only the empty pool (a node selector
   on its label), with three replicas, each asking for most of a node.
3. Watch nodes appear; record the time from pending pod to running pod.
4. Scale the deployment to zero; record when the pool is back at zero.
5. Create more pods than the maximum allows; check that the pool stops at
   the maximum and that the pending pods say why.
6. Repeat step 2 while the topology controller reconciles (change an
   unrelated variable): check that nobody fights over `replicas`.
7. Remove the capacity annotations and repeat step 2, to see what happens
   without them.
8. Check whether CAPMOX reports capacity in the machine template's status,
   which would make the annotations unnecessary.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | The pool grows from zero for a pod that fits only there |
| 2 | The pool returns to zero when the pods are gone |
| 3 | The pool never exceeds its maximum |
| 4 | The managed topology and the autoscaler do not undo each other |

## Also record

- How the annotations reach the MachineDeployment from a ClusterClass (what
  the class must contain, for the class contract).
- Times to scale up and down, and the autoscaler's settings used.
- The RBAC the autoscaler needs in the management cluster, in one tenant
  namespace only.

## If it fails

If only scale from zero fails, the classes keep a minimum of one node per
pool in 0.1 and the report says what upstream needs. That narrows a promise
of the specification, so it goes to the product owner.
