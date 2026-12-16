# volumeguard

The volume guard of [decision 0011](../../dev-docs/decisions/0011-volume-guard.md):
a CSI proxy that runs as a container in each workload cluster's CSI
controller pod, in the management cluster (`cmd/volume-guard`, shipped in the
operator image).

The CSI sidecars call the guard on `/csi/csi.sock`. Only the guard and the
CSI controller share `/plugin/csi.sock`, so no call reaches the controller
past it. The guard holds no credentials.

What it checks, per call:

| Call | Check |
| --- | --- |
| CreateVolume | the StorageClass `storage` is the tenant's; no `replicate*` or `resize*` parameter, no value with `,` `=` `;` or a newline; a snapshot or clone source is the cluster's |
| DeleteVolume, ControllerPublishVolume, ValidateVolumeCapabilities, ControllerExpandVolume, ControllerGetVolume, ControllerModifyVolume | the volume is the cluster's |
| CreateSnapshot | the source volume is the cluster's, the storage the tenant's |
| DeleteSnapshot | the snapshot is the cluster's |
| GetCapacity | the storage is the tenant's |
| ControllerUnpublishVolume | the cluster's volume is passed through; another one is answered by the guard, as it was never attached |
| ControllerGetCapabilities, Identity | passed through |
| anything else | refused (Unimplemented) |

A volume or snapshot is the cluster's when its ID is
`<region>/<zone>/<storage>/vm-<controller VMID>-<name>` (or
`.../<controller VMID>/vm-<controller VMID>-<name>.<format>` on file
storages), the storage is one of the tenant's, and the name holds no `..`.

## Disk quota

On CreateVolume, ControllerExpandVolume, and a ControllerPublishVolume whose
volume context asks the plugin to grow the volume (`resizeSizeBytes`, which a
hand-written PersistentVolume can set), the guard checks that the tenant's
volumes stay within

    quota diskGiB - what its clusters reserve for their nodes (status.usage.reserved.diskGiB)

counting every volume of every cluster of the tenant as it is on Proxmox at
that moment: the volumes on the tenant's storages owned by its controller
VMIDs. An expansion counts only what it adds. The refusal is
`ResourceExhausted` and says what is left and what to do.

The guard reads the Tenant with the service account `kurnik-volume-guard` of
the tenant namespace, which may read that Tenant only, and Proxmox with the
CSI token, through a client that refuses every change. If it cannot read
either, it refuses (`Unavailable`). Two clusters of a tenant that grow at the
same moment can together pass the quota, the race spec 3.3 item 6 accepts.
