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

// One cluster: where it is, its node pools and nodes, how to reach it, and
// what happened to it. Everything comes from objects an owner may read
// (console contract, section 3).

import { K8s, useTranslation } from '@kinvolk/headlamp-plugin/lib';
import {
  Link,
  Loader,
  NameValueTable,
  ObjectEventList,
  SectionBox,
  SimpleTable,
  StatusLabel,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Alert, Box, Button, Typography } from '@mui/material';
import { ReactNode, useState } from 'react';
import { useParams } from 'react-router-dom';
import { sendsMetrics, tenantOfNamespace } from '../lib/alerts';
import { snapshotsOf } from '../lib/backups';
import { classesTaking, OfferedClass, offeredClass, systemNamespace } from '../lib/classes';
import { classMove } from '../lib/classMove';
import {
  clusterState,
  controlPlaneNodes,
  deletionProgress,
  findCondition,
  nodeOS,
  PoolRow,
  poolRows,
} from '../lib/clusterState';
import { etcdRestore } from '../lib/etcdRestore';
import {
  AccessData,
  accessOf,
  accessProblem,
  buildKubeconfig,
  providerFromPlatform,
} from '../lib/kubeconfig';
import { clusterReserved } from '../lib/quota';
import { upgradeOf, upgradeVersions } from '../lib/upgrade';
import {
  CapiCluster,
  ClusterClass,
  EtcdSnapshot,
  labelClusterName,
  Machine,
  MachineDeployment,
} from '../resources/kubeObjects';
import {
  ClusterObject,
  Condition,
  EtcdSnapshotObject,
  MachineDeploymentObject,
  MachineObject,
} from '../resources/types';
import { ClusterAlertsSection } from './Alerts';
import { BackupsSection } from './Backups';
import { BackupScheduleDialog } from './BackupSchedule';
import { nodeOSText, PhaseLabel, ReasonAlert } from './common';
import { DeleteClusterDialog, DeletionSection } from './DeleteCluster';
import { routeHome } from './Landing';
import { LoadSection } from './Load';
import { MoveClusterDialog, MoveSection } from './MoveCluster';
import { RestoreClusterDialog, RestoreSection } from './RestoreCluster';
import { UpgradeClusterDialog, UpgradeSection } from './UpgradeCluster';

type T = (key: string, opts?: Record<string, unknown>) => string;

/** Cluster API machine phases in words; an unknown phase as it is. */
function machinePhaseText(t: T, phase?: string): string {
  switch (phase) {
    case 'Pending':
      return t('Pending');
    case 'Provisioning':
      return t('Starting');
    case 'Provisioned':
      return t('Started, joining');
    case 'Running':
      return t('Running');
    case 'Deleting':
      return t('Deleting');
    case 'Failed':
      return t('Failed');
    default:
      return phase ?? '';
  }
}

function ConditionsTable({ conditions }: { conditions?: Condition[] }) {
  const { t } = useTranslation();
  return (
    <SimpleTable
      columns={[
        { label: t('Condition'), getter: (c: Condition) => c.type },
        {
          label: t('Status'),
          getter: (c: Condition) => (
            <StatusLabel
              status={c.status === 'True' ? 'success' : c.status === 'False' ? 'error' : ''}
            >
              {c.status}
            </StatusLabel>
          ),
        },
        { label: t('Reason'), getter: (c: Condition) => c.reason ?? '' },
        { label: t('Message'), getter: (c: Condition) => c.message ?? '' },
      ]}
      data={conditions ?? []}
      emptyMessage={t('No conditions yet.')}
    />
  );
}

function download(filename: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'application/yaml' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function AccessSection({
  cluster,
  access,
  accessError,
  platformProvider,
}: {
  cluster: string;
  access: AccessData | null;
  accessError?: boolean;
  platformProvider: boolean;
}) {
  const { t } = useTranslation();
  if (accessError) {
    return (
      <SectionBox title={t('Access')}>
        <Alert severity="error">{t('Could not read how to reach this cluster.')}</Alert>
      </SectionBox>
    );
  }
  const problem = accessProblem(access);
  if (problem === 'notYet' || !access) {
    return (
      <SectionBox title={t('Access')}>
        <Typography>
          {t('The address of the cluster is written once its control plane runs.')}
        </Typography>
      </SectionBox>
    );
  }
  const kubeconfig = problem === null ? buildKubeconfig(cluster, access) : null;
  const foreign = !!access.oidcIssuerURL && !platformProvider;
  return (
    <SectionBox title={t('Access')}>
      <NameValueTable
        rows={[
          { name: t('API server'), value: access.server ?? '' },
          { name: t('Identity provider'), value: access.oidcIssuerURL || t('none') },
          { name: t('Client ID'), value: access.oidcClientID ?? '', hide: !access.oidcClientID },
        ]}
      />
      {foreign && (
        <Alert severity="warning" sx={{ mt: 2 }}>
          {t(
            "This cluster signs in through an identity provider an owner of the tenant chose, not the platform's. Download the kubeconfig only if you trust {{issuer}}.",
            { issuer: access.oidcIssuerURL }
          )}
        </Alert>
      )}
      {kubeconfig && (
        <Box sx={{ mt: 2 }}>
          <Button variant="contained" onClick={() => download(`${cluster}.kubeconfig`, kubeconfig)}>
            {t('Download kubeconfig')}
          </Button>
          <Typography variant="caption" display="block" sx={{ mt: 1 }} color="text.secondary">
            {t(
              'You sign in with your own account through the identity provider. The kubeconfig needs the kubelogin plugin (kubectl oidc-login) and holds no secret.'
            )}
          </Typography>
        </Box>
      )}
      {problem === 'noProvider' && (
        <Alert severity="info" sx={{ mt: 2 }}>
          {t(
            'This cluster trusts no identity provider, so the console cannot build a kubeconfig for it. Ask a platform administrator for access.'
          )}
        </Alert>
      )}
      {problem === 'incomplete' && (
        <Alert severity="warning" sx={{ mt: 2 }}>
          {t(
            'The sign-in settings of this cluster are incomplete (no client ID or no valid CA certificate), so the console cannot build a kubeconfig. Check the variable oidc of the cluster.'
          )}
        </Alert>
      )}
    </SectionBox>
  );
}

export function ClusterDetailView({
  cluster,
  deployments,
  machines,
  access,
  accessError,
  alerts,
  load,
  backups,
  newerClasses = [],
  onMove,
  newerVersions = [],
  onUpgrade,
  onDelete,
}: {
  cluster: ClusterObject;
  deployments: MachineDeploymentObject[];
  machines: MachineObject[] | null;
  access: AccessData | null;
  accessError?: boolean;
  /** The section with the cluster's alerts. */
  alerts?: ReactNode;
  /** The section with the load of its nodes and volumes. */
  load?: ReactNode;
  /** The section with the cluster's backups. */
  backups?: ReactNode;
  /** Classes that take this cluster, newest first. */
  newerClasses?: OfferedClass[];
  /** Opens the dialog that moves the cluster to a newer class. */
  onMove?: () => void;
  /** Kubernetes versions the cluster can go to on its class. */
  newerVersions?: string[];
  /** Opens the dialog that upgrades Kubernetes. */
  onUpgrade?: () => void;
  /** Opens the deletion dialog; no button when absent. */
  onDelete?: () => void;
}) {
  const { t } = useTranslation();
  const state = clusterState(cluster);
  const deletion = deletionProgress(cluster, machines);
  const topo = cluster.spec.topology;
  const move = classMove(cluster);
  const restore = etcdRestore(cluster);
  // Once its add-ons have begun to change, a moving cluster can be sent on to
  // a newer release, the way out when the one it goes to is at fault.
  const movable = !move || !['Preparing', 'Cancelling'].includes(move.phase);
  const canMove = onMove && movable && !restore && newerClasses.length > 0 && state.granted;
  // A move and a restore replace nodes too, some of them of an older version.
  const upgrade = !move && !restore ? upgradeOf(cluster, machines) : null;
  const canUpgrade =
    onUpgrade && !move && !restore && !upgrade && newerVersions.length > 0 && state.granted;
  const reserved = clusterReserved(cluster);
  const controlPlanes = controlPlaneNodes(cluster);
  return (
    <>
      <SectionBox
        title={cluster.metadata.name}
        headerProps={{
          actions:
            onDelete && !deletion
              ? [
                  ...(canUpgrade
                    ? [
                        <Button key="upgrade" variant="outlined" onClick={onUpgrade} sx={{ mr: 1 }}>
                          {t('Upgrade Kubernetes')}
                        </Button>,
                      ]
                    : []),
                  ...(canMove
                    ? [
                        <Button key="move" variant="outlined" onClick={onMove} sx={{ mr: 1 }}>
                          {t('Move to a newer class')}
                        </Button>,
                      ]
                    : []),
                  <Button key="delete" color="error" variant="outlined" onClick={onDelete}>
                    {t('Delete cluster')}
                  </Button>,
                ]
              : null,
        }}
      >
        {state.phase === 'waiting' && state.refusal && <ReasonAlert message={state.refusal} />}
        {state.phase === 'waiting' && !state.refusal && (
          <Alert severity="info">
            {t('The platform has not decided on the quota of this cluster yet.')}
          </Alert>
        )}
        {state.problem && state.phase !== 'waiting' && state.problem.message && (
          <Alert
            severity={
              ['provisioning', 'moving', 'restoring'].includes(state.phase) ? 'info' : 'warning'
            }
            sx={{ my: 1 }}
          >
            {state.problem.message}
          </Alert>
        )}
        <NameValueTable
          rows={[
            { name: t('State'), value: <PhaseLabel phase={state.phase} /> },
            { name: t('Kubernetes version'), value: topo?.version ?? '' },
            {
              name: t('Class'),
              value: canMove
                ? t('{{name}} (newer: {{newest}})', {
                    name: topo?.classRef.name,
                    newest: newerClasses[0].name,
                  })
                : topo?.classRef.name ?? '',
            },
            {
              name: controlPlanes === null ? t('Control plane') : t('Control plane nodes'),
              value:
                controlPlanes === null
                  ? t('hosted: the platform runs it, without nodes of yours')
                  : String(controlPlanes),
            },
            { name: t('Node operating system'), value: nodeOSText(nodeOS(cluster)) },
            {
              name: t('Reserved quota'),
              value: reserved
                ? t('{{vcpus}} vCPUs, {{memoryGiB}} GiB memory, {{diskGiB}} GiB disk', {
                    vcpus: reserved.vcpus,
                    memoryGiB: reserved.memoryGiB,
                    diskGiB: reserved.diskGiB,
                  })
                : t('none yet'),
            },
            {
              name: t('Created'),
              value: cluster.metadata.creationTimestamp
                ? new Date(cluster.metadata.creationTimestamp).toLocaleString()
                : '',
            },
          ]}
        />
      </SectionBox>
      {deletion && <DeletionSection progress={deletion} />}
      {restore && !deletion && <RestoreSection cluster={cluster} restore={restore} />}
      {move && !deletion && <MoveSection cluster={cluster} move={move} />}
      {upgrade && !deletion && <UpgradeSection upgrade={upgrade} />}
      {alerts}
      {load}
      <SectionBox title={t('Node pools')}>
        <SimpleTable
          columns={[
            { label: t('Name'), getter: (p: PoolRow) => p.name },
            {
              label: t('Size'),
              getter: (p: PoolRow) =>
                p.replicas !== undefined
                  ? String(p.replicas)
                  : t('{{min}} to {{max}}, autoscaled', { min: p.min, max: p.max }),
            },
            {
              label: t('Ready'),
              getter: (p: PoolRow) =>
                p.current === undefined ? '—' : `${p.ready ?? 0} / ${p.current}`,
            },
            { label: t('Operating system'), getter: (p: PoolRow) => nodeOSText(p.nodeOS) },
          ]}
          data={poolRows(cluster, deployments)}
          emptyMessage={t('This cluster has no node pools.')}
        />
      </SectionBox>
      <SectionBox title={t('Nodes')}>
        <SimpleTable
          columns={[
            { label: t('Name'), getter: (m: MachineObject) => m.metadata.name },
            {
              label: t('Role'),
              getter: (m: MachineObject) =>
                m.metadata.labels?.['cluster.x-k8s.io/control-plane'] !== undefined
                  ? t('control plane')
                  : t('worker'),
            },
            {
              label: t('Phase'),
              getter: (m: MachineObject) => machinePhaseText(t, m.status?.phase),
            },
            {
              label: t('Ready'),
              getter: (m: MachineObject) => {
                const r = findCondition(m.status?.conditions, 'Ready');
                return r ? (
                  <StatusLabel
                    status={r.status === 'True' ? 'success' : 'warning'}
                    title={r.message || undefined}
                  >
                    {r.status === 'True' ? t('Yes') : t('No')}
                  </StatusLabel>
                ) : (
                  '—'
                );
              },
            },
            { label: t('Version'), getter: (m: MachineObject) => m.spec.version ?? '' },
          ]}
          data={machines ?? []}
          emptyMessage={t('No nodes yet.')}
        />
      </SectionBox>
      {backups}
      <AccessSection
        cluster={cluster.metadata.name}
        access={access}
        accessError={accessError}
        platformProvider={providerFromPlatform(cluster.metadata.annotations)}
      />
      <SectionBox title={t('Conditions')}>
        <ConditionsTable conditions={cluster.status?.conditions} />
      </SectionBox>
    </>
  );
}

export function ClusterDetail() {
  const { t } = useTranslation();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  // A watched list rather than a get: a get keeps showing the last copy of
  // the object after it is gone, so a finished deletion would never show.
  const [found, error] = CapiCluster.useList({
    namespace,
    fieldSelector: `metadata.name=${name}`,
  });
  const cluster =
    found?.find(c => c.metadata.name === name && c.metadata.namespace === namespace) ?? null;
  const selector = { namespace, labelSelector: `${labelClusterName}=${name}` };
  const [deployments] = MachineDeployment.useList(selector);
  const [machines] = Machine.useList(selector);
  const [access, accessErr] = K8s.ResourceClasses.ConfigMap.useGet(`${name}-access`, namespace);
  const [snapshots, snapshotsError] = EtcdSnapshot.useList({ namespace });
  const [classes] = ClusterClass.useList({ namespace: systemNamespace });
  const [deleting, setDeleting] = useState(false);
  const [moving, setMoving] = useState(false);
  const [upgrading, setUpgrading] = useState(false);
  const [scheduling, setScheduling] = useState(false);
  const [restoring, setRestoring] = useState<EtcdSnapshotObject | null>(null);
  // A refused read gives an empty list and the error.
  if (found && !cluster && !error) {
    return (
      <SectionBox title={name}>
        <Alert severity="info">
          {t('Cluster {{name}} does not exist, or its deletion has finished.', { name })}{' '}
          <Link routeName={routeHome}>{t('Back to the kurnik console')}</Link>
        </Alert>
      </SectionBox>
    );
  }
  if (error) {
    return (
      <SectionBox title={name}>
        <Alert severity="error">{t('Could not read cluster {{name}}.', { name })}</Alert>
      </SectionBox>
    );
  }
  if (!cluster) {
    return <Loader title={t('Reading cluster {{name}}', { name })} />;
  }
  // Until a restore can no longer be cancelled, the webhook lets no other begin.
  const canRestore =
    !cluster.metadata.deletionTimestamp && !etcdRestore(cluster.jsonData)?.cancellable;
  const topo = cluster.jsonData.spec.topology;
  const tenant = tenantOfNamespace(namespace);
  const newerClasses = classesTaking(
    topo?.classRef.name ?? '',
    classes?.map(c => c.jsonData) ?? []
  );
  const ownClass = classes?.find(c => c.metadata.name === topo?.classRef.name)?.jsonData;
  const newerVersions = upgradeVersions(
    topo?.version ?? '',
    ownClass ? offeredClass(ownClass).versions : []
  );
  return (
    <>
      <ClusterDetailView
        newerClasses={newerClasses}
        onMove={() => setMoving(true)}
        newerVersions={newerVersions}
        onUpgrade={() => setUpgrading(true)}
        cluster={cluster.jsonData}
        deployments={deployments?.map(d => d.jsonData) ?? []}
        machines={machines?.map(m => m.jsonData) ?? null}
        access={accessOf(cluster.jsonData, access?.jsonData)}
        accessError={!!accessErr && accessErr.status !== 404}
        alerts={
          tenant && <ClusterAlertsSection tenant={tenant} cluster={cluster.jsonData} />
        }
        load={
          tenant &&
          clusterState(cluster.jsonData).granted &&
          sendsMetrics(cluster.jsonData) && <LoadSection tenant={tenant} cluster={cluster.jsonData} />
        }
        backups={
          <BackupsSection
            cluster={cluster.jsonData}
            snapshots={snapshots?.map(s => s.jsonData) ?? null}
            error={snapshotsError ? t('Could not read the backups.') : null}
            onRestore={canRestore ? setRestoring : undefined}
            onSchedule={cluster.metadata.deletionTimestamp ? undefined : () => setScheduling(true)}
          />
        }
        onDelete={() => setDeleting(true)}
      />
      {moving && (
        <MoveClusterDialog
          cluster={cluster.jsonData}
          targets={newerClasses}
          onClose={() => setMoving(false)}
        />
      )}
      {upgrading && (
        <UpgradeClusterDialog
          cluster={cluster.jsonData}
          versions={newerVersions}
          onClose={() => setUpgrading(false)}
        />
      )}
      {scheduling && (
        <BackupScheduleDialog
          cluster={cluster.jsonData}
          snapshots={
            snapshots
              ? snapshotsOf(
                  cluster.jsonData,
                  snapshots.map(s => s.jsonData)
                )
              : null
          }
          onClose={() => setScheduling(false)}
        />
      )}
      {restoring && (
        <RestoreClusterDialog
          key={restoring.metadata.name}
          cluster={cluster.jsonData}
          snapshot={restoring}
          onClose={() => setRestoring(null)}
        />
      )}
      <DeleteClusterDialog
        namespace={namespace}
        name={name}
        open={deleting}
        onClose={() => setDeleting(false)}
      />
      <ObjectEventList object={cluster} />
    </>
  );
}
