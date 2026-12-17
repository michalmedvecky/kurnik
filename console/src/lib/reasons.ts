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

// Platform messages start with a stable reason in brackets, for example
// "[OverQuota] Cluster \"web\" cannot grow ..." (console contract, section
// 5). The console translates a message by its reason and shows the English
// text when it has no translation (section 6).

export interface ReasonedMessage {
  /** The reason without brackets, or "" when the message has none. */
  reason: string;
  /** The message without its reason. */
  text: string;
}

// At the start, or after the prefix the API server puts before a webhook's
// refusal ('admission webhook "..." denied the request: [OverQuota] ...').
const bracketed = /(?:^|:\s)\s*\[([A-Za-z][A-Za-z0-9]*)\]\s*/;

export function parseReason(message: string | undefined | null): ReasonedMessage {
  const m = message ?? '';
  const match = bracketed.exec(m);
  if (!match) {
    return { reason: '', text: m.trim() };
  }
  return { reason: match[1], text: m.slice(match.index + match[0].length).trim() };
}

/**
 * The value of the annotation kurnik.run/refused is "<Reason>: <message>"
 * (internal/controller/cluster_controller.go).
 */
export function parseRefusedAnnotation(value: string | undefined): ReasonedMessage | null {
  if (!value) {
    return null;
  }
  const i = value.indexOf(': ');
  if (i <= 0 || !/^[A-Za-z][A-Za-z0-9]*$/.test(value.slice(0, i))) {
    return { reason: '', text: value };
  }
  return { reason: value.slice(0, i), text: value.slice(i + 2) };
}

/**
 * Splits an HTTP Warning header as the Kubernetes API server writes it
 * (299 - "text", one per admission warning; fetch joins several headers
 * with ", ") into the warning texts.
 */
export function parseWarningHeader(header: string | null | undefined): string[] {
  if (!header) {
    return [];
  }
  const out: string[] = [];
  const re = /\d{3}\s+\S+\s+"((?:[^"\\]|\\.)*)"/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(header)) !== null) {
    out.push(m[1].replace(/\\(.)/g, '$1'));
  }
  return out;
}

/**
 * Pulls the API server's message out of the error Headlamp's request
 * functions throw ("<statusText> - <message>").
 */
export function apiErrorMessage(err: unknown): string {
  const msg = err instanceof Error ? err.message : String(err ?? '');
  const i = msg.indexOf(' - ');
  return i >= 0 ? msg.slice(i + 3) : msg;
}
