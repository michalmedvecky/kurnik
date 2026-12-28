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
// Where a tenant's alerts are sent (decision 0047), from the AlertReceivers in
// its namespace. For display and for the form: the platform decides what it
// accepts.

import { AlertReceiverObject, AlertReceiverSpec, Condition } from '../resources/types';
import { findCondition } from './clusterState';

/** Every new value of this annotation asks for one test alert. */
export const annotationTestAlert = 'kurnik.run/test-alert';

export type ReceiverKind = 'email' | 'slack' | 'json';

export function kindOf(r: AlertReceiverObject): ReceiverKind {
  return r.spec.webhook?.format ?? 'email';
}

/**
 * The addresses of an e-mail receiver; of a webhook only the server, because the
 * rest of its address is often a password.
 */
export function sentTo(r: AlertReceiverObject): string {
  if (r.spec.email) {
    return r.spec.email.to.join(', ');
  }
  try {
    return new URL(r.spec.webhook?.url ?? '').host;
  } catch {
    return '';
  }
}

/** The condition Ready when it is about the receiver as it is now. */
export function receiverReady(r: AlertReceiverObject): Condition | undefined {
  const c = findCondition(r.status?.conditions, 'Ready');
  return c?.observedGeneration === r.metadata.generation ? c : undefined;
}

/** Whether alerts are sent to it as it is now, also when something else is wrong. */
export function inUse(r: AlertReceiverObject): boolean {
  return !!r.status?.usedGeneration && r.status.usedGeneration === r.metadata.generation;
}

export type TestState = 'none' | 'running' | 'delivered' | 'failed' | 'notSent';

/** What became of the last test alert; one of an earlier address does not count. */
export function testState(r: AlertReceiverObject): TestState {
  const asked = r.metadata.annotations?.[annotationTestAlert];
  if (asked && asked !== r.status?.lastTest) {
    return 'running';
  }
  const c = findCondition(r.status?.conditions, 'TestDelivered');
  if (!c || c.status === 'Unknown' || c.observedGeneration !== r.metadata.generation) {
    return 'none';
  }
  if (c.status === 'True') {
    return 'delivered';
  }
  return c.reason === 'NotReady' ? 'notSent' : 'failed';
}

export interface ReceiverForm {
  name: string;
  kind: ReceiverKind;
  /** The e-mail addresses, separated by commas, spaces or lines. */
  to: string;
  url: string;
  criticalOnly: boolean;
}

export const emptyForm: ReceiverForm = {
  name: '',
  kind: 'email',
  to: '',
  url: '',
  criticalOnly: false,
};

/** Whether Kubernetes takes this as a name; it says so itself, but not plainly. */
export function nameFits(name: string): boolean {
  return /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name);
}

export function addressesOf(text: string): string[] {
  return text.split(/[\s,;]+/).filter(Boolean);
}

/** The object the form describes; null while something is missing in it or wrong with its name. */
export function receiverOf(namespace: string, form: ReceiverForm): AlertReceiverObject | null {
  const name = form.name.trim();
  const to = addressesOf(form.to);
  const url = form.url.trim();
  if (!nameFits(name) || !(form.kind === 'email' ? to.length : url)) {
    return null;
  }
  const spec: AlertReceiverSpec = {
    minSeverity: form.criticalOnly ? 'critical' : 'warning',
    ...(form.kind === 'email' ? { email: { to } } : { webhook: { url, format: form.kind } }),
  };
  return {
    apiVersion: 'kurnik.run/v1alpha1',
    kind: 'AlertReceiver',
    metadata: { name, namespace },
    spec,
  };
}
