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
| CreateVolume | the StorageClass `storage` is the tenant's; no `replicate*` or `resize*` parameter, no value with `,` `=` `;` or a newline, also in a VolumeAttributesClass; a snapshot or clone source is the cluster's |
| DeleteVolume | the volume is the cluster's (one of the tenant's that is no longer on Proxmox counts as deleted); kurnik's operator deletes it (below), the plugin never sees the call |
| ControllerPublishVolume | the volume is the cluster's, its `replicate` attribute is off, no attribute with one of those characters; a retained volume is on no other VM. It is attached without an I/O thread, whatever its `iothread` attribute says ([decision 0046](../../dev-docs/decisions/0046-volumes-without-iothread.md)) |
| ValidateVolumeCapabilities, ControllerExpandVolume, ControllerGetVolume | the volume is the cluster's |
| ControllerModifyVolume | the volume is the cluster's, the parameters as for CreateVolume |
| CreateSnapshot | the source volume is the cluster's and not a retained one, the storage the tenant's |
| DeleteSnapshot | the snapshot is the cluster's |
| GetCapacity | the storage is the tenant's |
| ControllerUnpublishVolume | the cluster's volume is passed through, also a retained one that is leaving the cluster, and one that is on the VM named in the call; another one is answered by the guard, as it was never attached |
| ControllerGetCapabilities, Identity | passed through |
| anything else | refused (Unimplemented) |

A volume or snapshot is the cluster's when its ID is
`<region>/<zone>/<storage>/vm-<controller VMID>-<name>` (or
`.../<controller VMID>/vm-<controller VMID>-<name>.<format>` on file
storages), the storage is one of the tenant's, and the name holds no `..`.

A zone (the name of a Proxmox node) and the name of a new volume or snapshot
hold only letters, digits, dots, dashes and underscores, as the plugin puts
them into the paths of Proxmox's API.

## Retained volumes

A volume that outlived its cluster has a `RetainedVolume`
([decision 0045](../../dev-docs/decisions/0045-retained-volumes.md)). It keeps
its name with the VMID of that cluster, so for such a volume `status` of the
object decides, and not the name: `status.clusterUID` is the cluster that has
it, and with `status.releasingSince` that cluster may only detach it. The guard
lists the objects at each call, without a cache. When it cannot read them it
answers `Unavailable`, also to a detach: "detached" could put a volume on two
VMs.

After a restore of the management cluster the status may be older than the
truth. So the guard looks on Proxmox which VM has a retained volume before it
attaches it, and passes on a detach from the VM that has it, whoever the status
names. The node in that call comes from the workload cluster, so an
administrator of one cluster can detach a retained volume from a VM of another
cluster of the same tenant. No other tenant's volume is within reach.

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
`kurnik.run/volume-delete: <cluster>`, keys `volumeID` and `clusterUID`) in the tenant
namespace and returns `Unavailable`, so the provisioner calls again. The
operator deletes the volume with the platform token after its own checks
and removes the ConfigMap; then the guard returns success. A refusal is in
the ConfigMap's annotation `kurnik.run/refused`, and the guard returns it as
`FailedPrecondition`; the operator checks a refused request again every 10
minutes. A volume ID whose zone is not one of the environment's nodes is
refused by the guard (`InvalidArgument`) and asks for nothing.
