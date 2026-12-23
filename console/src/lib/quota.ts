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

// What a tenant has used of its quota, for display only. The console never
// decides whether something fits: the webhook and the grant do (console
// contract, rule 4). These numbers come from Tenant.status.usage (C1).

import { ClusterObject, Quota, TenantObject } from '../resources/types';

export const quotaKeys = ['vcpus', 'memoryGiB', 'diskGiB', 'clusters'] as const;
export type QuotaKey = (typeof quotaKeys)[number];

/** The quota for backups in GiB when a tenant's has none (tenant_types.go). */
export const defaultBackupsGiB = 10;

export interface UsageRow {
  key: QuotaKey;
  quota: number;
  reserved: number;
  /** What runs on Proxmox; undefined for clusters and when not measured. */
  measured?: number;
  /** quota - reserved, never below 0. */
  left: number;
  /** reserved / quota in percent, 0..100+, 0 when the quota is 0. */
  percent: number;
}

export function usageRows(t: TenantObject): UsageRow[] {
  const quota = t.spec.quota;
  const reserved = t.status?.usage?.reserved;
  const measured = t.status?.usage?.measured;
  return quotaKeys.map(key => {
    const q = quota?.[key] ?? 0;
    const r = reserved?.[key] ?? 0;
    return {
      key,
      quota: q,
      reserved: r,
      measured: key === 'clusters' ? undefined : measured?.[key],
      left: Math.max(0, q - r),
      percent: q > 0 ? Math.round((r / q) * 100) : 0,
    };
  });
}

/** The level of a usage bar: fine below 75 %, warning to 100 %, over above. */
export function usageLevel(percent: number): 'ok' | 'warning' | 'over' {
  if (percent > 100) {
    return 'over';
  }
  return percent >= 75 ? 'warning' : 'ok';
}

/**
 * What a granted cluster reserves, from the annotation kurnik.run/reserved
 * (JSON with the keys of the quota). Null when the cluster has not been
 * granted or the annotation does not parse.
 */
export function clusterReserved(c: ClusterObject): Quota | null {
  const raw = c.metadata.annotations?.['kurnik.run/reserved'];
  if (!raw) {
    return null;
  }
  try {
    const v = JSON.parse(raw);
    if (typeof v !== 'object' || v === null) {
      return null;
    }
    return {
      vcpus: Number(v.vcpus) || 0,
      memoryGiB: Number(v.memoryGiB) || 0,
      diskGiB: Number(v.diskGiB) || 0,
      clusters: Number(v.clusters) || 0,
    };
  } catch {
    return null;
  }
}
