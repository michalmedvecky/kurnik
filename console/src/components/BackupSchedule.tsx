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

// Changing how often a cluster's etcd is backed up and how many backups are
// kept (docs/cluster-backup.md): two annotations that are the owner's to set.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Switch,
  TextField,
  Typography,
} from '@mui/material';
import { useState } from 'react';
import { setBackupSchedule } from '../api';
import {
  backupSchedule,
  defaultHours,
  defaultKeep,
  droppedBy,
  scheduleChange,
} from '../lib/backups';
import { ClusterObject, EtcdSnapshotObject } from '../resources/types';
import { ChangeAnswer, useChange } from './dryRun';

export function BackupScheduleDialog({
  cluster,
  snapshots,
  onClose,
}: {
  cluster: ClusterObject;
  /** The snapshots of this cluster; null when they are not known. */
  snapshots: EtcdSnapshotObject[] | null;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '' } = cluster.metadata;
  // What the user has changed; the rest follows the cluster, which someone else
  // may change meanwhile.
  const [edit, setEdit] = useState<{ on?: boolean; hours?: string; keep?: string }>({});
  const now = backupSchedule(cluster);
  const on = edit.on ?? now.keep > 0;
  const hours = edit.hours ?? String(now.hours);
  const keep = edit.keep ?? String(now.keep || defaultKeep);
  const off = !on || (keep !== '' && Number(keep) === 0);
  const filled = off || (hours !== '' && keep !== '');
  const annotations = scheduleChange(
    cluster,
    off ? { hours: String(now.hours), keep: '0' } : { hours, keep }
  );
  const changed = filled && Object.keys(annotations).length > 0;
  const change = useChange(
    changed ? JSON.stringify([namespace, name, now, annotations]) : null,
    dryRun => setBackupSchedule(namespace, name, annotations, dryRun),
    onClose
  );
  const fewer = !off && keep !== '' && Number(keep) < now.keep;
  const dropped = !off && keep ? droppedBy(Number(keep), snapshots ?? []) : 0;

  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Backup schedule of cluster {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <FormControlLabel
          control={
            <Switch
              id="kurnik-backup-on"
              checked={on}
              onChange={e => setEdit({ ...edit, on: e.target.checked })}
              disabled={change.busy}
            />
          }
          label={t('Back up this cluster')}
        />
        <TextField
          id="kurnik-backup-hours"
          type="number"
          label={t('Hours between backups')}
          helperText={t('1 to 168; the platform takes one every {{hours}} hours by itself.', {
            hours: defaultHours,
          })}
          inputProps={{ min: 1, max: 168, step: 1 }}
          value={hours}
          onChange={e => setEdit({ ...edit, hours: e.target.value })}
          disabled={!on || change.busy}
          fullWidth
          sx={{ my: 2 }}
        />
        <TextField
          id="kurnik-backup-keep"
          type="number"
          label={t('Backups to keep')}
          helperText={t(
            '1 to 1000; the platform keeps {{keep}} by itself. The last four before an upgrade, a move or a restore are kept besides these.',
            { keep: defaultKeep }
          )}
          inputProps={{ min: 1, max: 1000, step: 1 }}
          value={keep}
          onChange={e => setEdit({ ...edit, keep: e.target.value })}
          disabled={!on || change.busy}
          fullWidth
          sx={{ mb: 2 }}
        />
        {off && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {t(
              'No backup is taken any more, not even before an upgrade or a move. The stored ones stay: after the loss of its control plane the cluster can go back only to one of them.'
            )}
          </Alert>
        )}
        {dropped > 0 && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {t('The platform then deletes the oldest backups over this number, now {{n}}.', {
              n: dropped,
            })}
          </Alert>
        )}
        {fewer && !snapshots && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {t('The platform then deletes the oldest backups over this number.')}
          </Alert>
        )}
        {changed ? (
          <ChangeAnswer
            change={change}
            accepted={t('The platform accepts this schedule.')}
            refused={t('This backup schedule cannot be used')}
          />
        ) : (
          <Typography variant="body2" color="text.secondary">
            {filled ? t('This is the present schedule.') : t('Fill in both numbers.')}
          </Typography>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={change.busy}>
          {t('Cancel')}
        </Button>
        <Button
          variant="contained"
          onClick={change.start}
          disabled={!changed || !change.accepted || change.busy}
        >
          {t('Save the schedule')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}
