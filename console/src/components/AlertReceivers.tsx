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
// Where the tenant's alerts are sent (decision 0047): the list on the tenant's
// page, adding a destination, trying it with a test alert, and deleting it.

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
import { askTestAlert, createAlertReceiver, deleteAlertReceiver } from '../api';
import {
  emptyForm,
  inUse,
  kindOf,
  nameFits,
  ReceiverForm,
  ReceiverKind,
  receiverOf,
  receiverReady,
  sentTo,
  testState,
} from '../lib/alertReceivers';
import { findCondition } from '../lib/clusterState';
import { parseReason } from '../lib/reasons';
import { AlertReceiverObject } from '../resources/types';
import { reasonTitle } from './common';
import { ChangeAnswer, useChange } from './dryRun';

type T = (key: string, opts?: Record<string, unknown>) => string;

function kindText(t: T, kind: ReceiverKind): string {
  switch (kind) {
    case 'email':
      return t('E-mail');
    case 'slack':
      return t('Slack or Mattermost');
    case 'json':
      return t('Webhook with JSON');
  }
}

/** A line, and under it what the platform says to it. */
function Told({ text, more }: { text: string; more?: string }) {
  return (
    <>
      {text}
      {more && (
        <Typography variant="caption" color="text.secondary" display="block">
          {more}
        </Typography>
      )}
    </>
  );
}

function StateCell({ receiver }: { receiver: AlertReceiverObject }) {
  const { t } = useTranslation();
  const ready = receiverReady(receiver);
  if (receiver.metadata.deletionTimestamp) {
    return <Told text={t('Being deleted')} />;
  }
  if (!ready) {
    return <Told text={t('Being set up')} />;
  }
  // Something can be wrong that does not stop the alerts.
  return ready.status === 'True' || inUse(receiver) ? (
    <Told
      text={t('Alerts are sent here')}
      more={ready.status === 'True' ? undefined : ready.message}
    />
  ) : (
    <Told
      text={reasonTitle(t, ready.reason ?? '') ?? t('No alerts are sent here')}
      more={ready.message}
    />
  );
}

function TestResult({ receiver }: { receiver: AlertReceiverObject }) {
  const { t } = useTranslation();
  const c = findCondition(receiver.status?.conditions, 'TestDelivered');
  const time = c?.lastTransitionTime ? new Date(c.lastTransitionTime).toLocaleString() : '';
  switch (testState(receiver)) {
    case 'running':
      return (
        <Told
          text={c?.reason === 'Waiting' && c.status === 'Unknown' ? t('Waiting') : t('Being sent')}
          more={c?.status === 'Unknown' && c.reason === 'Waiting' ? c.message : undefined}
        />
      );
    case 'delivered':
      return <Told text={t('Handed over {{time}}', { time })} />;
    case 'failed':
      return <Told text={t('Not delivered {{time}}', { time })} more={c?.message} />;
    case 'notSent':
      return <Told text={t('Not sent {{time}}', { time })} more={c?.message} />;
    default:
      return <Told text="—" />;
  }
}

/** The result comes while the user waits, so a screen reader says it. */
function TestCell({ receiver }: { receiver: AlertReceiverObject }) {
  return (
    <div aria-live="polite">
      <TestResult receiver={receiver} />
    </div>
  );
}

/** Adds a destination, once the platform has accepted it as a dry run. */
export function AddReceiverDialog({
  namespace,
  onClose,
}: {
  namespace: string;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const [form, setForm] = useState<ReceiverForm>(emptyForm);
  const receiver = receiverOf(namespace, form);
  const change = useChange(
    receiver && JSON.stringify(receiver),
    dryRun => createAlertReceiver(receiver!, dryRun),
    onClose
  );
  const field = (key: 'name' | 'to' | 'url') => ({
    id: `kurnik-receiver-${key}`,
    value: form[key],
    onChange: (e: { target: { value: string } }) => setForm({ ...form, [key]: e.target.value }),
    disabled: change.busy,
    fullWidth: true,
    autoComplete: 'off',
    sx: { my: 1 },
  });
  return (
    <Dialog open onClose={change.busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Add a destination')}</DialogTitle>
      <DialogContent>
        <TextField
          {...field('name')}
          label={t('Name')}
          error={!!form.name.trim() && !nameFits(form.name.trim())}
          helperText={t('For you, such as on-call: small letters, digits and dashes.')}
        />
        <TextField
          id="kurnik-receiver-kind"
          select
          label={t('Send by')}
          value={form.kind}
          onChange={e => setForm({ ...form, kind: e.target.value as ReceiverKind })}
          disabled={change.busy}
          fullWidth
          sx={{ my: 1 }}
        >
          {(['email', 'slack', 'json'] as const).map(kind => (
            <MenuItem key={kind} value={kind}>
              {kindText(t, kind)}
            </MenuItem>
          ))}
        </TextField>
        {form.kind === 'email' ? (
          <TextField
            {...field('to')}
            label={t('Addresses')}
            helperText={t('At most ten, separated by commas.')}
          />
        ) : (
          <TextField
            {...field('url')}
            label={t('Address of the webhook')}
            helperText={t(
              'It starts with https:// and is often a password: everyone who owns the tenant can read it, and so can the administrators of the platform.'
            )}
          />
        )}
        <TextField
          id="kurnik-receiver-severity"
          select
          label={t('Which alerts')}
          value={form.criticalOnly ? 'critical' : 'warning'}
          onChange={e => setForm({ ...form, criticalOnly: e.target.value === 'critical' })}
          disabled={change.busy}
          fullWidth
          sx={{ my: 1 }}
        >
          <MenuItem value="warning">{t('All alerts')}</MenuItem>
          <MenuItem value="critical">{t('Only critical alerts')}</MenuItem>
        </TextField>
        {receiver && (
          <ChangeAnswer
            change={change}
            accepted={t(
              'The platform accepts this. Send a test alert afterwards to see it arrive.'
            )}
            refused={t('The platform does not accept this')}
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
          disabled={!receiver || !change.accepted || change.busy}
        >
          {t('Send alerts there')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** Asks before a destination goes. */
export function DeleteReceiverDialog({
  receiver,
  onClose,
}: {
  receiver: AlertReceiverObject;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { name } = receiver.metadata;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function remove() {
    setBusy(true);
    const answer = await deleteAlertReceiver(receiver);
    setBusy(false);
    if (!answer.error || answer.status === 404) {
      onClose();
      return;
    }
    setError(answer.error);
  }

  return (
    <Dialog open onClose={busy ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Delete {{name}}', { name })}</DialogTitle>
      <DialogContent>
        <Typography paragraph>
          {t('This destination ({{to}}) will get no more alerts. The console still shows them.', {
            to: sentTo(receiver),
          })}
        </Typography>
        {error && (
          <Alert severity="error">
            {t('The platform refused or did not answer: {{error}}', { error })}
          </Alert>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={busy}>
          {t('Cancel')}
        </Button>
        <Button color="error" variant="contained" onClick={remove} disabled={busy}>
          {t('Delete')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/** Where the tenant's alerts are sent. */
export function AlertReceiversSection({
  receivers,
  namespace,
  error,
  off,
}: {
  /** null while they are read. */
  receivers: AlertReceiverObject[] | null;
  namespace: string;
  error?: string | null;
  /** Managed monitoring is off, so there are no alerts to send. */
  off?: boolean;
}) {
  const { t } = useTranslation();
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [asking, setAsking] = useState<string | null>(null);
  const [refused, setRefused] = useState<string | null>(null);

  async function test(r: AlertReceiverObject) {
    setAsking(r.metadata.name);
    setRefused(null);
    const answer = await askTestAlert(namespace, r.metadata.name);
    setAsking(null);
    setRefused(answer.error);
  }

  if (off && !error && !receivers?.length) {
    return null; // the section above says why there are no alerts
  }
  const button = (
    r: AlertReceiverObject,
    label: string,
    onClick: () => void,
    disabled = false,
    color: 'primary' | 'error' = 'primary'
  ) => (
    <Button
      size="small"
      color={color}
      onClick={onClick}
      disabled={disabled}
      aria-label={`${label}: ${r.metadata.name}`}
    >
      {label}
    </Button>
  );
  const toDelete = receivers?.find(r => r.metadata.uid === deleting);
  return (
    <SectionBox
      title={t('Where alerts are sent')}
      headerProps={{
        actions: !off && [
          <Button key="add" variant="outlined" onClick={() => setAdding(true)}>
            {t('Add a destination')}
          </Button>,
        ],
      }}
    >
      {error && <Alert severity="error">{error}</Alert>}
      {refused && (
        <Alert severity="error" sx={{ my: 1 }}>
          {t('The platform refused or did not answer: {{error}}', {
            error: parseReason(refused).text,
          })}
        </Alert>
      )}
      {!error && (
        <SimpleTable
          columns={[
            { label: t('Name'), getter: (r: AlertReceiverObject) => r.metadata.name },
            {
              label: t('Sent to'),
              getter: (r: AlertReceiverObject) => (
                <Told text={sentTo(r)} more={kindText(t, kindOf(r))} />
              ),
            },
            {
              label: t('Which alerts'),
              getter: (r: AlertReceiverObject) =>
                r.spec.minSeverity === 'critical' ? t('Only critical alerts') : t('All alerts'),
            },
            {
              label: t('State'),
              getter: (r: AlertReceiverObject) => <StateCell receiver={r} />,
            },
            {
              label: t('Last test'),
              getter: (r: AlertReceiverObject) => <TestCell receiver={r} />,
            },
            {
              label: '',
              getter: (r: AlertReceiverObject) =>
                r.metadata.deletionTimestamp ? null : (
                  <>
                    {button(
                      r,
                      t('Send a test'),
                      () => test(r),
                      asking !== null || testState(r) === 'running' || !inUse(r)
                    )}
                    {button(
                      r,
                      t('Delete'),
                      () => setDeleting(r.metadata.uid ?? null),
                      false,
                      'error'
                    )}
                  </>
                ),
            },
          ]}
          data={
            receivers &&
            [...receivers].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
          }
          emptyMessage={t('Alerts are only shown here; they are not sent to anyone.')}
        />
      )}
      {adding && <AddReceiverDialog namespace={namespace} onClose={() => setAdding(false)} />}
      {toDelete && <DeleteReceiverDialog receiver={toDelete} onClose={() => setDeleting(null)} />}
    </SectionBox>
  );
}
