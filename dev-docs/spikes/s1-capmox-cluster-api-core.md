# S1: CAPMOX with a supported Cluster API core on Proxmox VE 9

Issue #6. Team 1 with team 3. Decision
[0013](../decisions/0013-cluster-api-core-version.md) names the rule: the newest
supported core that passes is pinned.

## Question

Which Cluster API core release does kurnik pin, and does CAPMOX v0.9 create
a working kubeadm cluster with it on Proxmox VE 9?

## Needs

- A node image template for the Kubernetes version under test, built with
  image-builder for Proxmox (Ubuntu LTS). Building it is part of the spike:
  record the command, the time and the size.
- A kind cluster as the temporary management cluster, `clusterctl` of the
  core release under test.

## Steps

Run the whole list for core 1.15, then 1.14, then 1.13. Stop at the first
release where every criterion passes.

1. Start a fresh kind cluster. Install the core release under test, the
   kubeadm bootstrap and control-plane providers of the same release, the
   in-cluster IPAM provider and CAPMOX v0.9, with `clusterctl init` and
   explicit versions. Record whether `clusterctl` accepts the combination
   or has to be forced, and every warning.
2. Create a cluster from CAPMOX's ClusterClass flavour: three control-plane
   nodes, two workers, kube-vip for the API server address, addresses from
   an `InClusterIPPool`, VMIDs from the spike's range, VMs in the spike's
   pool.
3. Install a CNI (Cilium) and wait until every node is `Ready`.
4. Scale the workers to four and back to two.
5. Upgrade the cluster by one Kubernetes patch version through
   `spec.topology.version`, with a second template.
6. Delete one worker VM on Proxmox by hand; with a MachineHealthCheck in
   place, watch it being replaced.
7. Move the Cluster API objects into the new cluster (`clusterctl move`)
   and repeat step 4 from there.
8. Delete the cluster. Check that the pool holds no VM and no disk, and
   that no bootstrap ISO is left on the storage.
9. Read the logs of every controller for errors and for deprecation
   warnings about `v1beta1`.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | Steps 1 to 4 succeed without editing a provider's manifests |
| 2 | The upgrade of step 5 replaces every node, one at a time, with the API reachable throughout |
| 3 | The machine of step 6 is replaced without a person |
| 4 | After `clusterctl move` the cluster manages itself |
| 5 | Step 8 leaves nothing on Proxmox |
| 6 | A second reconcile changes nothing: no object's generation moves in ten minutes of idling |

## Also record

- Times: template build, first control-plane node, whole cluster, one node
  added, upgrade per node.
- How CAPMOX finds the template (ID or tags) and what the class contract's
  open points 5 and 7 need (several clusters on one VMID range; tag names).
- The format of the provider ID and of VM names.
- Whether the class can set VM tags (conventions, section 11).
- Which Kubernetes versions the passing combination supports.

## If it fails

If 1.15 fails, say why in one line and go down. If all three fail, the
report lists what breaks in each and the options (carry a patch with its
upstream pull request open, or wait), for the product owner.

## Ends with

A decision record that pins the core release, and the first row of the
compatibility matrix.
