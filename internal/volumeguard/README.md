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
| DeleteVolume | the volume is the cluster's; kurnik's operator deletes it (below), the plugin never sees the call |
| ControllerPublishVolume, ValidateVolumeCapabilities, ControllerExpandVolume, ControllerGetVolume, ControllerModifyVolume | the volume is the cluster's |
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

Every call that makes or grows a disk is checked against

    quota diskGiB - what the tenant's clusters reserve for their nodes (status.usage.reserved.diskGiB)
                  - every volume of every cluster of the tenant, as it is on Proxmox now
                  - what this guard has let through and Proxmox does not list yet

| Call | Counts |
| --- | --- |
| CreateVolume | the size asked, or the source's size for a clone or restore if larger; a retried create counts only what it adds to the disk it already made |
| ControllerExpandVolume | what it adds |
| CreateSnapshot | the source volume's size: the plugin copies it |
| ControllerPublishVolume with `resizeSizeBytes` in the volume context | what the plugin would add on attach; a hand-written PersistentVolume can set it |

Sizes are rounded up to 512 MiB, as the plugin does. The tenant's volumes
are those on its storages owned by its controller VMIDs; a shared storage is
read on one node, a node-local one on every node, and a storage that cannot
be read refuses the call (`Unavailable`). A refusal is `ResourceExhausted`
and says what is left and what to do.

The guard reads the Tenant with the service account `kurnik-volume-guard` of
the tenant namespace, bound to read that Tenant only
(`kurnik:volume-guard:<tenant>`), and Proxmox with the CSI token through a
client that refuses every change. Within one guard, checks are decided one
at a time, and what a check allows counts until the plugin answers. Guards of two clusters of a tenant that grow at the
same moment can together pass the quota, the race spec 3.3 item 6 accepts.

## Deleting volumes

The CSI token may not delete volumes: on a shared storage that right reaches
every tenant's disks ([decision 0027](../../dev-docs/decisions/0027-operator-deletes-released-volumes.md)).
For DeleteVolume of a volume of the cluster that is still on Proxmox, the
guard writes the ConfigMap `kurnik-volume-delete-<hash of storage:disk>` (label
`kurnik.run/volume-delete: <cluster>`, key `volumeID`) in the tenant
namespace and returns `Unavailable`, so the provisioner calls again. The
operator deletes the volume with the platform token after its own checks
and removes the ConfigMap; then the guard returns success. A refusal is in
the ConfigMap's annotation `kurnik.run/refused`, and the guard returns it as
`FailedPrecondition`; the operator checks a refused request again every 10
minutes. A volume ID whose zone is not one of the environment's nodes is
refused by the guard (`InvalidArgument`) and asks for nothing.
