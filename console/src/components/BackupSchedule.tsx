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
  /** The snapshots of this cluster. */
  snapshots: EtcdSnapshotObject[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '' } = cluster.metadata;
  const [first] = useState(() => backupSchedule(cluster));
  const [on, setOn] = useState(first.keep > 0);
  const [hours, setHours] = useState(String(first.hours));
  const [keep, setKeep] = useState(String(first.keep || defaultKeep));
  const annotations = scheduleChange(cluster, { hours, keep: on ? keep : '0' });
  const filled = hours !== '' && keep !== '';
  const changed = filled && Object.keys(annotations).length > 0;
  const change = useChange(
    changed ? JSON.stringify(annotations) : null,
    dryRun => setBackupSchedule(namespace, name, annotations, dryRun),
    onClose
  );
  const dropped = on && keep ? droppedBy(Number(keep), snapshots) : 0;

  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Backup schedule of cluster {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <FormControlLabel
          control={
            <Switch
              id="kurnik-backup-on"
              checked={on}
              onChange={e => setOn(e.target.checked)}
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
          onChange={e => setHours(e.target.value)}
          disabled={!on || change.busy}
          fullWidth
          sx={{ my: 2 }}
        />
        <TextField
          id="kurnik-backup-keep"
          type="number"
          label={t('Backups to keep')}
          helperText={t(
            '1 to 1000; the platform keeps {{keep}} by itself. Backups before an upgrade, a move or a restore are kept besides these.',
            { keep: defaultKeep }
          )}
          inputProps={{ min: 1, max: 1000, step: 1 }}
          value={keep}
          onChange={e => setKeep(e.target.value)}
          disabled={!on || change.busy}
          fullWidth
          sx={{ mb: 2 }}
        />
        {!on && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {t(
              'No backup is taken any more, not even before an upgrade or a move. The stored ones stay, so after the loss of its control plane the cluster can only go back to an old state.'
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
        {changed ? (
          <ChangeAnswer change={change} accepted={t('The platform accepts this schedule.')} />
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
