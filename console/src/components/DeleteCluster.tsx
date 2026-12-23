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
import { useEffect, useState } from 'react';
import { AdmissionAnswer, agreeToLoseVolumes, deleteCluster } from '../api';
import { DeletionProgress } from '../lib/clusterState';
import { sameVolumes, volumesToLose } from '../lib/deleteCluster';
import { parseReason } from '../lib/reasons';
import { ReasonAlert } from './common';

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
  const [check, setCheck] = useState<AdmissionAnswer | null>(null);
  const [result, setResult] = useState<AdmissionAnswer | null>(null);
  const [busy, setBusy] = useState(false);
  const [agreed, setAgreed] = useState(false);

  // Ask the API server, as a dry run, whether it would allow the deletion.
  useEffect(() => {
    if (!open) {
      return;
    }
    let live = true;
    setTyped('');
    setAgreed(false);
    setCheck(null);
    setResult(null);
    deleteCluster(namespace, name, true).then(a => live && setCheck(a));
    return () => {
      live = false;
    };
  }, [open, namespace, name]);

  const confirmed = typed.trim() === name;
  const loss = check?.unreachable ? null : volumesToLose(check?.error);
  const refused = !!check?.error && !check.unreachable && !loss;

  async function remove() {
    setBusy(true);
    setResult(null);
    if (loss) {
      // What was agreed to has to be what is true now.
      const now = await deleteCluster(namespace, name, true);
      if (now.status === 404) {
        setBusy(false);
        onClose();
        return;
      }
      if (now.error && !sameVolumes(volumesToLose(now.error), loss)) {
        setBusy(false);
        setAgreed(false);
        setCheck(now);
        return;
      }
      const agreement = await agreeToLoseVolumes(namespace, name, true);
      if (agreement.error) {
        setBusy(false);
        setResult(agreement);
        return;
      }
    }
    const answer = await deleteCluster(namespace, name, false);
    if (loss && answer.error && answer.status !== 404) {
      // The cluster stays, so its volumes are protected again.
      await agreeToLoseVolumes(namespace, name, false);
    }
    setBusy(false);
    setResult(answer);
    // Someone else may have deleted it first: then it is gone, as asked.
    if (!answer.error || answer.status === 404) {
      onClose();
    }
  }

  return (
    <Dialog open={open} onClose={busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Delete cluster {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <Typography paragraph>
          {t(
            'The cluster, its nodes and their disks are deleted, with every workload and all data stored in the cluster. This cannot be undone. Its quota is freed once the deletion is finished.'
          )}
        </Typography>
        {!check && <LinearProgress sx={{ mb: 2 }} />}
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
        {loss && (
          <>
            <ReasonAlert message={loss} severity="warning" />
            <FormControlLabel
              control={
                <Checkbox
                  checked={agreed}
                  onChange={e => setAgreed(e.target.checked)}
                  disabled={busy}
                />
              }
              label={t('Delete all volumes too. I do not need their data.')}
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
        {result?.error && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {t('The cluster was not deleted: {{error}}', { error: result.error })}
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
          disabled={!check || !confirmed || refused || (!!loss && !agreed) || busy}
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
