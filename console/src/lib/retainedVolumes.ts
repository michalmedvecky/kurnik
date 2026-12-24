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

// Volumes that outlived their cluster (decision 0045), from the RetainedVolumes
// in a tenant's namespace. For display: the operator moves and deletes them, and
// its condition Ready says what a volume waits for.

import { ClusterObject, Condition, RetainedVolumeObject } from '../resources/types';
import { findCondition } from './clusterState';

export type VolumeState =
  | 'deleting' // being deleted, with its data
  | 'used' // the cluster that is to have it has it
  | 'leaving' // still at a cluster that is not to have it any more
  | 'newCluster' // the cluster it is to go to is a later one of that name
  | 'waiting' // is to go to a cluster and is not there yet
  | 'problem' // no cluster is to have it, and something is wrong with it
  | 'free';

export function volumeState(v: RetainedVolumeObject): VolumeState {
  const wanted = v.spec?.clusterName ?? '';
  const has = v.status?.clusterName ?? '';
  const ready = findCondition(v.status?.conditions, 'Ready');
  if (v.metadata.deletionTimestamp) {
    return 'deleting';
  }
  if (has) {
    return has === wanted && !v.status?.releasingSince ? 'used' : 'leaving';
  }
  if (wanted) {
    return ready?.reason === 'NewCluster' ? 'newCluster' : 'waiting';
  }
  // Released: just taken back, and not looked at since.
  return ready?.status === 'False' && ready.reason !== 'Released' ? 'problem' : 'free';
}

/** The condition with what the volume waits for; undefined when it says nothing. */
export function volumeProblem(v: RetainedVolumeObject): Condition | undefined {
  const c = findCondition(v.status?.conditions, 'Ready');
  return c && c.message && !['InCluster', 'Released', 'NewCluster'].includes(c.reason ?? '')
    ? c
    : undefined;
}

/** The claim that used the volume, namespace/name; '' when it is not known. */
export function claimOf(v: RetainedVolumeObject): string {
  const s = v.status;
  return s?.claimName ? `${s.claimNamespace ?? ''}/${s.claimName}` : '';
}

export function totalGiB(volumes: RetainedVolumeObject[]): number {
  return volumes.reduce((sum, v) => sum + (v.status?.sizeGiB ?? 0), 0);
}

/** By the cluster they are from, then by claim and name. */
export function sortVolumes(volumes: RetainedVolumeObject[]): RetainedVolumeObject[] {
  const key = (v: RetainedVolumeObject) => [
    v.status?.fromClusterName ?? '',
    claimOf(v),
    v.metadata.name,
  ];
  return [...volumes].sort((a, b) => {
    const [ka, kb] = [key(a), key(b)];
    const i = ka.findIndex((k, n) => k !== kb[n]);
    return i < 0 ? 0 : ka[i].localeCompare(kb[i]);
  });
}

/** The clusters that a volume can be given to: not the one it is to go to already. */
export function clustersFor(v: RetainedVolumeObject, clusters: ClusterObject[]): string[] {
  return clusters
    .filter(c => !c.metadata.deletionTimestamp && c.metadata.name !== (v.spec?.clusterName ?? ''))
    .map(c => c.metadata.name)
    .sort((a, b) => a.localeCompare(b));
}
