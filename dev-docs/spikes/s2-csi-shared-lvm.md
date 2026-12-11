# S2: Proxmox CSI on shared LVM

Issue #7. Team 3 with team 5.

## Question

Does proxmox-csi-plugin handle volumes on shared LVM (over iSCSI) through
the whole life of a volume, also when the VM moves? And what are the facts
the volume guard contract (`contracts/volume-guard.md`) left open (on its
own branch until merged)?

## Needs

- A workload cluster as in S1 with workers on at least two Proxmox nodes,
  and **no MachineHealthCheck** (it would race the HA restart of step 9).
- A shared LVM storage on iSCSI visible on those nodes, and for comparison
  one local storage.
- HA enabled for one worker VM (for step 9). Step 9 needs a test cluster
  of three Proxmox nodes or two with a quorum device, reserved for the run,
  with nothing but spike VMs on the node that is powered off.
- The CSI controller and node plugin installed as upstream documents, one
  StorageClass per storage with `WaitForFirstConsumer` and expansion
  allowed.

## Steps

On the shared storage first, then steps 1 to 6 on the local storage.

1. Create a claim of 5 GiB and a pod that writes a file with a known
   checksum. Record the volume ID, the node ID and the name of the disk on
   Proxmox.
2. Delete the pod; start one pinned to a worker on **another Proxmox
   node**; verify the checksum.
3. Expand the claim to 8 GiB while the pod runs; verify the size inside the
   pod and on Proxmox.
4. Ask for a size that is not a whole GiB (for example 1500 Mi); record
   what Proxmox holds.
5. Delete the pod and the claim (policy `Delete`); check that the disk is
   gone. Repeat with policy `Retain`; check that the disk stays.
6. Create twenty claims at once and delete them at once; look for leftover
   disks and for errors.
7. With a pod writing continuously, **live-migrate** its worker VM to
   another Proxmox node. Verify no write failed, then run steps 1 to 5
   again. Record the node's zone label and the volume's topology before
   and after: the zone is the Proxmox node, and it has just changed.
8. With volumes attached, delete a worker `Machine` through Cluster API and
   watch whether the attached disks survive the VM being destroyed.
9. **HA restart (disruptive)**: check quorum, then power off the Proxmox
   node that runs the HA worker. Record when the VM is back, when the pod
   is back and whether the data is intact. Run steps 1 to 5 again. Power
   the node on, check quorum, remove the HA resource.
10. Run the CSI controller **outside** the workload cluster (in the
    management cluster with `--kubeconfig`) and repeat steps 1 to 3.
11. Try a snapshot. It is not a criterion (decision 0016); record what
    happens and which privileges it asked for.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | Provision, attach, move to another Proxmox node, expand and delete work on shared LVM (steps 1 to 5) |
| 2 | All of steps 1 to 5 work again after a live migration (step 7), with no failed write during it |
| 3 | All of steps 1 to 5 work again after an HA restart (step 9), with data intact |
| 4 | Step 6 leaves no disk behind |
| 5 (added) | The controller works from the management cluster (step 10) |

## Also record

These settle open points of the volume guard contract, section 10:

- point 1: the exact volume ID and node ID, on shared and on local storage,
  and the name of the disk on Proxmox;
- point 3: step 8, whether destroying a VM removes an attached disk that is
  named after another VMID;
- point 4: step 4, how sizes are rounded;
- point 7: what the provisioner and the resizer do when the driver answers
  `OUT_OF_RANGE` and `RESOURCE_EXHAUSTED` (a stub driver is enough), and
  the sidecars' default timeouts;
- point 8: which controller capabilities the plugin reports;
- the StorageClass parameters and `volume_context` keys the plugin reads
  (point 2), from its source at the tested version.

Also: how many disks one VM takes, how long attach and detach take, and
what the plugin does while a Proxmox node is unreachable.

## If it fails

For each failing criterion: an upstream issue, and whether shared LVM stays
a supported storage for 0.1 or moves to "works, not promised". That is a
change of scope and goes to the product owner.
