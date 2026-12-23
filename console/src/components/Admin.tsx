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

// The platform administrator's screens: tenants with their quota and
// usage, Proxmox environments with node capacity (contract C3), every
// cluster, and changing a tenant's quota.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import {
  Link,
  SectionBox,
  SimpleTable,
  StatusLabel,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import {
  Alert,
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  LinearProgress,
  TextField,
  Typography,
} from '@mui/material';
import { useEffect, useState } from 'react';
import { AdmissionAnswer, patchTenantQuota } from '../api';
import { findCondition } from '../lib/clusterState';
import { defaultBackupsGiB, QuotaKey, quotaKeys, usageLevel } from '../lib/quota';
import { parseReason } from '../lib/reasons';
import { CapiCluster, ProxmoxEnvironment, Tenant } from '../resources/kubeObjects';
import {
  Condition,
  NodeResources,
  ProxmoxEnvironmentObject,
  Quota,
  TenantObject,
} from '../resources/types';
import { ConditionAlert, quotaLabel, ReasonAlert } from './common';
import { ClusterTable } from './TenantOverview';

export const routeTenant = 'kurnik-tenant';

function Ratio({ used, total, label }: { used: number; total: number; label: string }) {
  // Anything used of nothing is over.
  const percent = total > 0 ? Math.round((used / total) * 100) : used > 0 ? 101 : 0;
  const level = usageLevel(percent);
  return (
    <Box sx={{ minWidth: 110 }}>
      <Typography variant="body2">
        {used} / {total}
      </Typography>
      <LinearProgress
        variant="determinate"
        value={Math.min(100, percent)}
        color={level === 'ok' ? 'primary' : level === 'warning' ? 'warning' : 'error'}
        aria-label={label}
        sx={{ height: 6, borderRadius: 3 }}
      />
    </Box>
  );
}

function ReadyLabel({ obj }: { obj: { status?: { conditions?: Condition[] } } }) {
  const { t } = useTranslation();
  const ready = findCondition(obj.status?.conditions, 'Ready');
  if (!ready) {
    return <StatusLabel status="">{t('Unknown')}</StatusLabel>;
  }
  return (
    <StatusLabel
      status={ready.status === 'True' ? 'success' : 'error'}
      title={ready.message || undefined}
    >
      {ready.status === 'True' ? t('Ready') : ready.reason || t('Not ready')}
    </StatusLabel>
  );
}

/** The parts of a quota the dialog changes. */
type EditedQuota = Record<QuotaKey, number> & { etcdBackups: { storageGiB: number } };

export function QuotaDialog({
  tenant,
  open,
  onClose,
}: {
  tenant: TenantObject;
  open: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  // Not the metrics part of the quota: it is not edited here, and a merge
  // patch without it leaves another administrator's change to it alone.
  const editedQuota = (q: Quota): EditedQuota => ({
    ...(Object.fromEntries(quotaKeys.map(k => [k, q[k]])) as Record<QuotaKey, number>),
    etcdBackups: { storageGiB: q.etcdBackups?.storageGiB ?? defaultBackupsGiB },
  });
  // Read once: the tenant's status changes all the time, and an update must not
  // take back what is being typed. TenantsTable makes a new dialog each time.
  const [quota, setQuota] = useState<EditedQuota>(editedQuota(tenant.spec.quota));
  const [answer, setAnswer] = useState<AdmissionAnswer | null>(null);
  const [saving, setSaving] = useState(false);
  const [retry, setRetry] = useState(0);
  const backupsGiB = quota.etcdBackups.storageGiB;
  const whole = (n: number) => Number.isInteger(n) && n >= 0;
  const valid = quotaKeys.every(k => whole(quota[k])) && whole(backupsGiB);
  const key = JSON.stringify(quota);

  useEffect(() => {
    setAnswer(null);
    if (!open || !valid) {
      return;
    }
    let live = true;
    const timer = setTimeout(() => {
      patchTenantQuota(tenant.metadata.name, JSON.parse(key), true).then(a => live && setAnswer(a));
    }, 500);
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // retry: asks again after a failed save with the same values.
  }, [key, open, valid, tenant.metadata.name, retry]);

  const reserved = tenant.status?.usage?.reserved;
  const below = reserved ? quotaKeys.filter(k => quota[k] < (reserved[k] ?? 0)) : [];

  // The patch carries no resourceVersion: a quota another administrator
  // changed meanwhile is overwritten, like a kubectl patch would.
  const save = async () => {
    setSaving(true);
    const a = await patchTenantQuota(tenant.metadata.name, quota, false);
    setSaving(false);
    if (a.error) {
      setAnswer(a);
      setTimeout(() => setRetry(r => r + 1), 3000);
      return;
    }
    onClose();
  };

  return (
    <Dialog open={open} onClose={onClose} maxWidth="sm" fullWidth>
      <DialogTitle>{t('Quota of tenant {{name}}', { name: tenant.metadata.name })}</DialogTitle>
      <DialogContent>
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 2, mt: 1 }}>
          {quotaKeys.map((k: QuotaKey) => (
            <TextField
              key={k}
              type="number"
              label={quotaLabel(t, k)}
              value={Number.isNaN(quota[k]) ? '' : quota[k]}
              error={!whole(quota[k])}
              helperText={reserved ? t('{{n}} reserved', { n: reserved[k] ?? 0 }) : undefined}
              onChange={e =>
                setQuota({ ...quota, [k]: e.target.value === '' ? NaN : Number(e.target.value) })
              }
              sx={{ width: 160 }}
            />
          ))}
          <TextField
            type="number"
            label={t('Backups (GiB)')}
            value={Number.isNaN(backupsGiB) ? '' : backupsGiB}
            error={!whole(backupsGiB)}
            helperText={t('0 turns them off')}
            onChange={e =>
              setQuota({
                ...quota,
                etcdBackups: { storageGiB: e.target.value === '' ? NaN : Number(e.target.value) },
              })
            }
            sx={{ width: 160 }}
          />
        </Box>
        {below.length > 0 && (
          <Alert severity="info" sx={{ mt: 2 }}>
            {t(
              'The new quota is below what the tenant has reserved. Its clusters keep running; until enough is freed, the platform refuses their growth and new clusters wait.'
            )}
          </Alert>
        )}
        {answer?.error && <ReasonAlert message={parseReason(answer.error)} severity="error" />}
        {answer?.warnings.map((w, i) => (
          <ReasonAlert key={i} message={parseReason(w)} severity="warning" />
        ))}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>{t('Cancel')}</Button>
        <Button
          variant="contained"
          onClick={save}
          disabled={!valid || saving || !answer || !!answer.error}
        >
          {t('Save quota')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

export function TenantsTable({
  tenants,
  error,
}: {
  tenants: TenantObject[] | null;
  error?: string | null;
}) {
  const { t } = useTranslation();
  const [editing, setEditing] = useState<TenantObject | null>(null);
  const ratio = (k: QuotaKey) => ({
    label: quotaLabel(t, k),
    getter: (x: TenantObject) => (
      <Ratio
        used={x.status?.usage?.reserved?.[k] ?? 0}
        total={x.spec.quota[k]}
        label={quotaLabel(t, k)}
      />
    ),
  });
  return (
    <>
      <SimpleTable
        columns={[
          {
            label: t('Name'),
            getter: (x: TenantObject) => (
              <Link routeName={routeTenant} params={{ tenant: x.metadata.name }}>
                {x.metadata.name}
              </Link>
            ),
            sort: (a: TenantObject, b: TenantObject) =>
              a.metadata.name.localeCompare(b.metadata.name),
          },
          { label: t('State'), getter: (x: TenantObject) => <ReadyLabel obj={x} /> },
          { label: t('Environment'), getter: (x: TenantObject) => x.spec.environmentName },
          ratio('vcpus'),
          ratio('memoryGiB'),
          ratio('diskGiB'),
          ratio('clusters'),
          {
            label: '',
            getter: (x: TenantObject) => (
              <Button size="small" onClick={() => setEditing(x)}>
                {t('Change quota')}
              </Button>
            ),
          },
        ]}
        data={tenants}
        errorMessage={error ?? null}
        emptyMessage={t('No tenants yet.')}
      />
      {editing && <QuotaDialog tenant={editing} open onClose={() => setEditing(null)} />}
    </>
  );
}

export function EnvironmentSection({ env }: { env: ProxmoxEnvironmentObject }) {
  const { t } = useTranslation();
  const nodes = env.status?.nodeResources ?? [];
  return (
    <SectionBox title={t('Proxmox environment {{name}}', { name: env.metadata.name })}>
      <ConditionAlert condition={findCondition(env.status?.conditions, 'Ready')} />
      <Typography variant="body2" sx={{ mb: 1 }}>
        {env.status?.proxmoxVersion && !env.status.proxmoxCluster
          ? t('Proxmox VE {{version}}, one node without a cluster', {
              version: env.status.proxmoxVersion,
            })
          : t('Proxmox VE {{version}}, cluster {{cluster}}', {
              version: env.status?.proxmoxVersion ?? '?',
              cluster: env.status?.proxmoxCluster ?? '?',
            })}
      </Typography>
      <SimpleTable
        columns={[
          { label: t('Node'), getter: (n: NodeResources) => n.name },
          {
            label: t('State'),
            getter: (n: NodeResources) => (
              <StatusLabel status={n.online ? 'success' : 'error'}>
                {n.online ? t('Online') : t('Offline')}
              </StatusLabel>
            ),
          },
          {
            label: t('vCPUs allocated'),
            getter: (n: NodeResources) => (
              <Ratio used={n.allocatedVCPUs} total={n.vcpus} label={t('vCPUs allocated')} />
            ),
          },
          {
            label: t('Memory allocated (GiB)'),
            getter: (n: NodeResources) => (
              <Ratio
                used={n.allocatedMemoryGiB}
                total={n.memoryGiB}
                label={t('Memory allocated (GiB)')}
              />
            ),
          },
        ]}
        data={nodes}
        emptyMessage={t('The operator has not read the nodes yet.')}
      />
      <Typography variant="caption" color="text.secondary">
        {t(
          'Allocated counts the VMs of this installation on each node, running or not. Quota is not checked against node capacity.'
        )}
      </Typography>
    </SectionBox>
  );
}

export function AdminHome() {
  const { t } = useTranslation();
  const [tenants, tenantsError] = Tenant.useList();
  const [envs, envsError] = ProxmoxEnvironment.useList();
  const [clusters, clustersError] = CapiCluster.useList();
  return (
    <>
      <SectionBox title={t('Tenants')}>
        <TenantsTable
          tenants={tenants?.map(x => x.jsonData) ?? null}
          error={tenantsError ? t('Could not read the tenants.') : null}
        />
      </SectionBox>
      {envsError && (
        <Alert severity="error" sx={{ mx: 2 }}>
          {t('Could not read the Proxmox environments.')}
        </Alert>
      )}
      {envs?.map(e => (
        <EnvironmentSection key={e.metadata.name} env={e.jsonData} />
      ))}
      <SectionBox title={t('All clusters')}>
        <ClusterTable
          clusters={clusters?.map(c => c.jsonData) ?? null}
          error={clustersError ? t('Could not read the clusters.') : null}
          showNamespace
        />
      </SectionBox>
    </>
  );
}
