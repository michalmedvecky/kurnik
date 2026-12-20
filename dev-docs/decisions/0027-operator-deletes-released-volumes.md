# 0027 The operator deletes released volumes

Status: accepted. Follows the product owner's decision of 2026-12-17: the CSI token may not
delete volumes.

## Context

A deleted claim whose reclaim policy is `Delete` makes the CSI provisioner call DeleteVolume.
Proxmox lets a token delete a volume only with `Datastore.Allocate` on the storage, and that right
covers every volume on it: on a shared storage, every tenant's. Proxmox cannot limit it to the
volumes the token created. The CSI token lacks it, so until now a released volume stayed on
Proxmox until its cluster was deleted ([0023](0023-tenant-isolation-after-poc.md), context 4).

## Decision

- The volume guard ([0011](0011-volume-guard.md)) answers DeleteVolume itself; the CSI plugin never
  sees it. For a volume of the cluster that is still on Proxmox, with no zone in its ID or one of
  the environment's nodes, the guard writes a ConfigMap `kurnik-volume-delete-<hash of
  storage:disk>` in the tenant namespace (one per Proxmox volume, so a tenant cannot multiply
  them with IDs that differ only in region or zone), labelled `kurnik.run/volume-delete:
  <cluster>`, holding the volume ID, and returns `Unavailable`; the provisioner calls again. Once
  the volume is gone the guard returns success and the provisioner removes the PersistentVolume.
- The operator deletes the volume with the platform token, and only when:
  - the namespace is a tenant's;
  - the disk is named after one of the tenant's controller VMIDs, with the same checks the guard
    makes;
  - the storage is one of the tenant's that the environment also lists;
  - a zone in the ID is one of the environment's nodes;
  - no VM of the tenant's VMID range holds the volume in its configuration (otherwise it retries).
  It waits for Proxmox's deletion task, then deletes the ConfigMap. A refusal is written to the
  ConfigMap's annotation `kurnik.run/refused` and as an event, and the guard passes it to the
  provisioner. A refused request is checked again every 10 minutes, since what refused it may
  change; an admin may delete it. Deleting the cluster deletes its requests.
- The guard's service account may get and create ConfigMaps in its tenant namespace, nothing
  more. Tenant owners only read ConfigMaps there.

## Consequences

- A released volume is gone within about a minute, instead of at cluster deletion.
- Whoever can make the provisioner delete a volume could already do so before: a tenant deletes
  only volumes of its own clusters, as with a PersistentVolume with reclaim policy `Delete`.
- DeleteSnapshot is unchanged: snapshots still go through the plugin.
- No new API: the request is a ConfigMap, internal to kurnik.

## Amendment, 2026-12-17: through the placeholder VM

Under the narrower platform role ([0030](0030-delegated-platform-role.md)) the platform token
holds no `Datastore.Allocate` on shared storages either, so the operator deletes a released
volume through the cluster's placeholder VM, the stopped VM on the controller VMID that owns the
volume on Proxmox: it adds the volume to the placeholder as an unused disk and removes that disk,
which needs only `VM.Config.Disk` on the placeholder (spike S9, T7). The checks above are
unchanged.

The CSI token holds `VM.Config.Disk` on the controller VMID too, which it needs to attach the
volumes, so it could delete its own cluster's volumes the same way. The product owner accepted
that on 2026-12-17 ("yes, only its own tenant, through placeholder VMs"), which narrows the
statement in the status line: the CSI token can delete no other tenant's volume and nothing
through `Datastore.Allocate`, but it can delete volumes of its own tenant's clusters. The CSI
plugin itself still never deletes; the guard answers DeleteVolume as above.

Placeholders sit in a pool of their own, `kurnik-<ID>/volume_owners` (until decision 0030, point 1: `kurnik-<ID>-volume_owners`), on which no tenant token
has a grant, so a tenant's CAPMOX token, which may delete any VM in the tenant's pool, cannot
delete a placeholder or change its configuration. Deleting a cluster deletes its volumes on the
tenant's storages one by one through the placeholder, then the placeholder; a placeholder
deleted by hand is made again for this.
