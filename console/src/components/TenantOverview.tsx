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

// A tenant owner's home: what the tenant may use and has reserved, and its
// clusters. Reads the Tenant by name (contract C4) and the Clusters in its
// namespace.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import {
  Link,
  Loader,
  SectionBox,
  SimpleTable,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, Box, Grid, Typography } from '@mui/material';
import { ReactNode } from 'react';
import { useParams } from 'react-router-dom';
import { useAlerts } from '../api';
import {
  clusterState,
  controlPlaneNodes,
  findCondition,
  workerCountLabel,
} from '../lib/clusterState';
import { clusterReserved, usageRows } from '../lib/quota';
import {
  AlertReceiver,
  CapiCluster,
  EtcdSnapshot,
  RetainedVolume,
  Tenant,
} from '../resources/kubeObjects';
import { ClusterObject, TenantObject } from '../resources/types';
import { AlertReceiversSection } from './AlertReceivers';
import { AlertsView } from './Alerts';
import { TenantBackupsSection } from './Backups';
import { ConditionAlert, PhaseLabel, ReasonAlert, UsageBar } from './common';
import { RetainedVolumesSection } from './RetainedVolumes';

export const routeCluster = 'kurnik-cluster';

export function QuotaSection({ tenant }: { tenant: TenantObject }) {
  const { t } = useTranslation();
  const conds = tenant.status?.conditions;
  const measuredTime = tenant.status?.usage?.measuredTime;
  const retained = tenant.status?.usage?.retainedVolumesGiB;
  return (
    <SectionBox title={t('Tenant {{name}}', { name: tenant.metadata.name })}>
      <ConditionAlert condition={findCondition(conds, 'Ready')} />
      <ConditionAlert condition={findCondition(conds, 'WithinQuota')} />
      <ConditionAlert condition={findCondition(conds, 'UsageMeasured')} />
      <Grid container spacing={4}>
        {usageRows(tenant).map(row => (
          <Grid item xs={12} md={6} key={row.key}>
            <UsageBar row={row} />
          </Grid>
        ))}
      </Grid>
      <Typography variant="caption" color="text.secondary">
        {t(
          'Reserved is what granted clusters may take at their largest: every node pool at its maximum, plus one extra machine for the control plane and for each pool during an upgrade. New clusters and growth are checked against it.'
        )}
        {measuredTime &&
          ' ' +
            t('Measured on Proxmox at {{time}}.', {
              time: new Date(measuredTime).toLocaleString(),
            })}
        {!!retained && ' ' + t('Retained volumes take {{n}} GiB.', { n: retained })}
      </Typography>
    </SectionBox>
  );
}

export function ClusterTable({
  clusters,
  error,
  showNamespace = false,
}: {
  clusters: ClusterObject[] | null;
  error?: string | null;
  showNamespace?: boolean;
}) {
  const { t } = useTranslation();
  const columns = [
    {
      label: t('Name'),
      getter: (c: ClusterObject) => (
        <Link
          routeName={routeCluster}
          params={{ namespace: c.metadata.namespace ?? '', name: c.metadata.name }}
        >
          {c.metadata.name}
        </Link>
      ),
      sort: (a: ClusterObject, b: ClusterObject) => a.metadata.name.localeCompare(b.metadata.name),
    },
    ...(showNamespace
      ? [{ label: t('Namespace'), getter: (c: ClusterObject) => c.metadata.namespace }]
      : []),
    {
      label: t('State'),
      getter: (c: ClusterObject) => <PhaseLabel phase={clusterState(c).phase} />,
    },
    { label: t('Version'), getter: (c: ClusterObject) => c.spec.topology?.version ?? '' },
    { label: t('Class'), getter: (c: ClusterObject) => c.spec.topology?.classRef.name ?? '' },
    {
      label: t('Control plane'),
      getter: (c: ClusterObject) => controlPlaneNodes(c) ?? t('hosted'),
    },
    { label: t('Workers'), getter: (c: ClusterObject) => workerCountLabel(c) },
    {
      label: t('Reserved'),
      getter: (c: ClusterObject) => {
        const r = clusterReserved(c);
        return r
          ? t('{{vcpus}} vCPUs, {{memoryGiB}} GiB', { vcpus: r.vcpus, memoryGiB: r.memoryGiB })
          : '—';
      },
    },
  ];
  return (
    <SimpleTable
      columns={columns}
      data={clusters}
      errorMessage={error ?? null}
      emptyMessage={t('No clusters yet.')}
    />
  );
}

/** The refusals of clusters that wait for their grant. */
export function WaitingClusters({ clusters }: { clusters: ClusterObject[] }) {
  const { t } = useTranslation();
  const waiting = clusters
    .map(c => ({ c, s: clusterState(c) }))
    .filter(({ s }) => s.phase === 'waiting' && s.refusal);
  if (waiting.length === 0) {
    return null;
  }
  return (
    <Box sx={{ mb: 2 }}>
      {waiting.map(({ c, s }) => (
        <Box key={c.metadata.name}>
          <Typography variant="body2" sx={{ fontWeight: 500, mt: 1 }}>
            {t('Cluster {{name}} waits:', { name: c.metadata.name })}
          </Typography>
          <ReasonAlert message={s.refusal!} />
        </Box>
      ))}
    </Box>
  );
}

export function TenantOverviewView({
  tenant,
  clusters,
  clustersError,
  alerts,
  volumes,
  backups,
}: {
  tenant: TenantObject;
  clusters: ClusterObject[] | null;
  clustersError?: string | null;
  /** The sections with the tenant's alerts and where they are sent. */
  alerts?: ReactNode;
  /** The section with the volumes that outlived their cluster. */
  volumes?: ReactNode;
  /** The section with what the tenant's backups take. */
  backups?: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <>
      <QuotaSection tenant={tenant} />
      {alerts}
      <SectionBox
        title={t('Clusters')}
        headerProps={{
          actions: [
            <Link
              key="new"
              routeName="kurnik-new-cluster"
              params={{ tenant: tenant.metadata.name }}
            >
              {t('New cluster')}
            </Link>,
          ],
        }}
      >
        {clusters && <WaitingClusters clusters={clusters} />}
        <ClusterTable clusters={clusters} error={clustersError} />
      </SectionBox>
      {volumes}
      {backups}
    </>
  );
}

export function TenantOverview({ name }: { name: string }) {
  const { t } = useTranslation();
  const [tenants, error] = Tenant.useList({ fieldSelector: `metadata.name=${name}` });
  const tenant = tenants?.[0]?.jsonData;
  const namespace = tenant?.status?.namespace;
  if (error) {
    return (
      <SectionBox title={name}>
        <Alert severity="error">{t('Could not read tenant {{name}}.', { name })}</Alert>
      </SectionBox>
    );
  }
  if (!tenant) {
    return <Loader title={t('Reading tenant {{name}}', { name })} />;
  }
  if (!namespace) {
    return (
      <>
        <QuotaSection tenant={tenant} />
        <Alert severity="info" sx={{ mx: 2 }}>
          {t('The tenant is being set up: it has no namespace for clusters yet.')}
        </Alert>
      </>
    );
  }
  return <TenantClusters tenant={tenant} namespace={namespace} />;
}

function TenantClusters({ tenant, namespace }: { tenant: TenantObject; namespace: string }) {
  const { t } = useTranslation();
  const [clusters, error] = CapiCluster.useList({ namespace });
  const alerts = useAlerts(tenant.metadata.name);
  const [receivers, receiversError] = AlertReceiver.useList({ namespace });
  const [volumes, volumesError] = RetainedVolume.useList({ namespace });
  const [snapshots, snapshotsError] = EtcdSnapshot.useList({ namespace });
  return (
    <TenantOverviewView
      tenant={tenant}
      clusters={clusters?.map(c => c.jsonData) ?? null}
      clustersError={error ? t('Could not read the clusters.') : null}
      alerts={
        <>
          <AlertsView state={alerts} namespace={namespace} />
          <AlertReceiversSection
            namespace={namespace}
            off={alerts.off}
            receivers={receivers?.map(r => r.jsonData) ?? null}
            error={receiversError ? t('Could not read where alerts are sent.') : null}
          />
        </>
      }
      volumes={
        <RetainedVolumesSection
          volumes={volumes?.map(v => v.jsonData) ?? null}
          clusters={clusters?.map(c => c.jsonData) ?? null}
          error={volumesError ? t('Could not read the retained volumes.') : null}
        />
      }
      backups={
        <TenantBackupsSection
          tenant={tenant}
          snapshots={snapshots?.map(s => s.jsonData) ?? null}
          error={snapshotsError ? t('Could not read the backups.') : null}
        />
      }
    />
  );
}

/** The overview of the tenant named in the URL. */
export function TenantPage() {
  const { tenant } = useParams<{ tenant: string }>();
  return <TenantOverview key={tenant} name={tenant} />;
}
