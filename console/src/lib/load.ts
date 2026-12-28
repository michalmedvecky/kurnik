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

// How loaded a cluster is, from the metrics its collector sends to managed
// monitoring (contract monitoring.md, sections 5 and 8). The name of a cluster
// is a DNS label, so it needs no quoting in a query.

import { metricsPath } from './alerts';

export interface LoadPoint {
  /** Milliseconds since 1970. */
  time: number;
  /** Used part, 0 to 1; null where no metrics arrived. */
  used: number | null;
}

export interface VolumeUse {
  namespace: string;
  claim: string;
  /** Used part of the volume, 0 to 1. */
  used: number;
}

export type LoadKind = 'cpu' | 'memory';

export const loadHours = 24;
const stepSeconds = 300;

function loadQuery(kind: LoadKind, cluster: string): string {
  const c = `cluster="${cluster}"`;
  // A processor that waits for a disk is free for other work.
  return kind === 'cpu'
    ? `1 - avg(sum without (mode) (rate(node_cpu_seconds_total{${c},mode=~"idle|iowait"}[5m])))`
    : `1 - sum(node_memory_MemAvailable_bytes{${c}}) / sum(node_memory_MemTotal_bytes{${c}})`;
}

/**
 * The path that reads the last day of a cluster's load, on whole steps. Not
 * from before it was created: metrics know a cluster by its name only, and an
 * earlier one may have had the same.
 */
export function loadPath(
  tenant: string,
  cluster: string,
  created: string | undefined,
  kind: LoadKind,
  nowMs: number
): string {
  const end = Math.floor(nowMs / 1000 / stepSeconds) * stepSeconds;
  const born = Math.ceil((Date.parse(created ?? '') || 0) / 1000 / stepSeconds) * stepSeconds;
  const start = Math.min(end, Math.max(end - loadHours * 3600, born));
  const params = new URLSearchParams({
    query: loadQuery(kind, cluster),
    start: String(start),
    end: String(end),
    step: String(stepSeconds),
  });
  return metricsPath(tenant, `query_range?${params}`);
}

/** The path that reads the fullest volumes of a cluster. */
export function volumesPath(tenant: string, cluster: string): string {
  const c = `cluster="${cluster}"`;
  const query =
    'topk(20, 1 - min by (namespace, persistentvolumeclaim) ' +
    `(kubelet_volume_stats_available_bytes{${c}} / (kubelet_volume_stats_capacity_bytes{${c}} > 0)))`;
  return metricsPath(tenant, `query?${new URLSearchParams({ query })}`);
}

interface Result {
  metric?: Record<string, string>;
  value?: [number, string];
  values?: [number, string][];
}

function results(answer: unknown): Result[] | null {
  const a = answer as { status?: string; data?: { result?: Result[] } } | null;
  return a?.status === 'success' && Array.isArray(a.data?.result) ? a.data!.result : null;
}

const part = (value: number) => Math.min(1, Math.max(0, value));

/**
 * The points of a load, with an empty one wherever steps are missing, so that
 * a gap is drawn as a gap. No points when there are no metrics; null when the
 * answer is not one of Prometheus.
 */
export function loadPoints(answer: unknown): LoadPoint[] | null {
  const series = results(answer);
  if (!series) {
    return null;
  }
  const points: LoadPoint[] = [];
  for (const [seconds, text] of series[0]?.values ?? []) {
    const value = Number(text);
    if (!Number.isFinite(value)) {
      continue;
    }
    const time = seconds * 1000;
    const last = points[points.length - 1];
    if (last && time - last.time > 1.5 * stepSeconds * 1000) {
      points.push({ time: last.time + stepSeconds * 1000, used: null });
    }
    points.push({ time, used: part(value) });
  }
  return points;
}

/** The volumes, the fullest first; null when the answer is not one of Prometheus. */
export function volumeUses(answer: unknown): VolumeUse[] | null {
  return (
    results(answer)
      ?.map(r => ({
        namespace: r.metric?.namespace ?? '',
        claim: r.metric?.persistentvolumeclaim ?? '',
        used: part(Number(r.value?.[1])),
      }))
      .filter(v => Number.isFinite(v.used))
      .sort((a, b) => b.used - a.used || a.claim.localeCompare(b.claim)) ?? null
  );
}

export interface LoadSummary {
  latest: number;
  /** When the latest was measured. */
  at: number;
  /** Nothing has come for a while: the latest is not the load of now. */
  old: boolean;
  /** The highest of the day. */
  highest: number;
}

/** What a load comes to at a time; null without points. */
export function loadSummary(points: LoadPoint[], nowMs: number): LoadSummary | null {
  const last = points[points.length - 1];
  if (!last || last.used === null) {
    return null;
  }
  return {
    latest: last.used,
    at: last.time,
    // A point is up to two steps old before the next is read.
    old: nowMs - last.time > 3 * stepSeconds * 1000,
    highest: Math.max(...points.map(p => p.used ?? 0)),
  };
}

/** 0.934 as "93%". */
export function percent(used: number): string {
  return `${Math.round(used * 100)}%`;
}
