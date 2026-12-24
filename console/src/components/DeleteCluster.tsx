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

// Deleting a cluster: a confirmation that asks for the cluster's name, and
// the progress of the deletion afterwards. Owners may delete their tenant's
// clusters (the operator's owner role); the API server decides, and the
// console only shows its answer (console contract, rule 4).

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { SectionBox } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  Button,
  Checkbox,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  LinearProgress,
  TextField,
  Typography,
} from '@mui/material';
import { useEffect, useRef, useState } from 'react';
import { AdmissionAnswer, agreeToLoseVolumes, deleteCluster, losesVolumes } from '../api';
import { DeletionProgress } from '../lib/clusterState';
import { sameVolumes, volumesToLose } from '../lib/deleteCluster';
import { parseReason, ReasonedMessage } from '../lib/reasons';
import { ReasonAlert } from './common';

/** What the platform says of the deletion, and what the user has to agree to. */
interface Look {
  answer: AdmissionAnswer;
  /** What would stay, as the platform names it. */
  loss: ReasonedMessage | null;
  /**
   * The owner agreed already that volumes stay ('yes'), or nobody knows
   * ('unknown'): then the platform names none, and only a warning is possible.
   */
  marked: 'yes' | 'unknown' | null;
}

function refusal(answer: AdmissionAnswer): Look {
  return {
    answer,
    loss: answer.unreachable ? null : volumesToLose(answer.error),
    marked: null,
  };
}

/** Asks the API server, as a dry run, whether it would allow the deletion. */
async function lookAt(namespace: string, name: string): Promise<Look> {
  const answer = await deleteCluster(namespace, name, true);
  if (answer.error && !answer.unreachable) {
    // Refused, so the cluster is not marked.
    return refusal(answer);
  }
  const marked = await losesVolumes(namespace, name);
  return { answer, loss: null, marked: marked === null ? 'unknown' : marked ? 'yes' : null };
}

export function DeleteClusterDialog({
  namespace,
  name,
  open,
  onClose,
}: {
  namespace: string;
  name: string;
  open: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const [typed, setTyped] = useState('');
  const [look, setLook] = useState<Look | null>(null);
  const [result, setResult] = useState<AdmissionAnswer | null>(null);
  const [busy, setBusy] = useState(false);
  const [agreed, setAgreed] = useState(false);
  // Why our own agreement could not be taken back.
  const [left, setLeft] = useState<string | null>(null);
  // How often the user has to read again what would stay.
  const [again, setAgain] = useState(0);
  const warning = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) {
      return;
    }
    let live = true;
    setTyped('');
    setAgreed(false);
    setLook(null);
    setResult(null);
    setLeft(null);
    setAgain(0);
    lookAt(namespace, name).then(l => live && setLook(l));
    return () => {
      live = false;
    };
  }, [open, namespace, name]);

  // The button that had the focus is disabled now.
  useEffect(() => {
    if (again) {
      warning.current?.focus();
    }
  }, [again]);

  const check = look?.answer;
  const loss = look?.loss ?? null;
  const marked = look?.marked ?? null;
  const confirmed = typed.trim() === name;
  const refused = !!check?.error && !check.unreachable && !loss;
  const mustAgree = !!loss || !!marked;

  /** Shows something else than what was agreed to, and asks again. */
  function show(next: Look) {
    setAgreed(false);
    setLeft(null);
    setLook(next);
    setAgain(n => n + 1);
  }

  /** Takes back the agreement for a cluster that stays. */
  async function takeBack() {
    let answer = await agreeToLoseVolumes(namespace, name, false);
    if (answer.unreachable) {
      answer = await agreeToLoseVolumes(namespace, name, false);
    }
    if (answer.error && answer.status !== 404) {
      setAgreed(false);
      setLeft(answer.error);
      setLook({ answer: { warnings: [], error: null }, loss: null, marked: 'yes' });
      return false;
    }
    setLeft(null);
    return true;
  }

  async function protectAgain() {
    setBusy(true);
    setResult(null);
    if (await takeBack()) {
      show(await lookAt(namespace, name));
    }
    setBusy(false);
  }

  async function removeCluster() {
    // What was agreed to has to be what is true now.
    const now = await lookAt(namespace, name);
    if (now.answer.status === 404) {
      onClose();
      return;
    }
    const nowRefused = !!now.answer.error && !now.answer.unreachable && !now.loss;
    const asksForMore =
      (!!now.loss || !!now.marked) && !(now.marked === marked && sameVolumes(now.loss, loss));
    if (nowRefused || asksForMore) {
      show(now);
      return;
    }
    if (now.loss) {
      const agreement = await agreeToLoseVolumes(namespace, name, true);
      if (agreement.error) {
        if (agreement.unreachable || (agreement.status ?? 500) >= 500) {
          // It may have been written all the same.
          await takeBack();
        }
        // The deletion was not asked for.
        setResult({ ...agreement, unreachable: false });
        return;
      }
    }
    const answer = await deleteCluster(namespace, name, false);
    // Someone else may have deleted it first: then it is gone, as asked.
    if (!answer.error || answer.status === 404) {
      onClose();
      return;
    }
    if (now.loss && !(await takeBack())) {
      setResult(answer);
      return;
    }
    const why = refusal(answer);
    if (why.loss) {
      show(why);
    } else {
      setResult(answer);
    }
  }

  async function remove() {
    setBusy(true);
    setResult(null);
    await removeCluster();
    setBusy(false);
  }

  return (
    <Dialog open={open} onClose={busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Delete cluster {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <Typography paragraph>
          {t(
            'The cluster, its nodes and their disks are deleted, with every workload. Its volumes are deleted too, except those with reclaim policy Retain: the page of the tenant lists them afterwards. This cannot be undone. What is deleted is freed from the quota once the deletion is finished.'
          )}
        </Typography>
        {!look && <LinearProgress sx={{ mb: 2 }} />}
        {check?.unreachable && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {t('Could not ask the platform whether it allows the deletion: {{error}}', {
              error: check.error,
            })}
          </Alert>
        )}
        {refused && check?.error && (
          <ReasonAlert message={parseReason(check.error)} severity="error" />
        )}
        {mustAgree && (
          <>
            <div ref={warning} tabIndex={-1}>
              {again > 0 && (
                <Alert severity="info">{t('Read what would stay before you agree.')}</Alert>
              )}
              {loss && <ReasonAlert message={loss} severity="warning" />}
              {marked && (
                <Alert
                  severity="warning"
                  sx={{ my: 1 }}
                  action={
                    <Button color="inherit" size="small" onClick={protectAgain} disabled={busy}>
                      {t('Take the agreement back')}
                    </Button>
                  }
                >
                  {marked === 'yes'
                    ? t(
                        'Somebody has already agreed that this cluster may be deleted while some of its volumes stay, and the platform does not say which there are.'
                      )
                    : t(
                        'Could not find out whether volumes of this cluster stay when it is deleted.'
                      )}
                </Alert>
              )}
            </div>
            <FormControlLabel
              control={
                <Checkbox
                  checked={agreed}
                  onChange={e => setAgreed(e.target.checked)}
                  disabled={busy}
                />
              }
              label={t('I know that these volumes stay and count against the quota.')}
            />
          </>
        )}
        {check?.warnings.map(w => (
          <ReasonAlert key={w} message={parseReason(w)} />
        ))}
        <TextField
          id="kurnik-delete-confirm"
          label={t('Type {{name}} to confirm', { name })}
          value={typed}
          onChange={e => setTyped(e.target.value)}
          fullWidth
          autoComplete="off"
          disabled={refused || busy}
          sx={{ mt: 1 }}
        />
        {left && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {t('Could not take the agreement back: {{error}}', { error: left })}
          </Alert>
        )}
        {result?.error && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {result.unreachable
              ? t(
                  'No answer came, so the deletion may have started. See the page of the cluster. {{error}}',
                  { error: result.error }
                )
              : t('The cluster was not deleted: {{error}}', { error: result.error })}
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
          disabled={!check || !confirmed || refused || (mustAgree && !agreed) || busy}
        >
          {t('Delete cluster')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** Shown on the cluster's page while it is being deleted. */
export function DeletionSection({ progress }: { progress: DeletionProgress }) {
  const { t } = useTranslation();
  return (
    <SectionBox title={t('Deletion')}>
      <LinearProgress sx={{ mb: 2 }} />
      <Typography paragraph>
        {t('Deletion requested at {{time}}.', { time: new Date(progress.since).toLocaleString() })}{' '}
        {progress.machinesLeft === null
          ? ''
          : progress.machinesLeft > 0
          ? t('Nodes still being removed: {{n}}.', { n: progress.machinesLeft })
          : t('All nodes are removed; the rest of the cluster is being cleaned up.')}
      </Typography>
      {progress.message && (
        <Alert severity="info" sx={{ whiteSpace: 'pre-wrap', mb: 1 }}>
          {progress.message}
        </Alert>
      )}
    </SectionBox>
  );
}
