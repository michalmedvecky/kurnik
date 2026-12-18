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

// One word for where a cluster is, from what the console contract lists:
// the grant annotations and the Cluster's conditions (section 3).

import {
  ClusterObject,
  Condition,
  MachineDeploymentObject,
  MachineDeploymentTopology,
} from '../resources/types';
import { parseRefusedAnnotation, ReasonedMessage } from './reasons';

export const annotationGranted = 'kurnik.run/granted';
export const annotationReserved = 'kurnik.run/reserved';
export const annotationRefused = 'kurnik.run/refused';
export const annotationMinSize = 'cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size';
export const annotationMaxSize = 'cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size';

export type ClusterPhase =
  /** Being deleted. */
  | 'deleting'
  /** Admitted, waiting for the operator to grant its quota. */
  | 'waiting'
  /** Granted, the control plane is not initialised yet. */
  | 'provisioning'
  /** Available. */
  | 'ready'
  /**
   * Initialised but not available: during a rollout, a scale-up or an
   * upgrade as well as after a failure. The problem says which.
   */
  | 'unavailable';

export interface ClusterState {
  phase: ClusterPhase;
  granted: boolean;
  /**
   * The operator's refusal of a cluster that waits for its grant. Growth of
   * a granted cluster is refused at admission and leaves nothing here.
   */
  refusal: ReasonedMessage | null;
  /** The first condition that is not True, to explain provisioning or unavailable. */
  problem: Condition | null;
}

export function findCondition(conds: Condition[] | undefined, type: string): Condition | undefined {
  return conds?.find(c => c.type === type);
}

// Conditions of a Cluster API v1beta2 Cluster that say something is wrong
// when False, most telling first.
const healthConditions = [
  'Available',
  'InfrastructureReady',
  'ControlPlaneAvailable',
  'WorkersAvailable',
  'RemoteConnectionProbe',
];

export function clusterState(c: ClusterObject): ClusterState {
  const ann = c.metadata.annotations ?? {};
  const granted = ann[annotationGranted] === 'true';
  const refusal = parseRefusedAnnotation(ann[annotationRefused]);
  const conds = c.status?.conditions;
  const problem =
    healthConditions
      .map(t => findCondition(conds, t))
      .find((cond): cond is Condition => !!cond && cond.status !== 'True') ?? null;

  let phase: ClusterPhase;
  if (c.metadata.deletionTimestamp) {
    phase = 'deleting';
  } else if (!granted) {
    phase = 'waiting';
  } else if (findCondition(conds, 'Available')?.status === 'True') {
    phase = 'ready';
  } else if (findCondition(conds, 'ControlPlaneInitialized')?.status === 'True') {
    phase = 'unavailable';
  } else {
    phase = 'provisioning';
  }
  return { phase, granted, refusal, problem: phase === 'ready' ? null : problem };
}

export interface PoolSize {
  name: string;
  class: string;
  /** Fixed size, when the pool is not autoscaled. */
  replicas?: number;
  /** Autoscaler bounds, when both annotations are set. */
  min?: number;
  max?: number;
}

export function poolSize(md: MachineDeploymentTopology): PoolSize {
  const a = md.metadata?.annotations ?? {};
  const min = a[annotationMinSize];
  const max = a[annotationMaxSize];
  if (min !== undefined && max !== undefined) {
    return { name: md.name, class: md.class, min: Number(min), max: Number(max) };
  }
  return { name: md.name, class: md.class, replicas: md.replicas ?? 1 };
}

/** The node pools of a cluster with their fixed size or autoscaler range. */
export function poolSizes(c: ClusterObject): PoolSize[] {
  return (c.spec.topology?.workers?.machineDeployments ?? []).map(poolSize);
}

/** "3", or "1–5" for an autoscaled pool, summed over all pools. */
export function workerCountLabel(c: ClusterObject): string {
  let lo = 0;
  let hi = 0;
  for (const p of poolSizes(c)) {
    lo += p.replicas ?? p.min ?? 0;
    hi += p.replicas ?? p.max ?? 0;
  }
  return lo === hi ? String(lo) : `${lo}–${hi}`;
}

const labelDeploymentName = 'topology.cluster.x-k8s.io/deployment-name';

export interface PoolRow extends PoolSize {
  /** Ready and current replicas of the pool's MachineDeployment, once it exists. */
  ready?: number;
  current?: number;
}

/** The pools of the topology with the counts of their MachineDeployments. */
export function poolRows(c: ClusterObject, mds: MachineDeploymentObject[]): PoolRow[] {
  return poolSizes(c).map(p => {
    const md = mds.find(m => m.metadata.labels?.[labelDeploymentName] === p.name);
    return { ...p, ready: md?.status?.readyReplicas, current: md?.status?.replicas };
  });
}

export interface DeletionProgress {
  /** When the deletion was asked for. */
  since: string;
  /** Machines of the cluster that still exist. */
  machinesLeft: number;
  /** What Cluster API says it is waiting for, from the Deleting condition. */
  message: string | null;
  /** Finalizers still holding the object: who has not let go yet. */
  waitingFor: string[];
}

/** How far the deletion of a cluster is, or null when it is not being deleted. */
export function deletionProgress(
  c: ClusterObject,
  machines: { metadata: { name: string } }[]
): DeletionProgress | null {
  const since = c.metadata.deletionTimestamp;
  if (!since) {
    return null;
  }
  const deleting = findCondition(c.status?.conditions, 'Deleting');
  return {
    since,
    machinesLeft: machines.length,
    message: deleting?.message?.trim() || null,
    waitingFor: c.metadata.finalizers ?? [],
  };
}
