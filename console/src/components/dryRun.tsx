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
import { Alert, AlertTitle, LinearProgress } from '@mui/material';
import { useEffect, useRef, useState } from 'react';
import { AdmissionAnswer } from '../api';
import { parseReason } from '../lib/reasons';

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
  const [refused, setRefused] = useState<{ question: string; error: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const check = question !== null && asked?.question === question ? asked.answer : null;

  const opened = useRef(false);

  useEffect(() => {
    // An answer counts once: the cluster may have changed when the same
    // question comes back.
    setAsked(null);
    const delay = opened.current ? 400 : 0; // not at every key of a number
    opened.current = true;
    if (question === null) {
      return;
    }
    let live = true;
    const timer = setTimeout(
      () => send(true).then(answer => live && setAsked({ question, answer })),
      delay
    );
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // send is another function in each render; the question says when it differs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [question]);

  async function start() {
    if (question === null) {
      return;
    }
    setBusy(true);
    const answer = await send(false);
    setBusy(false);
    if (answer.error) {
      setRefused({ question, error: answer.error });
    } else {
      onDone();
    }
  }
  const refusal = refused?.question === question ? refused.error : null;
  return { check, refusal, busy, accepted: !!check && !check.error, start };
}

/**
 * The platform's answer to a change that a dialog asks about. The dialog gives
 * the titles: a reason alone, such as EtcdRestore, does not say what was asked.
 */
export function ChangeAnswer({
  change,
  accepted,
  refused,
}: {
  change: Change;
  accepted: string;
  refused: string;
}) {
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
        <Alert severity="error" sx={{ my: 1 }}>
          <AlertTitle>{refused}</AlertTitle>
          {parseReason(check.error).text}
        </Alert>
      )}
      {check?.warnings.map(w => (
        <Alert key={w} severity="warning" sx={{ my: 1 }}>
          {parseReason(w).text}
        </Alert>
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
