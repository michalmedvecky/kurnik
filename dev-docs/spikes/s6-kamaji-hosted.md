# S6: Kamaji with CAPMOX kubeadm workers

Issue #11. Team 1 with team 3. Decision
[0015](../decisions/0015-hosted-fallback.md) says what
happens if it fails.

## Question

Does a control plane hosted by Kamaji in the management cluster, with
workers created by CAPMOX and joined with kubeadm, work on the Cluster API
core that S1 pinned?

## Needs

- A management cluster on Proxmox from S1 (not kind: workers must reach the
  hosted API server over the real network), with storage for the datastore
  and one LoadBalancer address per hosted cluster (decision 0017).
- Kamaji at a pinned edge release and its Cluster API control-plane
  provider; record both versions and the Kubernetes versions they list.
- The core release S1 pinned. If the Kamaji provider refuses it, the next
  one down.

## Steps

1. Install Kamaji, its datastore and the control-plane provider. Record
   what `clusterctl` says about the combination of contracts.
2. Create a cluster: `KamajiControlPlane`, `ProxmoxCluster`, one
   MachineDeployment of two workers with the kubeadm bootstrap provider.
   Record every field that had to be set for the two providers to work
   together (control plane endpoint, externally managed infrastructure).
3. Record the time until the API answers and until both workers are
   `Ready`.
4. Do the same through a ClusterClass, as the class `hosted` will.
5. Install Cilium and run a conformance smoke test (sonobuoy quick mode).
6. Scale the workers; upgrade the control plane by one patch version, then
   the workers.
7. Delete a control-plane pod; delete all of them; record the outage.
8. Back up the datastore, delete the hosted control plane's data, restore;
   check that workers reconnect.
9. Run the cloud controller and the CSI controller for this cluster in the
   management cluster.
10. Create a second hosted cluster in another namespace; from a pod in the
    first tenant's control-plane namespace try to reach the second's API
    server and datastore.
11. Delete both clusters; check Proxmox and the management cluster for
    leftovers.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | A hosted cluster with CAPMOX workers becomes ready (steps 2 and 3) on the pinned core or the next one down |
| 2 | It works through a ClusterClass (step 4) |
| 3 | Upgrade and scaling work (step 6) |
| 4 | The control plane survives the loss of its pods (step 7) and a restore of its datastore (step 8) |
| 5 | The API is ready in under five minutes from `kubectl apply` (the promise of phase P4) |

## Also record

- The datastore used, one per cluster or shared, and what a restore takes.
- What CAPMOX needs when no control-plane machine exists (endpoint, load
  balancer settings).
- What NetworkPolicy the control-plane pods need (step 10), for the API
  contract, section 7.
- The pinned Kamaji release and how its releases are published (edge
  releases only: what kurnik has to mirror).

## If it fails

Follow decision 0015: find the cause, propose the fix upstream; if that is
not in reach, the class `hosted` moves to 0.2. The report gives the product
owner the facts for that choice.
