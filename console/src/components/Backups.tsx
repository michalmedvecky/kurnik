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

// Backups of the clusters' etcd: the list on a cluster's page, and what a
// tenant's backups take of their quota (console contract, section 3).

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox, SimpleTable } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, AlertTitle, Box, Button, LinearProgress, Typography } from '@mui/material';
import {
  backupCondition,
  backupSchedule,
  backupUsage,
  formatBytes,
  snapshotsOf,
  snapshotsOfDeleted,
} from '../lib/backups';
import { lastRestore } from '../lib/etcdRestore';
import { usageLevel } from '../lib/quota';
import { ClusterObject, Condition, EtcdSnapshotObject, TenantObject } from '../resources/types';
import { LastRestore } from './RestoreCluster';

type T = (key: string, opts?: Record<string, unknown>) => string;

/** Why a snapshot was taken. */
function snapshotReason(t: T, reason: string): string {
  if (reason === 'scheduled') {
    return t('Scheduled');
  }
  if (reason === 'before-restore') {
    return t('Before a restore');
  }
  const before = /^before-(.+)$/.exec(reason);
  // Before an upgrade it names the version, before a move the class.
  return before ? t('Before the change to {{target}}', { target: before[1] }) : reason;
}

/** What the reasons of the condition EtcdBackup mean; Stored needs no alert. */
function backupProblem(t: T, reason: string | undefined): string | null {
  switch (reason) {
    case 'Pending':
      return t('No backup yet');
    case 'Failed':
      return t('The last backup failed');
    case 'QuotaUsedUp':
      return t("The tenant's quota for backups is used up");
    case 'TurnedOff':
      return t('Backups are turned off');
    case 'NoStore':
      return t('The platform has no store for backups');
    case 'Unsupported':
      return t('This cluster is not backed up here');
    default:
      return null;
  }
}

function BackupAlert({ condition }: { condition?: Condition }) {
  const { t } = useTranslation();
  if (!condition || condition.status === 'True') {
    return null;
  }
  const title = backupProblem(t, condition.reason);
  // Not a fault: the cluster is new, or someone chose it.
  const calm = ['Pending', 'TurnedOff', 'Unsupported'].includes(condition.reason ?? '');
  return (
    <Alert severity={calm ? 'info' : 'warning'} sx={{ my: 1 }}>
      {title && <AlertTitle>{title}</AlertTitle>}
      {condition.message}
    </Alert>
  );
}

const time = (s: string) => new Date(s).toLocaleString();

export function BackupsSection({
  cluster,
  snapshots,
  error,
  onRestore,
  onSchedule,
}: {
  cluster: ClusterObject;
  /** Every snapshot of the tenant; null while they are read. */
  snapshots: EtcdSnapshotObject[] | null;
  error?: string | null;
  /** Opens the dialog that restores the cluster; no buttons when absent. */
  onRestore?: (s: EtcdSnapshotObject) => void;
  /** Opens the dialog that changes the schedule; no button when absent. */
  onSchedule?: () => void;
}) {
  const { t } = useTranslation();
  const last = lastRestore(cluster);
  const condition = backupCondition(cluster);
  const schedule = backupSchedule(cluster);
  const off =
    schedule.keep === 0 ||
    ['TurnedOff', 'NoStore', 'Unsupported'].includes(condition?.reason ?? '');
  // Turned off by the administrator, or not possible: the owner's schedule
  // would change nothing.
  const schedulable =
    !['NoStore', 'Unsupported'].includes(condition?.reason ?? '') &&
    (condition?.reason !== 'TurnedOff' || schedule.keep === 0);
  return (
    <SectionBox
      title={t('Backups')}
      headerProps={{
        headerStyle: 'subsection',
        actions:
          onSchedule && schedulable
            ? [
                <Button key="schedule" variant="outlined" onClick={onSchedule}>
                  {t('Change the schedule')}
                </Button>,
              ]
            : null,
      }}
    >
      {last && <LastRestore condition={last} />}
      <BackupAlert condition={condition} />
      {condition?.reason !== 'Unsupported' && (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
          {!off &&
            t('Taken every {{hours}} hours; the last {{keep}} are kept.', {
              hours: schedule.hours,
              keep: schedule.keep,
            }) + ' '}
          {t(
            'A backup holds all Kubernetes objects of the cluster, Secrets included, but not the data on its volumes.'
          )}
        </Typography>
      )}
      <SimpleTable
        columns={[
          { label: t('Taken'), getter: (s: EtcdSnapshotObject) => time(s.spec.time) },
          {
            label: t('Reason'),
            getter: (s: EtcdSnapshotObject) => snapshotReason(t, s.spec.reason),
          },
          {
            label: t('Kubernetes version'),
            getter: (s: EtcdSnapshotObject) => s.spec.kubernetesVersion,
          },
          { label: t('Class'), getter: (s: EtcdSnapshotObject) => s.spec.class },
          { label: t('Size'), getter: (s: EtcdSnapshotObject) => formatBytes(s.spec.sizeBytes) },
          { label: t('Name'), getter: (s: EtcdSnapshotObject) => s.metadata.name },
          ...(onRestore
            ? [
                {
                  label: '',
                  getter: (s: EtcdSnapshotObject) => (
                    <Button size="small" onClick={() => onRestore(s)}>
                      {t('Restore')}
                    </Button>
                  ),
                },
              ]
            : []),
        ]}
        data={snapshots && snapshotsOf(cluster, snapshots)}
        errorMessage={error ?? null}
        emptyMessage={t('No backups of this cluster are stored.')}
      />
    </SectionBox>
  );
}

/** A tenant's backups against their quota, and those of deleted clusters. */
export function TenantBackupsSection({
  tenant,
  snapshots,
  error,
}: {
  tenant: TenantObject;
  snapshots: EtcdSnapshotObject[] | null;
  error?: string | null;
}) {
  const { t } = useTranslation();
  const usage = snapshots && backupUsage(tenant, snapshots);
  const deleted = snapshotsOfDeleted(snapshots ?? []);
  const level = usageLevel(usage?.percent ?? 0);
  return (
    <SectionBox title={t('Backups')}>
      {error && <Alert severity="error">{error}</Alert>}
      {usage?.quotaGiB === 0 && (
        <Alert severity="info" sx={{ mb: 1 }}>
          {t('The quota for backups is 0, so no new backups of the clusters are taken.')}
        </Alert>
      )}
      {usage && (
        <Box sx={{ maxWidth: 600, mb: 2 }}>
          <Box sx={{ display: 'flex', justifyContent: 'space-between' }}>
            <Typography variant="body2" sx={{ fontWeight: 500 }}>
              {t('Stored backups: {{n}}', { n: usage.count })}
            </Typography>
            <Typography variant="body2">
              {t('{{used}} of {{quota}} GiB', {
                used: formatBytes(usage.usedBytes),
                quota: usage.quotaGiB,
              })}
            </Typography>
          </Box>
          <LinearProgress
            variant="determinate"
            value={Math.min(100, usage.percent)}
            color={level === 'ok' ? 'primary' : level === 'warning' ? 'warning' : 'error'}
            aria-label={t('Quota for backups')}
            sx={{ height: 8, borderRadius: 4, my: 0.5 }}
          />
          <Typography variant="caption" color="text.secondary">
            {t(
              'When a new backup does not fit, the platform skips it and deletes nothing. The page of a cluster lists its backups.'
            )}
          </Typography>
        </Box>
      )}
      {deleted.length > 0 && (
        <>
          <Typography variant="body2" sx={{ fontWeight: 500 }}>
            {t('Of deleted clusters')}
          </Typography>
          <SimpleTable
            columns={[
              { label: t('Cluster'), getter: (s: EtcdSnapshotObject) => s.spec.clusterName },
              { label: t('Taken'), getter: (s: EtcdSnapshotObject) => time(s.spec.time) },
              {
                label: t('Size'),
                getter: (s: EtcdSnapshotObject) => formatBytes(s.spec.sizeBytes),
              },
              {
                label: t('Deleted from the store'),
                getter: (s: EtcdSnapshotObject) => time(s.spec.expires ?? ''),
              },
              { label: t('Name'), getter: (s: EtcdSnapshotObject) => s.metadata.name },
            ]}
            data={deleted}
          />
        </>
      )}
    </SectionBox>
  );
}
