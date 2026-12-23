/*
 * Copyright 2026 The kurnik authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Backups of the clusters' etcd (decision 0039), from the EtcdSnapshots in a
// tenant's namespace and the condition EtcdBackup of a Cluster. For display:
// the operator takes, keeps and deletes them, and counts the quota.

import { ClusterObject, Condition, EtcdSnapshotObject, TenantObject } from '../resources/types';
import { findCondition } from './clusterState';
import { defaultBackupsGiB } from './quota';

export const annotationBackupHours = 'kurnik.run/etcd-backup-every-hours';
export const annotationBackupKeep = 'kurnik.run/etcd-backup-keep';

// What the operator uses when nothing else is set (etcd_backup.go).
export const defaultHours = 6;
export const defaultKeep = 28;

const gib = 1024 ** 3;

export function backupCondition(c: ClusterObject): Condition | undefined {
  return findCondition(c.status?.conditions, 'EtcdBackup');
}

/** How often a snapshot of the cluster is taken and how many are kept. */
export function backupSchedule(c: ClusterObject): { hours: number; keep: number } {
  const read = (key: string, otherwise: number) => {
    const v = c.metadata.annotations?.[key];
    return v !== undefined && /^\d+$/.test(v) ? Number(v) : otherwise;
  };
  return {
    hours: read(annotationBackupHours, defaultHours),
    keep: read(annotationBackupKeep, defaultKeep),
  };
}

/**
 * The annotations that give a cluster another schedule; null takes one off.
 * Only what changes is in it: an owner's value stays as it is written, and
 * one that equals the platform's needs no annotation. keep 0 turns backups off.
 */
export function scheduleChange(
  c: ClusterObject,
  want: { hours: string; keep: string }
): Record<string, string | null> {
  const now = backupSchedule(c);
  const change: Record<string, string | null> = {};
  if (want.hours !== String(now.hours)) {
    change[annotationBackupHours] = want.hours === String(defaultHours) ? null : want.hours;
  }
  if (want.keep !== String(now.keep)) {
    change[annotationBackupKeep] = want.keep === String(defaultKeep) ? null : want.keep;
  }
  return change;
}

/** How many scheduled snapshots a cluster loses when it keeps only so many. */
export function droppedBy(keep: number, own: EtcdSnapshotObject[]): number {
  // 0 turns backups off, and then the platform deletes none.
  return keep > 0 ? Math.max(0, own.filter(s => s.spec.reason === 'scheduled').length - keep) : 0;
}

const newestFirst = (a: EtcdSnapshotObject, b: EtcdSnapshotObject) =>
  Date.parse(b.spec.time) - Date.parse(a.spec.time) ||
  b.metadata.name.localeCompare(a.metadata.name);

/**
 * The snapshots of this very cluster, newest first. A deleted cluster of the
 * same name has another UID, and its snapshots cannot be restored here.
 */
export function snapshotsOf(
  c: ClusterObject,
  snapshots: EtcdSnapshotObject[]
): EtcdSnapshotObject[] {
  return snapshots.filter(s => s.spec.clusterUID === c.metadata.uid).sort(newestFirst);
}

/** The snapshots of clusters that are deleted, newest first. */
export function snapshotsOfDeleted(snapshots: EtcdSnapshotObject[]): EtcdSnapshotObject[] {
  return snapshots.filter(s => s.spec.expires).sort(newestFirst);
}

export interface BackupUsage {
  /** What the tenant's snapshots may take, in GiB. 0: backups are off. */
  quotaGiB: number;
  usedBytes: number;
  count: number;
  percent: number;
}

/** What a tenant's snapshots take of its quota for backups. */
export function backupUsage(t: TenantObject, snapshots: EtcdSnapshotObject[]): BackupUsage {
  const quotaGiB = t.spec.quota.etcdBackups?.storageGiB ?? defaultBackupsGiB;
  const usedBytes = snapshots.reduce((n, s) => n + s.spec.sizeBytes, 0);
  return {
    quotaGiB,
    usedBytes,
    count: snapshots.length,
    percent: quotaGiB > 0 ? Math.round((usedBytes / (quotaGiB * gib)) * 100) : 0,
  };
}

/** Bytes in the largest unit that keeps the number at 1 or more: "2.7 MiB". */
export function formatBytes(bytes: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let n = bytes;
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${i === 0 || n >= 100 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
}
