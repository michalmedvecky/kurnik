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

// What is wrong now, from the tenant's alerts in managed monitoring.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import {
  Link,
  SectionBox,
  SimpleTable,
  StatusLabel,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert } from '@mui/material';
import { Monitored, useAlerts, useReporting } from '../api';
import { alertsOfCluster, FiringAlert, sendsMetrics } from '../lib/alerts';
import { ClusterObject } from '../resources/types';

type T = (key: string, opts?: Record<string, unknown>) => string;

/** The platform's default alerts in words; another rule by its own name. */
export function alertTitle(t: T, name: string): string {
  switch (name) {
    case 'KurnikTargetDown':
      return t('A part of the cluster does not report');
    case 'KurnikNodeNotReady':
      return t('A node is not ready');
    case 'KurnikNodeFilesystemAlmostFull':
      return t('The disk of a node is almost full');
    case 'KurnikNodeMemoryLow':
      return t('A node is running out of memory');
    case 'KurnikPodCrashLooping':
      return t('An application keeps restarting');
    case 'KurnikPersistentVolumeAlmostFull':
      return t('A volume is almost full');
    case 'KurnikQuotaNearlyUsed':
      return t('The quota is nearly used up');
    case 'KurnikClusterRefused':
      return t('A cluster or a change to it was refused');
    case 'KurnikNodePoolAtMaximum':
      return t('A node pool cannot grow any more');
    case 'KurnikClusterControllerDown':
      return t('A part of the platform that serves the cluster is down');
    case 'KurnikMachinesNotRunning':
      return t('Nodes do not start');
    case 'KurnikMachinesNotDeleted':
      return t('Nodes cannot be removed');
    case 'KurnikEtcdBackupOverdue':
      return t('The cluster has no recent backup');
    case 'KurnikEtcdBackupQuotaNearlyUsed':
      return t('The quota for backups is nearly used up');
    case 'KurnikPlatformMetricsMissing':
      return t('The platform does not report');
    default:
      return name;
  }
}

function SeverityLabel({ severity }: { severity: FiringAlert['severity'] }) {
  const { t } = useTranslation();
  switch (severity) {
    case 'critical':
      return <StatusLabel status="error">{t('Critical')}</StatusLabel>;
    case 'warning':
      return <StatusLabel status="warning">{t('Warning')}</StatusLabel>;
    case 'info':
      return <StatusLabel status="">{t('Information')}</StatusLabel>;
  }
}

/**
 * The alerts that fire: of one cluster when it is given, else of the whole
 * tenant. On a cluster's page it also says when the cluster's metrics do not
 * arrive: then alerts about its nodes and applications cannot fire.
 */
export function AlertsView({
  state,
  cluster,
  reporting,
  namespace,
}: {
  state: Monitored<FiringAlert[]>;
  cluster?: ClusterObject;
  /** Whether metrics of the cluster arrive; null while not known. */
  reporting?: boolean | null;
  /** Where the tenant's clusters are, for links to them. */
  namespace: string;
}) {
  const { t } = useTranslation();
  const { value: alerts, error, off } = state;
  if (off) {
    return (
      <SectionBox title={t('Alerts')}>
        <Alert severity="info">
          {t(
            'Managed monitoring is not installed or is off for this tenant, so there are no alerts.'
          )}
        </Alert>
      </SectionBox>
    );
  }
  const shown = cluster ? alerts && alertsOfCluster(alerts, cluster.metadata.name) : alerts;
  const columns = [
    {
      label: t('Severity'),
      gridTemplate: 'min-content',
      getter: (a: FiringAlert) => <SeverityLabel severity={a.severity} />,
    },
    { label: t('Alert'), getter: (a: FiringAlert) => alertTitle(t, a.name) },
    ...(cluster
      ? []
      : [
          {
            label: t('Cluster'),
            getter: (a: FiringAlert) =>
              a.cluster ? (
                <Link routeName="kurnik-cluster" params={{ namespace, name: a.cluster }}>
                  {a.cluster}
                </Link>
              ) : (
                '—'
              ),
          },
        ]),
    { label: t('Details'), gridTemplate: '2fr', getter: (a: FiringAlert) => a.summary },
    {
      label: t('Since'),
      gridTemplate: 'min-content',
      getter: (a: FiringAlert) => (a.since ? new Date(a.since).toLocaleString() : ''),
    },
  ];
  return (
    <SectionBox title={t('Alerts')}>
      {error && (
        <Alert severity="warning" sx={{ my: 1 }}>
          {alerts
            ? t('Could not read the alerts now, these may be old: {{error}}', { error })
            : t('Could not read the alerts: {{error}}', { error })}
        </Alert>
      )}
      {cluster && !sendsMetrics(cluster) && (
        <Alert severity="info" sx={{ my: 1 }}>
          {t(
            'This cluster sends no metrics (its variable managedMonitoring is false), so nothing here watches its nodes and applications.'
          )}
        </Alert>
      )}
      {cluster && sendsMetrics(cluster) && reporting === false && (
        <Alert severity="warning" sx={{ my: 1 }}>
          {t(
            'No metrics of this cluster arrive, so alerts about its nodes and applications cannot fire. A new cluster needs a few minutes after its nodes are ready.'
          )}
        </Alert>
      )}
      {(alerts || !error) && (
        <SimpleTable columns={columns} data={shown} emptyMessage={t('No alerts are firing.')} />
      )}
    </SectionBox>
  );
}

/** The alerts of a tenant, on its page. */
export function TenantAlertsSection({ tenant, namespace }: { tenant: string; namespace: string }) {
  return <AlertsView state={useAlerts(tenant)} namespace={namespace} />;
}

/** The alerts of one cluster, on its page. */
export function ClusterAlertsSection({
  tenant,
  cluster,
}: {
  tenant: string;
  cluster: ClusterObject;
}) {
  const { name, namespace = '' } = cluster.metadata;
  return (
    <AlertsView
      state={useAlerts(tenant)}
      reporting={useReporting(tenant, name).value}
      cluster={cluster}
      namespace={namespace}
    />
  );
}
