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

// The tenant's alerts, as the read API of managed monitoring answers them
// (contract monitoring.md, section 8): the platform's default alerts and
// those of the tenant's own rules.

import { ClusterObject } from '../resources/types';

export interface FiringAlert {
  /** The rule's name, for example KurnikNodeNotReady. */
  name: string;
  severity: 'critical' | 'warning' | 'info';
  /** What is wrong, in the rule's words; '' when it has none. */
  summary: string;
  /** The cluster it is about; '' when it is about the tenant. */
  cluster: string;
  /** When the condition was first met. */
  since: string;
  /** Tells alerts of the same rule apart. */
  key: string;
}

interface PrometheusAlert {
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
  state?: string;
  activeAt?: string;
}

/** The read API's path for one Prometheus read of a tenant. */
export function metricsPath(tenant: string, read: string): string {
  return (
    `/apis/monitoring.kurnik.run/v1alpha1/tenants/${encodeURIComponent(tenant)}` +
    `/prometheus/api/v1/${read}`
  );
}

/**
 * The path that asks whether metrics of the cluster's own collector arrive.
 * Alerts on them cannot fire when they do not, and nothing else says so. The
 * name of a cluster is a DNS label, so it needs no quoting in the query.
 */
export function reportingPath(tenant: string, cluster: string): string {
  const query = `count(up{cluster="${cluster}"})`;
  return metricsPath(tenant, `query?query=${encodeURIComponent(query)}`);
}

/** Whether a query found anything; null when the answer is not one of Prometheus. */
export function hasSeries(answer: unknown): boolean | null {
  const a = answer as { status?: string; data?: { result?: unknown[] } } | null;
  return a?.status === 'success' && Array.isArray(a.data?.result) ? a.data!.result.length > 0 : null;
}

/** The tenant whose clusters are in this namespace, `tenant-<tenant>`; null for another. */
export function tenantOfNamespace(namespace: string): string | null {
  return /^tenant-(.+)$/.exec(namespace)?.[1] ?? null;
}

const rank = { critical: 0, warning: 1, info: 2 };

function severityOf(value: string | undefined): FiringAlert['severity'] {
  return value === 'critical' || value === 'info' ? value : 'warning';
}

/**
 * The alerts that fire, the most serious and then the newest first. Pending
 * ones are left out: their condition has not lasted long enough yet, and most
 * of them go by themselves. Null when the answer is not one of Prometheus.
 */
export function firingAlerts(answer: unknown): FiringAlert[] | null {
  const a = answer as { status?: string; data?: { alerts?: PrometheusAlert[] | null } } | null;
  if (a?.status !== 'success' || !a.data) {
    return null;
  }
  return (a.data.alerts ?? [])
    .filter(x => x.state === 'firing')
    .map(x => ({
      name: x.labels?.alertname ?? '',
      severity: severityOf(x.labels?.severity),
      summary: x.annotations?.summary || x.annotations?.description || '',
      cluster: x.labels?.cluster ?? '',
      since: x.activeAt ?? '',
      key: JSON.stringify(Object.entries(x.labels ?? {}).sort()),
    }))
    .sort(
      (x, y) =>
        rank[x.severity] - rank[y.severity] ||
        (Date.parse(y.since) || 0) - (Date.parse(x.since) || 0) ||
        x.key.localeCompare(y.key)
    );
}

/**
 * The alerts for the page of a cluster: its own, and the one that says that
 * the platform's alerts about clusters cannot fire.
 */
export function alertsOfCluster(alerts: FiringAlert[], cluster: string): FiringAlert[] {
  return alerts.filter(
    a => a.cluster === cluster || (!a.cluster && a.name === 'KurnikPlatformMetricsMissing')
  );
}

/** Whether the cluster sends its metrics to managed monitoring (its default). */
export function sendsMetrics(c: ClusterObject): boolean {
  return c.spec.topology?.variables?.find(v => v.name === 'managedMonitoring')?.value !== false;
}
