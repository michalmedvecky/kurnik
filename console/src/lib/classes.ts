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

// What the platform offers, read from the ClusterClasses in kurnik-system
// (console contract, C5): family and release labels, the offered
// Kubernetes versions, and the size limits from the variable schemas.

import { ClusterClassObject, SizeVariableSchema } from '../resources/types';

export const systemNamespace = 'kurnik-system';
export const labelFamily = 'kurnik.run/class-family';
export const labelRelease = 'kurnik.run/release';
export const annotationVersions = 'kurnik.run/kubernetes-versions';

export interface OfferedClass {
  name: string;
  family: string;
  release: string;
  /** Recommended first. Empty: the class offers any version. */
  versions: string[];
  /** The worker classes a node pool can use. */
  workerClasses: string[];
}

export function offeredClass(cc: ClusterClassObject): OfferedClass {
  const labels = cc.metadata.labels ?? {};
  const versions = (cc.metadata.annotations?.[annotationVersions] ?? '')
    .split(',')
    .map(v => v.trim())
    .filter(Boolean);
  return {
    name: cc.metadata.name,
    family: labels[labelFamily] ?? '',
    release: labels[labelRelease] ?? '',
    versions,
    workerClasses: (cc.spec.workers?.machineDeployments ?? []).map(md => md.class),
  };
}

/** Compares releases like v0.1.0 numerically; unknown parts sort first. */
export function compareReleases(a: string, b: string): number {
  const parse = (r: string) =>
    r
      .replace(/^v/, '')
      .split(/[.-]/)
      .map(p => (/^\d+$/.test(p) ? Number(p) : -1));
  const pa = parse(a);
  const pb = parse(b);
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const d = (pa[i] ?? -1) - (pb[i] ?? -1);
    if (d !== 0) {
      return d;
    }
  }
  return 0;
}

/**
 * The newest release of each family, the classes a new cluster is offered.
 * Classes without a family label are left out: they are not part of a
 * release.
 */
export function newestPerFamily(classes: ClusterClassObject[]): OfferedClass[] {
  const best = new Map<string, OfferedClass>();
  for (const cc of classes) {
    const o = offeredClass(cc);
    if (!o.family) {
      continue;
    }
    const cur = best.get(o.family);
    if (!cur || compareReleases(o.release, cur.release) > 0) {
      best.set(o.family, o);
    }
  }
  const order = ['standard', 'standard-ha', 'hosted'];
  return [...best.values()].sort((a, b) => {
    const ia = order.indexOf(a.family);
    const ib = order.indexOf(b.family);
    return (
      (ia < 0 ? order.length : ia) - (ib < 0 ? order.length : ib) ||
      a.family.localeCompare(b.family)
    );
  });
}

export interface SizeField {
  min?: number;
  max?: number;
  default?: number;
}

export interface SizeSchema {
  vcpus: SizeField;
  memoryGiB: SizeField;
  diskGiB: SizeField;
}

/**
 * The limits of a size variable (controlPlaneSize or workerSize) from the
 * class's schema, for the bounds of a form. Null when the class does not
 * declare the variable.
 */
export function sizeSchema(cc: ClusterClassObject, variable: string): SizeSchema | null {
  const v = cc.spec.variables?.find(x => x.name === variable);
  if (!v) {
    return null;
  }
  const s = v.schema.openAPIV3Schema;
  const objDefault = (
    typeof s.default === 'object' && s.default !== null ? s.default : {}
  ) as Record<string, unknown>;
  const field = (k: keyof SizeSchema): SizeField => {
    const p: SizeVariableSchema = s.properties?.[k] ?? {};
    const d = p.default ?? objDefault[k];
    return {
      min: p.minimum,
      max: p.maximum,
      default: typeof d === 'number' ? d : undefined,
    };
  };
  return { vcpus: field('vcpus'), memoryGiB: field('memoryGiB'), diskGiB: field('diskGiB') };
}
