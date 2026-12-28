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

// Small pieces the screens share.

import { useTranslation } from '@kinvolk/headlamp-plugin/lib';
import { StatusLabel } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, AlertTitle, Box, LinearProgress, Typography } from '@mui/material';
import { ClusterPhase } from '../lib/clusterState';
import { QuotaKey, usageLevel, UsageRow } from '../lib/quota';
import { ReasonedMessage } from '../lib/reasons';
import { Condition } from '../resources/types';

type T = (key: string, opts?: Record<string, unknown>) => string;

/**
 * A short translated title for a stable reason of the platform (console
 * contract, section 6), or null when the console has none: then the
 * English message speaks for itself. Every key is a literal, so the
 * catalogue extraction finds it.
 */
export function reasonTitle(t: T, reason: string): string | null {
  switch (reason) {
    case 'OverQuota':
      return t('Over the tenant quota');
    case 'Reservation':
      return t('Quota this cluster reserves');
    case 'TenantNotReady':
      return t('The tenant is not ready yet');
    case 'TenantNotFound':
      return t('No tenant for this namespace');
    case 'NoControllerVMID':
      return t('The tenant has no free controller VM ID');
    case 'UnsupportedVersion':
      return t('Kubernetes version not offered by this class');
    case 'ClassNotFound':
      return t('Cluster class not found');
    case 'InvalidTopology':
      return t('Invalid cluster shape');
    case 'ManagedTopologyOnly':
      return t('Only clusters with a cluster class are allowed');
    case 'ClassChange':
      return t('The cluster cannot move to this class now');
    case 'EtcdRestore':
      return t('The cluster cannot be restored from this backup now');
    case 'ChangePending':
      return t('An earlier change is still being made');
    case 'ReservedName':
      return t('This cluster name cannot be used');
    case 'HostedNotInstalled':
      return t('Hosted control planes are not set up here');
    case 'NoHostedPort':
      return t('No room for another hosted cluster');
    case 'TooManyWaiting':
      return t('Too many clusters wait for quota');
    case 'OverPoolMaximum':
      return t('Node pool above its maximum');
    case 'NativeRoutingNotAllowed':
      return t('Native routing is not allowed for this cluster');
    case 'MeasurementFailed':
      return t('Usage could not be measured');
    case 'RetainedVolumes':
      return t('This cluster has volumes marked to be kept');
    case 'VolumesUnknown':
      return t('Nobody knows whether this cluster has volumes to keep');
    case 'MailServerMissing':
      return t('This installation sends no e-mail');
    case 'WebhookAddressNotAllowed':
      return t('Webhooks must not go to this address');
    case 'TooManyAlertReceivers':
      return t('Too many places to send alerts to');
    case 'MonitoringOff':
      return t('Managed monitoring is off for this tenant');
    case 'AlertingSettingsInvalid':
      return t('The settings of the installation have a mistake');
    default:
      return null;
  }
}

/** A platform message: the translated reason as title, the English text below. */
export function ReasonAlert({
  message,
  severity = 'warning',
}: {
  message: ReasonedMessage;
  severity?: 'warning' | 'error' | 'info';
}) {
  const { t } = useTranslation();
  const title = reasonTitle(t, message.reason);
  return (
    <Alert severity={severity} sx={{ my: 1 }}>
      {title && <AlertTitle>{title}</AlertTitle>}
      {message.text}
    </Alert>
  );
}

export function phaseText(t: T, phase: ClusterPhase): string {
  switch (phase) {
    case 'deleting':
      return t('Deleting');
    case 'waiting':
      return t('Waiting for quota');
    case 'provisioning':
      return t('Creating');
    case 'restoring':
      return t('Being restored');
    case 'moving':
      return t('Moving to a newer class');
    case 'ready':
      return t('Ready');
    case 'unavailable':
      return t('Not available');
  }
}

export function PhaseLabel({ phase }: { phase: ClusterPhase }) {
  const { t } = useTranslation();
  // Waiting and creating are normal: no colour. Not available is worth a look.
  const status = phase === 'ready' ? 'success' : phase === 'unavailable' ? 'warning' : '';
  return <StatusLabel status={status}>{phaseText(t, phase)}</StatusLabel>;
}

/** The name of a node operating system (class variable nodeOS). */
export function nodeOSText(os: string): string {
  switch (os) {
    // Product names, the same in every language.
    case 'ubuntu':
      return 'Ubuntu';
    case 'flatcar':
      return 'Flatcar Container Linux';
    default:
      return os;
  }
}

export function quotaLabel(t: T, key: QuotaKey): string {
  switch (key) {
    case 'vcpus':
      return t('vCPUs');
    case 'memoryGiB':
      return t('Memory (GiB)');
    case 'diskGiB':
      return t('Disk (GiB)');
    case 'clusters':
      return t('Clusters');
  }
}

/** One quota line: reserved of quota, with what runs on Proxmox. */
export function UsageBar({ row }: { row: UsageRow }) {
  const { t } = useTranslation();
  const level = usageLevel(row.percent);
  const color = level === 'ok' ? 'primary' : level === 'warning' ? 'warning' : 'error';
  return (
    <Box sx={{ mb: 2 }}>
      <Box sx={{ display: 'flex', justifyContent: 'space-between' }}>
        <Typography variant="body2" sx={{ fontWeight: 500 }}>
          {quotaLabel(t, row.key)}
        </Typography>
        <Typography variant="body2">
          {t('{{reserved}} of {{quota}} reserved', { reserved: row.reserved, quota: row.quota })}
        </Typography>
      </Box>
      <LinearProgress
        variant="determinate"
        value={Math.min(100, row.percent)}
        color={color}
        aria-label={quotaLabel(t, row.key)}
        sx={{ height: 8, borderRadius: 4, my: 0.5 }}
      />
      <Typography variant="caption" color="text.secondary">
        {row.measured !== undefined
          ? t('{{left}} left, {{measured}} in use on Proxmox', {
              left: row.left,
              measured: row.measured,
            })
          : t('{{left}} left', { left: row.left })}
      </Typography>
    </Box>
  );
}

/** A False condition of a Tenant or environment, as an alert; nothing when True. */
export function ConditionAlert({ condition }: { condition?: Condition }) {
  if (!condition || condition.status === 'True') {
    return null;
  }
  return (
    <ReasonAlert
      message={{ reason: condition.reason ?? '', text: condition.message ?? '' }}
      severity="warning"
    />
  );
}
