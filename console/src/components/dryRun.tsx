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

// What a dialog that changes a cluster shares with the others: it asks the
// platform with a dry run, shows the answer, and only then sends the change
// (console contract, rule 4).

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { Alert, LinearProgress } from '@mui/material';
import { useEffect, useState } from 'react';
import { AdmissionAnswer } from '../api';
import { parseReason } from '../lib/reasons';
import { ReasonAlert } from './common';

export interface Change {
  /** The answer to the present question; null while it is asked. */
  check: AdmissionAnswer | null;
  /** The refusal of the change itself. */
  refusal: string | null;
  busy: boolean;
  /** The platform has accepted the change as it is now. */
  accepted: boolean;
  start: () => void;
}

/**
 * Asks the platform about a change whenever `question` is another one, and
 * sends it on start. The question holds all that the answer depends on: what
 * is asked for, and what of the cluster someone else may change meanwhile.
 * null: there is nothing to ask.
 */
export function useChange(
  question: string | null,
  send: (dryRun: boolean) => Promise<AdmissionAnswer>,
  onDone: () => void
): Change {
  const [asked, setAsked] = useState<{ question: string; answer: AdmissionAnswer } | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const check = question !== null && asked?.question === question ? asked.answer : null;

  useEffect(() => {
    setRefusal(null);
    if (question === null) {
      return;
    }
    let live = true;
    // Not at every key while a number is typed.
    const timer = setTimeout(
      () => send(true).then(answer => live && setAsked({ question, answer })),
      asked ? 400 : 0
    );
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // send is another function in each render; the question says when it differs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [question]);

  async function start() {
    setBusy(true);
    const answer = await send(false);
    setBusy(false);
    setRefusal(answer.error);
    if (!answer.error) {
      onDone();
    }
  }
  return { check, refusal, busy, accepted: !!check && !check.error, start };
}

/** The platform's answer to a change that a dialog asks about. */
export function ChangeAnswer({ change, accepted }: { change: Change; accepted: string }) {
  const { t } = useTranslation();
  const { check, refusal } = change;
  return (
    <>
      {!check && <LinearProgress sx={{ mb: 2 }} />}
      {check?.unreachable && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          {t('Could not ask the platform about this change: {{error}}', { error: check.error })}
        </Alert>
      )}
      {check?.error && !check.unreachable && (
        <ReasonAlert message={parseReason(check.error)} severity="error" />
      )}
      {check?.warnings.map(w => (
        <ReasonAlert key={w} message={parseReason(w)} />
      ))}
      {change.accepted && <Alert severity="success">{accepted}</Alert>}
      {refusal && (
        <Alert severity="error" sx={{ mt: 2 }}>
          {t('The platform refused or did not answer: {{error}}', {
            error: parseReason(refusal).text,
          })}
        </Alert>
      )}
    </>
  );
}
