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

// The volumes of a tenant that outlived their cluster (decision 0045): the list
// on the tenant's page, giving one to another cluster, and deleting one.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox, SimpleTable } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  MenuItem,
  TextField,
  Typography,
} from '@mui/material';
import { useState } from 'react';
import { deleteRetainedVolume, setVolumeCluster } from '../api';
import {
  claimOf,
  clustersFor,
  sortVolumes,
  totalGiB,
  volumeProblem,
  volumeState,
} from '../lib/retainedVolumes';
import { ClusterObject, RetainedVolumeObject } from '../resources/types';
import { ChangeAnswer, useChange } from './dryRun';

type T = (key: string, opts?: Record<string, unknown>) => string;

function stateText(t: T, v: RetainedVolumeObject): string {
  const wanted = v.spec?.clusterName ?? '';
  const has = v.status?.clusterName ?? '';
  switch (volumeState(v)) {
    case 'deleting':
      return t('Being deleted');
    case 'used':
      return t('In cluster {{name}}', { name: has });
    case 'leaving':
      return t('Leaving cluster {{name}}', { name: has });
    case 'waiting':
      return t('Waiting to go to cluster {{name}}', { name: wanted });
    case 'problem':
      return t('Not usable now');
    default:
      return t('In no cluster');
  }
}

/** What a volume is, for the head of a dialog. */
function VolumeText({ volume }: { volume: RetainedVolumeObject }) {
  const { t } = useTranslation();
  return (
    <Typography paragraph>
      {t('{{size}} GiB from cluster {{cluster}}, claim {{claim}}.', {
        size: volume.status?.sizeGiB ?? '?',
        cluster: volume.status?.fromClusterName || '?',
        claim: claimOf(volume) || t('not known'),
      })}
    </Typography>
  );
}

/** What it means that a cluster has the volume now. */
function LeavesCluster({ volume }: { volume: RetainedVolumeObject }) {
  const { t } = useTranslation();
  const has = volume.status?.clusterName;
  if (!has) {
    return null;
  }
  return (
    <Alert severity="warning" sx={{ mb: 2 }}>
      {t(
        'Cluster {{name}} loses the volume. Delete the pods there that use it: the volume leaves only once no node has it, and at the earliest after four minutes.',
        { name: has }
      )}
    </Alert>
  );
}

/** Gives a volume to a cluster of the tenant, or takes it back. */
export function GiveVolumeDialog({
  volume,
  clusters,
  takeBack,
  onClose,
}: {
  volume: RetainedVolumeObject;
  clusters: ClusterObject[];
  /** Takes it back instead of giving it to a cluster. */
  takeBack: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '' } = volume.metadata;
  const [picked, setPicked] = useState('');
  const offered = clustersFor(volume, clusters);
  // One that was deleted while the dialog is open is not offered any more.
  const target = !takeBack && offered.includes(picked) ? picked : '';
  const asks = takeBack || target !== '';
  const change = useChange(
    asks ? JSON.stringify([namespace, name, volume.spec?.clusterName, target]) : null,
    dryRun => setVolumeCluster(namespace, name, target, dryRun),
    onClose
  );
  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>
        {takeBack
          ? t('Take volume {{name}} back', { name })
          : t('Give volume {{name}} to a cluster', { name })}
      </DialogTitle>
      <DialogContent>
        <VolumeText volume={volume} />
        <LeavesCluster volume={volume} />
        {takeBack ? (
          <Typography paragraph>
            {t(
              'The volume and its data stay, and count against the quota. A PersistentVolume that stays behind in the cluster can be deleted there.'
            )}
          </Typography>
        ) : (
          <>
            <TextField
              id="kurnik-volume-cluster"
              select
              label={t('Cluster')}
              value={target}
              onChange={e => setPicked(e.target.value)}
              disabled={change.busy || offered.length === 0}
              helperText={offered.length === 0 ? t('The tenant has no other cluster.') : undefined}
              fullWidth
              sx={{ my: 2 }}
            >
              {offered.map(c => (
                <MenuItem key={c} value={c}>
                  {c}
                </MenuItem>
              ))}
            </TextField>
            <Typography paragraph>
              {claimOf(volume)
                ? t(
                    'The platform makes a PersistentVolume in the cluster, reserved for the claim {{claim}}. Apply the same claim or StatefulSet there, and it finds its data.',
                    { claim: claimOf(volume) }
                  )
                : t(
                    'The platform makes a PersistentVolume in the cluster. A claim gets it by its name (volumeName) with an empty storageClassName.'
                  )}
            </Typography>
          </>
        )}
        {asks && (
          <ChangeAnswer
            change={change}
            accepted={t('The platform accepts this change.')}
            refused={t('The platform does not accept this change')}
          />
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={change.busy}>
          {t('Cancel')}
        </Button>
        <Button
          variant="contained"
          onClick={change.start}
          disabled={!asks || !change.accepted || change.busy}
        >
          {takeBack ? t('Take the volume back') : t('Give the volume')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** Deletes a volume with its data, once its name is typed. */
export function DeleteVolumeDialog({
  volume,
  onClose,
}: {
  volume: RetainedVolumeObject;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '' } = volume.metadata;
  const [typed, setTyped] = useState('');
  // The volume as it was when the user began to confirm.
  const [seen, setSeen] = useState(volume.metadata);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; unreachable?: boolean } | null>(null);

  async function remove() {
    setBusy(true);
    setError(null);
    const answer = await deleteRetainedVolume(namespace, name, seen);
    setBusy(false);
    if (!answer.error || answer.status === 404) {
      onClose();
      return;
    }
    if (answer.status === 409) {
      setTyped('');
    }
    setError({ text: answer.error, unreachable: answer.unreachable });
  }

  return (
    <Dialog open onClose={busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Delete volume {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <VolumeText volume={volume} />
        <Alert severity="error" sx={{ mb: 2 }}>
          {t('The disk is deleted with all its data. This cannot be undone.')}
        </Alert>
        <LeavesCluster volume={volume} />
        <TextField
          id="kurnik-volume-confirm"
          label={t('Type {{name}} to confirm', { name })}
          value={typed}
          onChange={e => {
            if (!typed) {
              setSeen(volume.metadata);
            }
            setTyped(e.target.value);
          }}
          fullWidth
          autoComplete="off"
          disabled={busy}
          sx={{ mt: 1 }}
        />
        {error && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {error.unreachable
              ? t('No answer came, so the deletion may have started. {{error}}', {
                  error: error.text,
                })
              : t('The volume was not deleted: {{error}}', { error: error.text })}
          </Alert>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={busy}>
          {t('Cancel')}
        </Button>
        <Button
          color="error"
          variant="contained"
          onClick={remove}
          disabled={typed.trim() !== name || busy}
        >
          {t('Delete volume')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

type Action = 'give' | 'takeBack' | 'delete';

/** The tenant's retained volumes; nothing while there is none. */
export function RetainedVolumesSection({
  volumes,
  clusters,
  error,
}: {
  /** null while they are read. */
  volumes: RetainedVolumeObject[] | null;
  clusters: ClusterObject[];
  error?: string | null;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState<{ name: string; action: Action } | null>(null);
  if (!error && !volumes?.length) {
    return null;
  }
  // As it is now, not as it was when the dialog was opened.
  const volume = volumes?.find(v => v.metadata.name === open?.name);
  const close = () => setOpen(null);
  const button = (v: RetainedVolumeObject, action: Action, label: string) => (
    <Button
      key={action}
      size="small"
      color={action === 'delete' ? 'error' : 'primary'}
      onClick={() => setOpen({ name: v.metadata.name, action })}
    >
      {label}
    </Button>
  );
  return (
    <SectionBox title={t('Retained volumes')}>
      {error && <Alert severity="error">{error}</Alert>}
      {volumes && volumes.length > 0 && (
        <>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
            {t(
              'These volumes outlived the cluster they were made in. Together they take {{n}} GiB, which count against the quota until they are deleted.',
              { n: totalGiB(volumes) }
            )}
          </Typography>
          <SimpleTable
            columns={[
              { label: t('Name'), getter: (v: RetainedVolumeObject) => v.metadata.name },
              {
                label: t('From cluster'),
                getter: (v: RetainedVolumeObject) => v.status?.fromClusterName ?? '',
              },
              { label: t('Claim'), getter: (v: RetainedVolumeObject) => claimOf(v) || '—' },
              {
                label: t('Size'),
                getter: (v: RetainedVolumeObject) =>
                  v.status?.sizeGiB ? t('{{n}} GiB', { n: v.status.sizeGiB }) : '',
              },
              {
                label: t('State'),
                getter: (v: RetainedVolumeObject) => (
                  <>
                    {stateText(t, v)}
                    {volumeProblem(v) && (
                      <Typography variant="caption" color="text.secondary" display="block">
                        {volumeProblem(v)?.message}
                      </Typography>
                    )}
                  </>
                ),
              },
              {
                label: '',
                getter: (v: RetainedVolumeObject) =>
                  v.metadata.deletionTimestamp ? null : (
                    <>
                      {button(v, 'give', t('Give to a cluster'))}
                      {v.spec?.clusterName && button(v, 'takeBack', t('Take back'))}
                      {button(v, 'delete', t('Delete'))}
                    </>
                  ),
              },
            ]}
            data={sortVolumes(volumes)}
          />
        </>
      )}
      {volume && open?.action === 'delete' && (
        <DeleteVolumeDialog key={open.name} volume={volume} onClose={close} />
      )}
      {volume && open && open.action !== 'delete' && (
        <GiveVolumeDialog
          key={open.name + open.action}
          volume={volume}
          clusters={clusters}
          takeBack={open.action === 'takeBack'}
          onClose={close}
        />
      )}
    </SectionBox>
  );
}
