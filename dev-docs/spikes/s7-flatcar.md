# S7: Flatcar as node OS

Issue #12. Team 1 with team 3. Not on the critical path: P1 starts on
Ubuntu LTS (decision [0014](../decisions/0014-ubuntu-first-flatcar-track.md)).

## Question

Can Flatcar be the node OS: built for Proxmox, booted by CAPMOX with
Ignition, with everything the storage and the providers need, and without
an SSH key?

## Needs

- The setup of S1, working with Ubuntu.
- image-builder with its Flatcar target for Proxmox, or the steps that
  replace it if there is none.
- Shared LVM over iSCSI from S2 for step 6; a hosted control plane from S6
  for step 9.

## Steps

1. Build a Flatcar template for the Kubernetes version of S1. Record the
   command, the time, and what had to be changed.
2. Create a cluster with the kubeadm bootstrap provider set to the Ignition
   format and CAPMOX's Flatcar flavour. Record how the bootstrap data
   reaches the VM (ISO, config drive) and every field that differs from
   Ubuntu.
3. Create the cluster **without any SSH key**. Upstream's flavour
   documents one as required; find out whether it is, and where.
4. Check on a node: the QEMU guest agent runs and Proxmox shows the VM's
   addresses; the container runtime and kubelet versions; the kernel
   modules Cilium needs.
5. Scale, and upgrade by one Kubernetes patch version with a second
   template.
6. Attach a CSI volume on shared LVM; check that the iSCSI and multipath
   pieces the storage needs are present or not needed inside the VM.
7. Reboot a node; let it update its OS if automatic updates are on; record
   what the cluster sees. Decide what the class should set for updates.
8. Check that the hardening of the specification, section 8, can be applied
   (kubelet settings, audit logging, no SSH).
9. Join Flatcar workers to a Kamaji control plane (after S6).
10. Delete; check for leftovers.

## Criteria

| # | Passed when |
| --- | --- |
| 1 | A template is built by a repeatable command |
| 2 | CAPMOX boots it with Ignition and the nodes join |
| 3 | The guest agent and CSI volumes on shared LVM work. The specification says "iSCSI works"; with shared LVM the iSCSI session is on the Proxmox node, so the criterion is read as: volumes on that storage work, and the report says whether anything iSCSI is needed inside the VM |
| 4 | No SSH key is needed |
| 5 | Flatcar workers join a Kamaji control plane |

## Also record

- The privileges the image build and upload needed on Proxmox (privileges
  contract, open point 8).
- Differences from Ubuntu that a class has to carry (for the variable
  `nodeOS` in the class contract).
- Image size and boot time compared with Ubuntu.
- How OS updates are to be handled: off and replaced through new templates,
  or on.

## If it fails

The Flatcar track continues beside P1 to P3 with the failing points as its
work list; nothing is blocked. If it cannot work without a carried patch,
the report says so before P4, when the default node OS is chosen.
