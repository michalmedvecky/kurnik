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

// The Cluster the create-cluster form writes. Only the fields of console
// contract section 2: name, class, version, control-plane replicas and
// size, node operating system, and node pools with their size or autoscaler range and worker size.
// A value equal to the class's default is left out, so the object is the
// short file a GitOps repository would hold.

import { ClusterObject, ClusterVariable, MachineDeploymentTopology } from '../resources/types';
import { isHosted, SizeSchema, systemNamespace, variableNodeOS } from './classes';
import { annotationMaxSize, annotationMinSize } from './clusterState';

export interface Size {
  vcpus: number;
  memoryGiB: number;
  diskGiB: number;
}

export interface PoolForm {
  name: string;
  workerClass: string;
  autoscale: boolean;
  replicas: number;
  min: number;
  max: number;
  size: Size;
}

export interface ClusterForm {
  name: string;
  namespace: string;
  className: string;
  version: string;
  controlPlaneReplicas: number;
  controlPlaneSize: Size;
  /** Operating system of the nodes; empty for the class's default. */
  nodeOS: string;
  pools: PoolForm[];
}

/** The default of each field of a size variable, from the class schema. */
export function defaultSize(schema: SizeSchema | null, fallback: Size): Size {
  return {
    vcpus: schema?.vcpus.default ?? fallback.vcpus,
    memoryGiB: schema?.memoryGiB.default ?? fallback.memoryGiB,
    diskGiB: schema?.diskGiB.default ?? fallback.diskGiB,
  };
}

export const sameSize = (a: Size, b: Size) =>
  a.vcpus === b.vcpus && a.memoryGiB === b.memoryGiB && a.diskGiB === b.diskGiB;

export function buildCluster(
  f: ClusterForm,
  defaults: { controlPlaneSize: Size; workerSize: Size }
): ClusterObject & { apiVersion: string; kind: string } {
  const machineDeployments: MachineDeploymentTopology[] = f.pools.map(p => {
    const md: MachineDeploymentTopology = { class: p.workerClass, name: p.name };
    if (p.autoscale) {
      md.metadata = {
        annotations: { [annotationMinSize]: String(p.min), [annotationMaxSize]: String(p.max) },
      };
    } else {
      md.replicas = p.replicas;
    }
    if (!sameSize(p.size, defaults.workerSize)) {
      md.variables = { overrides: [{ name: 'workerSize', value: { ...p.size } }] };
    }
    return md;
  });
  const hosted = isHosted(f.className);
  const topology: NonNullable<ClusterObject['spec']['topology']> = {
    classRef: { name: f.className, namespace: systemNamespace },
    version: f.version,
    // The platform runs a hosted control plane: no replicas and no size.
    ...(hosted ? {} : { controlPlane: { replicas: f.controlPlaneReplicas } }),
    workers: { machineDeployments },
  };
  const variables: ClusterVariable[] = [];
  if (!hosted && !sameSize(f.controlPlaneSize, defaults.controlPlaneSize)) {
    variables.push({ name: 'controlPlaneSize', value: { ...f.controlPlaneSize } });
  }
  if (f.nodeOS) {
    variables.push({ name: variableNodeOS, value: f.nodeOS });
  }
  if (variables.length > 0) {
    topology.variables = variables;
  }
  return {
    apiVersion: 'cluster.x-k8s.io/v1beta2',
    kind: 'Cluster',
    metadata: { name: f.name, namespace: f.namespace },
    spec: { topology },
  };
}

/**
 * Checks the form can be sent at all: names Kubernetes would refuse, and
 * pool bounds that contradict each other. Not a platform rule: those come
 * from the dry run. Empty number fields are caught here, so no NaN or null
 * reaches the object. Returns a key per broken field.
 */
export type FormProblem = 'name' | 'range' | 'duplicate' | 'number';

export function formProblems(f: ClusterForm): Record<string, FormProblem> {
  const out: Record<string, FormProblem> = {};
  const whole = (n: number) => Number.isInteger(n) && n >= 0;
  const sizeOk = (s: Size) => whole(s.vcpus) && whole(s.memoryGiB) && whole(s.diskGiB);
  if (!isHosted(f.className) && !sizeOk(f.controlPlaneSize)) {
    out.controlPlaneSize = 'number';
  }
  const dns = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
  if (!dns.test(f.name) || f.name.length > 63) {
    out.name = 'name';
  }
  const seen = new Set<string>();
  f.pools.forEach((p, i) => {
    if (!dns.test(p.name) || p.name.length > 63) {
      out[`pool${i}.name`] = 'name';
    } else if (seen.has(p.name)) {
      out[`pool${i}.name`] = 'duplicate';
    }
    seen.add(p.name);
    if (p.autoscale) {
      if (!whole(p.min) || !whole(p.max)) {
        out[`pool${i}.range`] = 'number';
      } else if (p.max < 1 || p.min > p.max) {
        out[`pool${i}.range`] = 'range';
      }
    } else if (!whole(p.replicas)) {
      out[`pool${i}.range`] = 'number';
    }
    if (!sizeOk(p.size)) {
      out[`pool${i}.size`] = 'number';
    }
  });
  return out;
}

export interface Reservation {
  reserves: Size;
  left: Size;
}

const amounts = /(\d+) vCPUs, (\d+) GiB of memory and (\d+) GiB of disk/g;

/**
 * The numbers of a [Reservation] warning, which writes the cluster's
 * reservation and then what the tenant has left, each as "<n> vCPUs, <n>
 * GiB of memory and <n> GiB of disk" (internal/webhook/cluster_quota.go).
 * Null when the text does not have both.
 */
export function parseReservation(text: string): Reservation | null {
  const found = [...text.matchAll(amounts)].map(m => ({
    vcpus: Number(m[1]),
    memoryGiB: Number(m[2]),
    diskGiB: Number(m[3]),
  }));
  return found.length >= 2 ? { reserves: found[0], left: found[1] } : null;
}
