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

// Restoring a cluster's etcd from one of its backups (decision 0039): the
// webhook's question, and what the annotation kurnik.run/etcd-restore-state
// and the condition EtcdRestore say of a restore.

import { ClusterObject, Condition } from '../resources/types';
import { annotationClassMove } from './classMove';
import { findCondition } from './clusterState';
import { parseReason } from './reasons';

export const annotationRestoreSnapshot = 'kurnik.run/etcd-restore-snapshot';
export const annotationRestoreConfirm = 'kurnik.run/etcd-restore-confirm';
export const annotationRestoreState = 'kurnik.run/etcd-restore-state';

/**
 * What a restore would lose, sentence by sentence, when the refusal is the
 * webhook's question for a confirmation; null for any other refusal, which
 * no confirmation gets past. `kurnik cluster restore` tells them apart by the
 * same words (cmd/kurnik/cluster.go; console contract, section 5).
 */
export function restoreQuestion(error: string | null): string[] | null {
  const { reason, text } = parseReason(error);
  const end = text.indexOf(' To confirm, set annotation ');
  if (reason !== 'EtcdRestore' || end < 0) {
    return null;
  }
  return text.slice(0, end).split(/(?<=\.) (?=[A-Z])/);
}

export interface EtcdRestore {
  snapshot: string;
  phase: string;
  /** What the restore is doing or waiting for. */
  message: string | null;
  /** Nothing has changed in the cluster yet. */
  cancellable: boolean;
  /** Cancelled; the platform has not taken it back yet. */
  cancelling: boolean;
}

/** The restore a cluster is in, or null when there is none. */
export function etcdRestore(c: ClusterObject): EtcdRestore | null {
  const raw = c.metadata.annotations?.[annotationRestoreState];
  if (!raw) {
    return null;
  }
  let state: { snapshot?: unknown; phase?: unknown; again?: unknown } = {};
  try {
    state = JSON.parse(raw) ?? {};
  } catch {
    // Still a restore: the condition says how far it is.
  }
  const phase = String(state.phase ?? '');
  const snapshot = String(state.snapshot ?? '');
  // As EtcdRestore.Cancellable in internal/controller/etcd_restore.go.
  const cancellable =
    state.again !== true && ['SavingPresentState', 'PreparingSnapshot'].includes(phase);
  return {
    snapshot,
    phase,
    message: findCondition(c.status?.conditions, 'EtcdRestore')?.message || null,
    cancellable,
    cancelling: cancellable && c.metadata.annotations?.[annotationRestoreSnapshot] !== snapshot,
  };
}

/** How the last restore ended, or null when there was none or one is under way. */
export function lastRestore(c: ClusterObject): Condition | null {
  const cond = findCondition(c.status?.conditions, 'EtcdRestore');
  return cond && cond.status !== 'Unknown' && !etcdRestore(c) ? cond : null;
}

/**
 * Whether the cluster still carries the annotations of an earlier restore
 * from the same snapshot. A restore starts only when they change, so they
 * have to go before this one can be asked for.
 */
export function restoreMarked(c: ClusterObject, snapshot: string): boolean {
  const ann = c.metadata.annotations ?? {};
  return ann[annotationRestoreSnapshot] === snapshot || !!ann[annotationRestoreConfirm];
}

/**
 * What the answer to a restore depends on, as far as the page sees it: the
 * webhook is asked again when it changes, because someone else may start a
 * restore, move the cluster or fill the quota while a dialog is open.
 */
export function restoreSituation(c: ClusterObject): string {
  const ann = c.metadata.annotations ?? {};
  const restore = etcdRestore(c);
  return JSON.stringify([
    ann[annotationRestoreSnapshot],
    ann[annotationRestoreConfirm],
    restore && [restore.snapshot, restore.phase, restore.cancellable],
    ann[annotationClassMove],
    c.spec.topology?.classRef.name,
    c.spec.topology?.version,
    c.spec.paused === true,
    findCondition(c.status?.conditions, 'EtcdBackup')?.reason,
  ]);
}

/** Whether two answers say the same but for the age of the snapshot. */
export function sameLoss(a: string[] | null, b: string[] | null): boolean {
  const ageless = (loss: string[] | null) =>
    JSON.stringify(loss?.map(s => s.replace(/, [0-9dhmin ]+ ago \(/, ' (')));
  return ageless(a) === ageless(b);
}
