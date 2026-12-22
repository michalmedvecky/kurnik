# 0035 The operator writes the capacity of autoscaled pools

Status: accepted by the product owner on 2026-12-22, with the change of the spec's sections 3 and 5.

## Context

The autoscaler can add the first node of an empty pool only if the pool says what such a node
offers. The spec has the ClusterClass derive these annotations from `workerSize`. It cannot: a class
sets a pool's annotations only as fixed text, and CAPMOX reports no capacity
([spike S4](../spikes/reports/s4-2026-12-21.md)).

## Decision

- The tenant operator writes `capacity.cluster-autoscaler.kubernetes.io/cpu`, `/memory`,
  `/ephemeral-disk` and `/labels` on the `MachineDeployment` of each pool that has both bounds. Not
  on the `Cluster`: that file stays as its owner wrote it, and Cluster API's topology controller
  leaves annotations alone that the topology does not set. One the owner sets wins.
- The operator runs the autoscaler beside the cluster's other controllers, under an account of the
  tenant namespace that is not exempt from the `machine-quota` webhook.
- Towards the workload cluster the autoscaler has a client certificate of its own (user
  `kurnik:cluster-autoscaler`, no group, 90 days, renewed after 60), which the operator signs with
  the cluster's CA key, and only the rights upstream lists. The cloud and CSI controllers keep the
  administrator kubeconfig for now.

## Consequences

- The operator may `patch` MachineDeployments. It could read the CA keys before, as it reads the
  tenants' Secrets.
- The autoscaler's account may `update` Machines in its tenant namespace, to mark the one that goes.
  Kubernetes cannot limit that to one cluster or one field.
- The client certificate cannot be revoked: after the autoscaler is removed, a copy someone took
  stays good for up to 90 days, for that one workload cluster and with those rights. Deleting the
  account's bindings in the workload cluster takes the rights away.
- The webhook refuses bounds that do not work on a new or changed pool (`[InvalidTopology]`): one
  bound alone, a minimum above the maximum, or bounds together with `replicas`. A minimum
  alone or above the maximum stops the autoscaler for the whole cluster.
- Once CAPMOX reports capacity, the operator can stop writing cpu and memory.
