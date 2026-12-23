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

// Moving a cluster to a newer class release (decision 0038): the dialog that
// starts it and the progress afterwards. The webhook decides whether the
// cluster may move; the console asks it with a dry run (contract, rule 4).

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  LinearProgress,
  MenuItem,
  TextField,
  Typography,
} from '@mui/material';
import { useEffect, useState } from 'react';
import { setClusterClass } from '../api';
import { OfferedClass } from '../lib/classes';
import { annotationClassMove, ClassMove, classMove } from '../lib/classMove';
import { controlPlaneNodes } from '../lib/clusterState';
import { parseReason } from '../lib/reasons';
import { ClusterObject } from '../resources/types';
import { ReasonAlert } from './common';
import { ChangeAnswer, useChange } from './dryRun';

type T = (key: string, opts?: Record<string, unknown>) => string;

export function MoveClusterDialog({
  cluster,
  targets,
  onClose,
}: {
  cluster: ClusterObject;
  /** The classes that take the cluster, newest first. */
  targets: OfferedClass[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '' } = cluster.metadata;
  const [chosen, setChosen] = useState(targets[0]?.name ?? '');
  // A class that takes the cluster no more is chosen anew by the user.
  const target = targets.some(o => o.name === chosen) ? chosen : '';
  // Someone else may change the class and the move meanwhile.
  const question = target
    ? JSON.stringify([
        namespace,
        name,
        target,
        cluster.spec.topology?.classRef.name,
        cluster.metadata.annotations?.[annotationClassMove],
      ])
    : null;
  const change = useChange(
    question,
    dryRun => setClusterClass(namespace, name, target, dryRun),
    onClose
  );
  const move = classMove(cluster);

  useEffect(() => {
    if (!targets.length) {
      onClose(); // no class takes the cluster any more: it has moved
    }
    // onClose is another function in each render of the page.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [targets.length]);

  if (!targets.length) {
    return null;
  }
  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Move cluster {{name}} to a newer class', { name })}</DialogTitle>
      <DialogContent>
        <TextField
          select
          id="kurnik-move-target"
          label={t('New class')}
          value={target}
          onChange={e => setChosen(e.target.value)}
          disabled={change.busy}
          fullWidth
          sx={{ mt: 1, mb: 2 }}
        >
          {targets.map(o => (
            <MenuItem key={o.name} value={o.name}>
              {o.name}
            </MenuItem>
          ))}
        </TextField>
        <Typography paragraph>
          {t(
            'The cluster gets the add-ons and node settings of the new class. Its Kubernetes version, address, certificates, volumes and applications stay. A backup is taken first where backups are on, then the add-ons are upgraded and every node is replaced once.'
          )}
        </Typography>
        <Alert severity="warning" sx={{ mb: 2 }}>
          {move
            ? t(
                'The cluster is in the middle of a move to {{name}}. Sending it on to another class cannot be cancelled.',
                { name: move.to }
              )
            : t(
                'There is no way back: you can cancel only until the add-ons begin to change. Applications with a single replica stop while their pod goes to a new node.'
              )}{' '}
          {controlPlaneNodes(cluster) === 1 &&
            t(
              'This cluster has one control-plane node, so its API does not answer for a few minutes while that node is replaced.'
            )}
        </Alert>
        {target && (
          <ChangeAnswer
            change={change}
            accepted={t('The platform accepts this move.')}
            refused={t('The cluster cannot move to this class now')}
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
          disabled={!change.accepted || change.busy}
        >
          {t('Move the cluster')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** The phases of a move, as docs/class-moves.md describes them. */
function movePhaseText(t: T, { phase, cancelTo }: ClassMove): string {
  switch (phase) {
    case 'Preparing':
      if (!cancelTo) {
        // Sent on from a move whose add-ons, or nodes, had changed already.
        return t(
          'The new add-ons are made ready. The cluster goes on from an unfinished move, so this cannot be cancelled.'
        );
      }
      return t('A backup is taken and the new add-ons are made ready. No node has changed yet.');
    case 'Cancelling':
      return t('The move is being cancelled.');
    case 'UpdatingAddons':
      return t('The add-ons are being upgraded. The nodes wait.');
    case 'ReplacingControlPlane':
      return t('The control-plane nodes are being replaced.');
    case 'ReplacingWorkers':
      return t('The workers are being replaced.');
    default:
      return phase;
  }
}

/** Shown on the cluster's page while it moves. */
export function MoveSection({ cluster, move }: { cluster: ClusterObject; move: ClassMove }) {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function cancel(back: string) {
    setBusy(true);
    const { name, namespace = '' } = cluster.metadata;
    const answer = await setClusterClass(namespace, name, back, false);
    setBusy(false);
    setError(answer.error);
  }

  return (
    <SectionBox title={t('Move to class {{name}}', { name: move.to })}>
      <LinearProgress sx={{ mb: 2 }} />
      <Typography paragraph>{movePhaseText(t, move)}</Typography>
      {move.message && (
        <Alert severity="info" sx={{ whiteSpace: 'pre-wrap', mb: 1 }}>
          {move.message}
        </Alert>
      )}
      {move.cancelTo && (
        <Button variant="outlined" onClick={() => cancel(move.cancelTo!)} disabled={busy}>
          {t('Cancel the move')}
        </Button>
      )}
      {error && <ReasonAlert message={parseReason(error)} severity="error" />}
    </SectionBox>
  );
}
