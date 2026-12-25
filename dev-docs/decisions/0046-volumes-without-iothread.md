# 0046 Volumes are attached without an I/O thread

Status: accepted (team 3), 2026-12-25. Issue #260.

## Context

Twice in CI a pod waited for its volume for good: the disk was attached on Proxmox, but the node had no
`/dev/disk/by-id/wwn-…`. Nothing on the node looks for it again, so only another attachment or a restart helps.

A loop of hotplugs into running VMs in CI showed when it happens (QEMU 11.1.3, Ubuntu nodes; the busy host ran
`stress-ng --cpu 6` on 4 CPUs):

| Disk | Hotplugs | Not seen by the node |
| --- | --- | --- |
| `iothread=1`, busy host | 986 | 9 |
| `iothread=0`, busy host | 1206 | 0 |
| `iothread=1`, idle host | 1744 | 0 |

With a restart of the VM before each hotplug and less load, none of 96 was lost; that is too few to say more.

In each of the nine cases the node had the new SCSI controller but not the disk, and a scan of the controller
found the disk at once.

That fits QEMU's source: on a hotplug it tells the guest about the disk (`virtio_scsi_hotplug`) before it marks
the disk as ready (`device_set_realized`). With an I/O thread, that thread answers the guest in the meantime
that there is no such disk, and the guest does not ask again. Without one, the same thread does both, one after
the other. We have not traced the order in a running QEMU. The source of 11.1.0 has this order, and so had the
development branch on 2026-12-25.

The CSI plugin turns the I/O thread on for every volume, unless the StorageClass turns it off.

## Decision

The volume guard sets `iothread` to `0` when it passes on an attachment, whatever the PersistentVolume says.

The guard, not the StorageClass: it reaches the volumes that exist, whose attributes cannot change, and the
clusters on released classes, which stay as they are. It cannot tell a wish of the tenant from the plugin's
default, as the plugin writes its default into every volume.

## Consequences

- I/O of volumes shares QEMU's main thread, as that of the node's own disk does already. A volume with very
  much I/O may be slower and may slow down its VM; not measured. `iothread` in a StorageClass has no effect.
- A volume that is attached keeps its I/O thread until it is attached anew. That is safe: the fault is only
  in the moment of the hotplug.
- When a QEMU that Proxmox VE ships marks the disk as ready first, or the CSI plugin's node part scans for a
  missing disk, this can go.
