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

// Restoring a cluster from a backup of its etcd (decision 0039). The webhook
// says what would be lost and refuses a restore that is not confirmed; the
// dialog shows its words and asks for the cluster's name, as
// `kurnik cluster restore` does.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  AlertTitle,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  LinearProgress,
  TextField,
  Typography,
} from '@mui/material';
import { useEffect, useState } from 'react';
import { AdmissionAnswer, clearRestore, restoreCluster } from '../api';
import {
  EtcdRestore,
  etcdRestore,
  restoreMarked,
  restoreQuestion,
  restoreSituation,
  sameLoss,
} from '../lib/etcdRestore';
import { parseReason } from '../lib/reasons';
import { ClusterObject, Condition, EtcdSnapshotObject } from '../resources/types';
import { ReasonAlert } from './common';

type T = (key: string, opts?: Record<string, unknown>) => string;

export function RestoreClusterDialog({
  cluster,
  snapshot,
  onClose,
}: {
  cluster: ClusterObject;
  snapshot: EtcdSnapshotObject;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name, namespace = '', resourceVersion } = cluster.metadata;
  const snapshotName = snapshot.metadata.name;
  const situation = restoreSituation(cluster);
  // Someone's restore that can still be cancelled: removing the mark would
  // cancel it, and the webhook lets no other begin.
  const blocked = !!etcdRestore(cluster)?.cancellable;
  // In which situation the mark was taken off; the watch shows it later.
  const [clearedIn, setClearedIn] = useState<string | null>(null);
  const marked = clearedIn !== situation && restoreMarked(cluster, snapshotName);
  // The answer belongs to the situation it was given in.
  const [asked, setAsked] = useState<{ situation: string; answer: AdmissionAnswer } | null>(null);
  const check = asked?.situation === situation ? asked.answer : null;
  const [changed, setChanged] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [typed, setTyped] = useState('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (marked || blocked) {
      return;
    }
    let live = true;
    setTyped('');
    restoreCluster(namespace, name, snapshotName, false).then(
      answer => live && setAsked({ situation, answer })
    );
    return () => {
      live = false;
    };
  }, [marked, blocked, situation, namespace, name, snapshotName]);

  const loss = marked || blocked ? null : restoreQuestion(check?.error ?? null);

  async function clear() {
    setBusy(true);
    // The version of the object in which the mark, and no restore, was seen.
    const answer = await clearRestore(namespace, name, resourceVersion);
    setBusy(false);
    setFailure(answer.error);
    if (!answer.error) {
      setClearedIn(situation);
    }
  }

  async function restore() {
    setBusy(true);
    setFailure(null);
    // What is confirmed has to be what is true now: the page does not see
    // everything that the answer depends on.
    const now = await restoreCluster(namespace, name, snapshotName, false);
    if (!sameLoss(restoreQuestion(now.error), loss)) {
      setBusy(false);
      setTyped('');
      setChanged(true);
      setAsked({ situation, answer: now });
      return;
    }
    const answer = await restoreCluster(namespace, name, snapshotName, true);
    setBusy(false);
    setFailure(answer.error);
    if (!answer.error) {
      onClose();
    }
  }

  return (
    <Dialog open onClose={busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Restore cluster {{name}} from a backup', { name })}</DialogTitle>
      <DialogContent>
        <Typography paragraph>
          {t('Backup {{name}}, taken {{time}}.', {
            name: snapshotName,
            time: new Date(snapshot.spec.time).toLocaleString(),
          })}
        </Typography>
        {blocked && (
          <Alert severity="info">
            {t(
              'A restore of this cluster has just begun. Cancel that one first if you want another.'
            )}
          </Alert>
        )}
        {marked && !blocked && (
          <Alert
            severity="info"
            action={
              <Button size="small" onClick={clear} disabled={busy}>
                {t('Remove the mark')}
              </Button>
            }
          >
            {t(
              'The cluster still carries the mark of an earlier restore. It has to be removed before the cluster can be restored again; that changes nothing else.'
            )}
          </Alert>
        )}
        {!marked && !blocked && !check && <LinearProgress sx={{ mb: 2 }} />}
        {check?.unreachable && (
          <Alert severity="warning">
            {t('Could not ask the platform whether the cluster can be restored: {{error}}', {
              error: check.error,
            })}
          </Alert>
        )}
        {check?.error && !check.unreachable && !loss && (
          <ReasonAlert message={parseReason(check.error)} severity="error" />
        )}
        {check && !check.error && (
          <Alert severity="error">
            {t(
              'The platform did not say what would be lost, so the console does not start the restore. Its kurnik may be older than this console.'
            )}
          </Alert>
        )}
        {loss && changed && (
          <Alert severity="info" sx={{ mb: 2 }}>
            {t('The cluster has changed meanwhile. Read again what a restore would do.')}
          </Alert>
        )}
        {loss && (
          <>
            <Alert severity="warning" sx={{ mb: 2 }}>
              <AlertTitle>{t('What a restore does to this cluster')}</AlertTitle>
              {loss.map(sentence => (
                <Typography key={sentence} variant="body2" sx={{ mb: 0.5 }}>
                  {sentence}
                </Typography>
              ))}
            </Alert>
            <TextField
              id="kurnik-restore-confirm"
              label={t('Type {{name}} to confirm', { name })}
              value={typed}
              onChange={e => setTyped(e.target.value)}
              fullWidth
              autoComplete="off"
              disabled={busy}
            />
          </>
        )}
        {failure && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {t('The platform refused or did not answer: {{error}}', {
              error: parseReason(failure).text,
            })}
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
          onClick={restore}
          disabled={!loss || typed.trim() !== name || busy}
        >
          {t('Restore the cluster')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** The phases of a restore, as docs/cluster-backup.md describes them. */
function restorePhaseText(t: T, { phase, cancellable }: EtcdRestore): string {
  switch (phase) {
    case 'SavingPresentState':
      return t('A backup of the present state is taken. Nothing has changed yet.');
    case 'PreparingSnapshot':
      if (!cancellable) {
        return t(
          'The backup is made ready for the new node. This restore took the place of an earlier one that had already replaced or removed the control plane, so it cannot be cancelled.'
        );
      }
      return t('The backup is made ready for the new node. Nothing has changed yet.');
    case 'RemovingControlPlane':
      return t('The old control-plane nodes are being deleted.');
    case 'StartingControlPlane':
      return t('The first new control-plane node starts from the backup.');
    case 'CompletingControlPlane':
      return t('The other control-plane nodes are joining.');
    default:
      return phase;
  }
}

/** Shown on the cluster's page while it is restored. */
export function RestoreSection({
  cluster,
  restore,
}: {
  cluster: ClusterObject;
  restore: EtcdRestore;
}) {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const [answer, setAnswer] = useState<AdmissionAnswer | null>(null);

  async function cancel() {
    setBusy(true);
    const { name, namespace = '' } = cluster.metadata;
    setAnswer(await clearRestore(namespace, name));
    setBusy(false);
  }

  return (
    <SectionBox title={t('Restore from backup {{name}}', { name: restore.snapshot })}>
      <LinearProgress sx={{ mb: 2 }} />
      <Typography paragraph>
        {restore.cancelling ? t('The restore is being cancelled.') : restorePhaseText(t, restore)}
      </Typography>
      {restore.message && (
        <Alert severity="info" sx={{ whiteSpace: 'pre-wrap', mb: 1 }}>
          {restore.message}
        </Alert>
      )}
      {restore.cancellable && !restore.cancelling && (
        <Button variant="outlined" onClick={cancel} disabled={busy}>
          {t('Cancel the restore')}
        </Button>
      )}
      {answer?.error && <ReasonAlert message={parseReason(answer.error)} severity="error" />}
      {answer?.warnings.map(w => (
        <ReasonAlert key={w} message={parseReason(w)} />
      ))}
    </SectionBox>
  );
}

/** How the last restore ended; its message names what to look at. */
export function LastRestore({ condition }: { condition: Condition }) {
  const { t } = useTranslation();
  const restored = condition.status === 'True';
  return (
    <Alert severity={restored ? 'info' : 'warning'} sx={{ my: 1 }}>
      <AlertTitle>
        {restored ? t('Restored from a backup') : t('The last restore was not carried out')}
        {condition.lastTransitionTime &&
          ` (${new Date(condition.lastTransitionTime).toLocaleString()})`}
      </AlertTitle>
      {condition.message}
    </Alert>
  );
}
