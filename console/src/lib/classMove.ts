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

// A cluster's move to a newer class release (decision 0038): what the
// annotation kurnik.run/class-move and the condition ClassMove say of it.

import { ClusterObject } from '../resources/types';
import { findCondition } from './clusterState';

export const annotationClassMove = 'kurnik.run/class-move';

export interface ClassMove {
  /** The releases the cluster's nodes may be of. */
  from: string[];
  to: string;
  phase: string;
  /** What the move is doing or waiting for. */
  message: string | null;
  /** The class to put back to cancel the move; null when it is too late. */
  cancelTo: string | null;
}

/** The move a cluster is on, or null when it is not moving. */
export function classMove(c: ClusterObject): ClassMove | null {
  const raw = c.metadata.annotations?.[annotationClassMove];
  if (!raw) {
    return null;
  }
  let state: { from?: unknown; to?: unknown; phase?: unknown } = {};
  try {
    state = JSON.parse(raw) ?? {};
  } catch {
    // Still a move: the condition says how far it is.
  }
  const from = Array.isArray(state.from) ? state.from.map(String) : [];
  const phase = String(state.phase ?? '');
  return {
    from,
    to: String(state.to ?? ''),
    phase,
    message: findCondition(c.status?.conditions, 'ClassMove')?.message || null,
    // As ClassMove.Cancellable in internal/controller/class_move.go.
    cancelTo: phase === 'Preparing' && from.length === 1 ? from[0] : null,
  };
}
