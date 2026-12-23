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

// Upgrading a cluster to a newer Kubernetes version: which versions its class
// has for it, and how far a running upgrade is. The API server decides whether
// a cluster may be upgraded; this only spares the user a list of refusals.

import { ClusterObject, MachineObject } from '../resources/types';
import { compareReleases } from './classes';
import { findCondition } from './clusterState';

/** Versions are written with and without the v; Cluster API takes both. */
const plain = (version: string) => version.replace(/^v/, '');

const minorOf = (version: string): [number, number] | null => {
  const m = /^(\d+)\.(\d+)\./.exec(plain(version));
  return m && [Number(m[1]), Number(m[2])];
};

/**
 * The offered versions a cluster can go to next, in the class's order: newer
 * ones, by at most one minor version (docs/upgrade-kubernetes.md).
 */
export function upgradeVersions(current: string, offered: string[]): string[] {
  const from = minorOf(current);
  if (!from) {
    return [];
  }
  return offered.filter(v => {
    const to = minorOf(v);
    return (
      !!to &&
      to[0] === from[0] &&
      to[1] <= from[1] + 1 &&
      compareReleases(plain(v), plain(current)) > 0
    );
  });
}

export interface Upgrade {
  to: string;
  /** Nodes that run the new version already. */
  done: number;
  /** Nodes of another version that have yet to go. */
  old: number;
  /** What Cluster API waits for. */
  message: string | null;
}

/** The upgrade a cluster is in, or null when its nodes have its version. */
export function upgradeOf(c: ClusterObject, machines: MachineObject[] | null): Upgrade | null {
  const to = c.spec.topology?.version;
  if (!to || !machines?.length) {
    return null;
  }
  const current = machines.filter(m => plain(m.spec.version ?? '') === plain(to));
  const old = machines.length - current.length;
  // A new cluster and one that only scales have no node of another version.
  if (!old) {
    return null;
  }
  const topology = findCondition(c.status?.conditions, 'TopologyReconciled');
  return {
    to,
    done: current.filter(m => m.status?.phase === 'Running').length,
    old,
    message: (topology?.status !== 'True' && topology?.message) || null,
  };
}
