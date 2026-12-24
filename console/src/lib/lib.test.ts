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

import { describe, expect, it } from 'vitest';
import {
  ClusterClassObject,
  ClusterObject,
  EtcdSnapshotObject,
  RetainedVolumeObject,
  TenantObject,
} from '../resources/types';
import {
  backupSchedule,
  backupUsage,
  droppedBy,
  formatBytes,
  scheduleChange,
  snapshotsOf,
  snapshotsOfDeleted,
} from './backups';
import {
  classesTaking,
  compareReleases,
  newestReleases,
  offeredClass,
  offeredClasses,
  sizeSchema,
} from './classes';
import { classMove } from './classMove';
import { buildCluster, ClusterForm, formProblems, parseReservation } from './clusterSpec';
import {
  clusterState,
  controlPlaneNodes,
  deletionProgress,
  nodeOS,
  poolRows,
  poolSizes,
  workerCountLabel,
} from './clusterState';
import { sameVolumes, volumesToLose } from './deleteCluster';
import {
  etcdRestore,
  lastRestore,
  restoreMarked,
  restoreQuestion,
  restoreSituation,
  sameLoss,
} from './etcdRestore';
import {
  accessOf,
  accessProblem,
  buildKubeconfig,
  canBuildKubeconfig,
  providerFromPlatform,
} from './kubeconfig';
import { clusterReserved, usageLevel, usageRows } from './quota';
import {
  apiErrorMessage,
  parseReason,
  parseRefusedAnnotation,
  parseWarningHeader,
} from './reasons';
import { clustersFor, sortVolumes, totalGiB, volumeProblem, volumeState } from './retainedVolumes';
import { upgradeOf, upgradeVersions } from './upgrade';
import { clusterLanding, ownedTenants } from './whoami';

describe('reasons', () => {
  it('splits a bracketed reason from the text', () => {
    expect(parseReason('[OverQuota] Cluster "web" cannot grow')).toEqual({
      reason: 'OverQuota',
      text: 'Cluster "web" cannot grow',
    });
  });
  it("finds the reason after the API server's webhook prefix", () => {
    expect(
      parseReason(
        'admission webhook "cluster.kurnik.run" denied the request: [OverQuota] Cluster "web" cannot grow'
      )
    ).toEqual({ reason: 'OverQuota', text: 'Cluster "web" cannot grow' });
    expect(parseReason('see [x] here')).toEqual({ reason: '', text: 'see [x] here' });
  });
  it('keeps a message without a reason', () => {
    expect(parseReason('plain text')).toEqual({ reason: '', text: 'plain text' });
    expect(parseReason(undefined)).toEqual({ reason: '', text: '' });
  });
  it('reads the refused annotation', () => {
    expect(parseRefusedAnnotation('OverQuota: needs 8 vCPUs')).toEqual({
      reason: 'OverQuota',
      text: 'needs 8 vCPUs',
    });
    expect(parseRefusedAnnotation('odd value')).toEqual({ reason: '', text: 'odd value' });
    expect(parseRefusedAnnotation(undefined)).toBeNull();
  });
  it('splits joined Warning headers, commas and escaped quotes included', () => {
    const h =
      '299 - "[Reservation] Cluster \\"web\\" reserves 10 vCPUs, 20 GiB", 299 - "[OverQuota] it will wait"';
    expect(parseWarningHeader(h)).toEqual([
      '[Reservation] Cluster "web" reserves 10 vCPUs, 20 GiB',
      '[OverQuota] it will wait',
    ]);
    expect(parseWarningHeader(null)).toEqual([]);
  });
  it('takes the server message out of a Headlamp error', () => {
    expect(apiErrorMessage(new Error('Forbidden - [OverQuota] no'))).toBe('[OverQuota] no');
    expect(apiErrorMessage(new Error('Unreachable'))).toBe('Unreachable');
  });
});

const tenant: TenantObject = {
  metadata: { name: 'team-a' },
  spec: {
    environmentName: 'main',
    quota: { vcpus: 40, memoryGiB: 100, diskGiB: 1000, clusters: 2 },
    network: { subnets: [{ cidr: '198.51.100.0/24', gateway: '198.51.100.1', addresses: [] }] },
    storage: ['shared'],
  },
  status: {
    usage: {
      reserved: { vcpus: 34, memoryGiB: 120, diskGiB: 100, clusters: 1 },
      measured: { vcpus: 10, memoryGiB: 20, diskGiB: 80 },
    },
  },
};

describe('quota', () => {
  it('builds one row per quota key', () => {
    const rows = usageRows(tenant);
    expect(rows.map(r => r.key)).toEqual(['vcpus', 'memoryGiB', 'diskGiB', 'clusters']);
    expect(rows[0]).toMatchObject({ quota: 40, reserved: 34, measured: 10, left: 6, percent: 85 });
    expect(rows[1]).toMatchObject({ left: 0, percent: 120 });
    expect(rows[3].measured).toBeUndefined();
  });
  it('handles a tenant without status', () => {
    const rows = usageRows({ ...tenant, status: undefined });
    expect(rows[0]).toMatchObject({ reserved: 0, left: 40, percent: 0, measured: undefined });
  });
  it('grades usage', () => {
    expect(usageLevel(10)).toBe('ok');
    expect(usageLevel(75)).toBe('warning');
    expect(usageLevel(100)).toBe('warning');
    expect(usageLevel(101)).toBe('over');
  });
});

const cluster = (
  annotations: Record<string, string>,
  conds: ClusterObject['status']
): ClusterObject => ({
  metadata: { name: 'web', namespace: 'tenant-team-a', annotations },
  spec: {
    topology: {
      classRef: { name: 'standard-v0.1.0', namespace: 'kurnik-system' },
      version: 'v1.36.7',
      controlPlane: { replicas: 3 },
      workers: {
        machineDeployments: [
          { class: 'worker', name: 'a', replicas: 2 },
          {
            class: 'worker',
            name: 'b',
            metadata: {
              annotations: {
                'cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size': '1',
                'cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size': '4',
              },
            },
          },
        ],
      },
    },
  },
  status: conds,
});

describe('cluster state', () => {
  it('is waiting until granted, with the refusal', () => {
    const s = clusterState(cluster({ 'kurnik.run/refused': 'OverQuota: no room' }, undefined));
    expect(s.phase).toBe('waiting');
    expect(s.refusal).toEqual({ reason: 'OverQuota', text: 'no room' });
  });
  it('is provisioning, then ready, then unavailable', () => {
    const g = { 'kurnik.run/granted': 'true' };
    const prov = clusterState(
      cluster(g, { conditions: [{ type: 'Available', status: 'False', reason: 'Waiting' }] })
    );
    expect(prov.phase).toBe('provisioning');
    expect(prov.problem?.type).toBe('Available');
    expect(
      clusterState(cluster(g, { conditions: [{ type: 'Available', status: 'True' }] }))
    ).toMatchObject({
      phase: 'ready',
      problem: null,
    });
    expect(
      clusterState(
        cluster(g, {
          conditions: [
            { type: 'Available', status: 'False' },
            { type: 'ControlPlaneInitialized', status: 'True' },
          ],
        })
      ).phase
    ).toBe('unavailable');
  });
  it('is deleting whatever else holds', () => {
    const c = cluster({ 'kurnik.run/granted': 'true' }, undefined);
    c.metadata.deletionTimestamp = '2026-12-17T10:00:00Z';
    expect(clusterState(c).phase).toBe('deleting');
  });
  it('reads pool sizes and autoscaler ranges', () => {
    const c = cluster({}, undefined);
    expect(poolSizes(c)).toEqual([
      { name: 'a', class: 'worker', replicas: 2 },
      { name: 'b', class: 'worker', min: 1, max: 4 },
    ]);
    expect(workerCountLabel(c)).toBe('3–6');
  });
  it('joins pools with their MachineDeployments by topology name', () => {
    const rows = poolRows(cluster({}, undefined), [
      {
        metadata: { name: 'web-a-x', labels: { 'topology.cluster.x-k8s.io/deployment-name': 'a' } },
        spec: { clusterName: 'web' },
        status: { replicas: 2, readyReplicas: 1 },
      },
    ]);
    expect(rows[0]).toMatchObject({ name: 'a', current: 2, ready: 1 });
    expect(rows[1]).toMatchObject({ name: 'b', current: undefined });
  });
  it('reads the reserved annotation', () => {
    expect(
      clusterReserved(cluster({ 'kurnik.run/reserved': '{"vcpus":8,"memoryGiB":16}' }, undefined))
    ).toEqual({
      vcpus: 8,
      memoryGiB: 16,
      diskGiB: 0,
      clusters: 0,
    });
    expect(clusterReserved(cluster({ 'kurnik.run/reserved': 'nope' }, undefined))).toBeNull();
  });
});

const cc = (
  name: string,
  family: string | undefined,
  release: string,
  versions?: string
): ClusterClassObject => ({
  metadata: {
    name,
    namespace: 'kurnik-system',
    labels: family ? { 'kurnik.run/class-family': family, 'kurnik.run/release': release } : {},
    annotations: versions ? { 'kurnik.run/kubernetes-versions': versions } : {},
  },
  spec: {
    workers: { machineDeployments: [{ class: 'worker' }] },
    variables: [
      {
        name: 'workerSize',
        schema: {
          openAPIV3Schema: {
            type: 'object',
            default: { vcpus: 4, memoryGiB: 8, diskGiB: 60 },
            properties: {
              vcpus: { type: 'integer', minimum: 1, maximum: 64, default: 4 },
              memoryGiB: { type: 'integer', minimum: 1, maximum: 512 },
              diskGiB: { type: 'integer', minimum: 20, maximum: 2000 },
            },
          },
        },
      },
    ],
  },
});

describe('deletion progress', () => {
  const base = {
    apiVersion: 'cluster.x-k8s.io/v1beta2',
    kind: 'Cluster',
    metadata: { name: 'web', namespace: 'tenant-team-a' },
    spec: {},
  } as unknown as ClusterObject;
  it('is null for a cluster not being deleted', () => {
    expect(deletionProgress(base, [])).toBeNull();
  });
  it('counts machines left and shows what Cluster API waits for', () => {
    const c = {
      ...base,
      metadata: {
        ...base.metadata,
        deletionTimestamp: '2026-12-18T08:00:00Z',
      },
      status: {
        conditions: [
          {
            type: 'Deleting',
            status: 'True',
            reason: 'WaitingForWorkersDeletion',
            message: ' * MachineDeployments: md-0 ',
          },
        ],
      },
    } as unknown as ClusterObject;
    expect(deletionProgress(c, [{ metadata: { name: 'm1' } }])).toEqual({
      since: '2026-12-18T08:00:00Z',
      machinesLeft: 1,
      message: '* MachineDeployments: md-0',
    });
    expect(deletionProgress(c, null)?.machinesLeft).toBeNull();
  });
});

describe('classes', () => {
  it('reads family, release and versions', () => {
    expect(offeredClass(cc('standard-v0.1.0', 'standard', 'v0.1.0', 'v1.36.7, v1.36.8'))).toEqual({
      hosted: false,
      movesFrom: [],
      nodeOS: [],
      name: 'standard-v0.1.0',
      family: 'standard',
      release: 'v0.1.0',
      versions: ['v1.36.7', 'v1.36.8'],
      workerClasses: ['worker'],
    });
  });
  it('compares releases numerically', () => {
    expect(compareReleases('v0.10.0', 'v0.9.1')).toBeGreaterThan(0);
    expect(compareReleases('v0.1.0', 'v0.1.0')).toBe(0);
  });
  it('offers every class, by family, newest release first', () => {
    const got = offeredClasses([
      cc('test', undefined, ''),
      cc('hosted-v0.2.0', 'hosted', 'v0.2.0'),
      cc('standard-v0.9.0', 'standard', 'v0.9.0'),
      cc('standard-v0.10.0', 'standard', 'v0.10.0'),
    ]).map(o => o.name);
    expect(got).toEqual(['standard-v0.10.0', 'standard-v0.9.0', 'hosted-v0.2.0', 'test']);
  });
  it('reads size limits with defaults from the object default', () => {
    expect(sizeSchema(cc('x', 'standard', 'v0.1.0'), 'workerSize')).toEqual({
      vcpus: { min: 1, max: 64, default: 4 },
      memoryGiB: { min: 1, max: 512, default: 8 },
      diskGiB: { min: 20, max: 2000, default: 60 },
    });
    expect(sizeSchema(cc('x', 'standard', 'v0.1.0'), 'controlPlaneSize')).toBeNull();
  });
});

describe('viewer', () => {
  it('sends only tenant owners from the cluster overview to the console', () => {
    const owner = { admin: false, tenants: ['team-a'], incomplete: false };
    expect(clusterLanding(null, false, false)).toBe('wait');
    expect(clusterLanding(owner, false, false)).toBe('console');
    expect(clusterLanding({ ...owner, incomplete: true }, false, false)).toBe('console');
    expect(clusterLanding({ ...owner, admin: true }, false, false)).toBe('overview');
    expect(clusterLanding({ ...owner, tenants: [] }, false, false)).toBe('overview');
    expect(clusterLanding(null, true, false)).toBe('overview');
    expect(clusterLanding(owner, false, true)).toBe('overview');
  });

  it('finds owned tenants from named rules', () => {
    expect(
      ownedTenants([
        {
          verbs: ['get', 'list', 'watch'],
          apiGroups: ['kurnik.run'],
          resources: ['tenants'],
          resourceNames: ['b'],
        },
        { verbs: ['get'], apiGroups: ['kurnik.run'], resources: ['tenants'], resourceNames: ['a'] },
        { verbs: ['get'], apiGroups: [''], resources: ['tenants'], resourceNames: ['other-group'] },
        {
          verbs: ['list'],
          apiGroups: ['kurnik.run'],
          resources: ['tenants'],
          resourceNames: ['no-get'],
        },
        { verbs: ['*'], apiGroups: ['*'], resources: ['*'] },
      ])
    ).toEqual(['a', 'b']);
  });
});

describe('kubeconfig', () => {
  const access = {
    server: 'https://198.51.100.10:6443',
    'ca.crt': '-----BEGIN CERTIFICATE-----\nX\n-----END CERTIFICATE-----\n',
    oidcIssuerURL: 'https://login.example.com',
    oidcClientID: 'kurnik',
  };
  it('builds an OIDC kubeconfig without secrets', () => {
    const k = buildKubeconfig('web', access)!;
    expect(k).toContain('server: "https://198.51.100.10:6443"');
    expect(k).toContain(`certificate-authority-data: ${btoa(access['ca.crt'])}`);
    expect(k).toContain('- "--oidc-issuer-url=https://login.example.com"');
    expect(k).toContain('- "--oidc-client-id=kurnik"');
    expect(k).toContain('current-context: "web"');
    expect(k).not.toMatch(/secret|token:/i);
  });
  it("asks for the platform's scopes and trusts the provider's own CA", () => {
    const plain = buildKubeconfig('web', access)!;
    expect(plain).toContain('- "--oidc-extra-scope=email"\n      - "--oidc-extra-scope=groups"\n');
    expect(plain).not.toContain('--certificate-authority-data');
    const k = buildKubeconfig('web', { ...access, oidcCA: 'PEM', oidcScopes: 'email roles' })!;
    expect(k).toContain('- "--oidc-extra-scope=email"\n      - "--oidc-extra-scope=roles"\n');
    expect(k).toContain(`- "--certificate-authority-data=${btoa('PEM')}"`);
    expect(buildKubeconfig('web', { ...access, oidcCA: 'ü—' })).toBeNull();
    expect(accessProblem({ ...access, oidcCA: 'ü—' })).toBe('incomplete');
  });
  it('is only of the cluster it was written for', () => {
    const cluster = (uid: string, issuerURL: string) => ({
      metadata: { uid },
      spec: {
        topology: {
          variables: [{ name: 'oidc', value: { issuerURL, clientID: access.oidcClientID } }],
        },
      },
    });
    const cm = { metadata: { ownerReferences: [{ uid: '1' }] }, data: access };
    expect(accessOf(cluster('1', access.oidcIssuerURL), cm)).toEqual(access);
    expect(accessOf(cluster('2', access.oidcIssuerURL), cm)).toBeNull();
    expect(accessOf(cluster('1', 'https://other.example.com'), cm)).toBeNull();
    expect(accessOf(cluster('1', access.oidcIssuerURL), { metadata: {}, data: access })).toBeNull();
    expect(accessOf(cluster('1', access.oidcIssuerURL), null)).toBeNull();
    const none = { metadata: { uid: '1' }, spec: {} };
    const plain = { server: access.server, 'ca.crt': 'PEM' };
    expect(accessOf(none, { ...cm, data: plain })).toEqual(plain);
    expect(accessOf(none, cm)).toBeNull();
  });
  it('names what keeps it from being built', () => {
    expect(accessProblem(access)).toBeNull();
    expect(accessProblem(null)).toBe('notYet');
    expect(accessProblem({ server: 'x', 'ca.crt': 'y' })).toBe('noProvider');
    expect(accessProblem({ ...access, oidcClientID: '' })).toBe('incomplete');
    expect(accessProblem({ ...access, 'ca.crt': 'ü—' })).toBe('incomplete');
    expect(buildKubeconfig('web', { ...access, 'ca.crt': 'ü—' })).toBeNull();
  });
  it('trusts only the provider the platform marked', () => {
    expect(providerFromPlatform({ 'kurnik.run/oidc': 'platform' })).toBe(true);
    expect(providerFromPlatform({ 'kurnik.run/oidc': 'mine' })).toBe(false);
    expect(providerFromPlatform(undefined)).toBe(false);
  });
  it('needs every field', () => {
    expect(canBuildKubeconfig({ ...access, oidcClientID: undefined })).toBe(false);
    expect(buildKubeconfig('web', { server: 'x' })).toBeNull();
    expect(canBuildKubeconfig(null)).toBe(false);
  });
});

describe('cluster spec', () => {
  const defaults = {
    controlPlaneSize: { vcpus: 2, memoryGiB: 4, diskGiB: 40 },
    workerSize: { vcpus: 4, memoryGiB: 8, diskGiB: 60 },
  };
  const form: ClusterForm = {
    name: 'shop',
    namespace: 'tenant-team-a',
    className: 'standard-v0.1.0',
    version: 'v1.36.7',
    nodeOS: '',
    controlPlaneReplicas: 1,
    controlPlaneSize: { vcpus: 2, memoryGiB: 4, diskGiB: 40 },
    pools: [
      {
        name: 'default',
        workerClass: 'worker',
        autoscale: false,
        replicas: 2,
        min: 1,
        max: 3,
        size: defaults.workerSize,
      },
      {
        name: 'big',
        workerClass: 'worker',
        autoscale: true,
        replicas: 2,
        min: 1,
        max: 5,
        size: { vcpus: 8, memoryGiB: 32, diskGiB: 60 },
      },
    ],
  };
  it('writes only the contract fields and leaves defaults out', () => {
    expect(buildCluster(form, defaults)).toEqual({
      apiVersion: 'cluster.x-k8s.io/v1beta2',
      kind: 'Cluster',
      metadata: { name: 'shop', namespace: 'tenant-team-a' },
      spec: {
        topology: {
          classRef: { name: 'standard-v0.1.0', namespace: 'kurnik-system' },
          version: 'v1.36.7',
          controlPlane: { replicas: 1 },
          workers: {
            machineDeployments: [
              { class: 'worker', name: 'default', replicas: 2 },
              {
                class: 'worker',
                name: 'big',
                metadata: {
                  annotations: {
                    'cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size': '1',
                    'cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size': '5',
                  },
                },
                variables: {
                  overrides: [
                    { name: 'workerSize', value: { vcpus: 8, memoryGiB: 32, diskGiB: 60 } },
                  ],
                },
              },
            ],
          },
        },
      },
    });
  });
  it('sets controlPlaneSize when it differs from the default', () => {
    const c = buildCluster(
      { ...form, controlPlaneSize: { vcpus: 4, memoryGiB: 8, diskGiB: 40 } },
      defaults
    );
    expect(c.spec.topology?.variables).toEqual([
      { name: 'controlPlaneSize', value: { vcpus: 4, memoryGiB: 8, diskGiB: 40 } },
    ]);
  });
  it('finds names and ranges Kubernetes would refuse', () => {
    expect(formProblems(form)).toEqual({});
    expect(
      formProblems({
        ...form,
        name: 'Shop',
        pools: [
          { ...form.pools[0], name: 'a' },
          { ...form.pools[1], name: 'a', min: 4, max: 2 },
        ],
      })
    ).toEqual({ name: 'name', 'pool1.name': 'duplicate', 'pool1.range': 'range' });
  });
  it('catches empty number fields before they reach the object', () => {
    expect(
      formProblems({
        ...form,
        controlPlaneSize: { vcpus: NaN, memoryGiB: 4, diskGiB: 40 },
        pools: [
          { ...form.pools[0], replicas: NaN },
          { ...form.pools[1], min: NaN, size: { vcpus: 1.5, memoryGiB: 8, diskGiB: 60 } },
        ],
      })
    ).toEqual({
      controlPlaneSize: 'number',
      'pool0.range': 'number',
      'pool1.range': 'number',
      'pool1.size': 'number',
    });
  });
  it('reads the numbers of a reservation warning', () => {
    expect(
      parseReservation(
        'Cluster "shop" reserves 12 vCPUs, 24 GiB of memory and 220 GiB of disk at its largest; tenant "team-a" has 8 vCPUs, 16 GiB of memory and 440 GiB of disk left.'
      )
    ).toEqual({
      reserves: { vcpus: 12, memoryGiB: 24, diskGiB: 220 },
      left: { vcpus: 8, memoryGiB: 16, diskGiB: 440 },
    });
    expect(parseReservation('Cluster "shop" reserves something')).toBeNull();
  });
});

describe('hosted classes and node operating systems', () => {
  const cls = (name: string, family: string, release: string, os?: unknown) =>
    ({
      metadata: {
        name,
        labels: { 'kurnik.run/class-family': family, 'kurnik.run/release': release },
      },
      spec: {
        variables: os ? [{ name: 'nodeOS', schema: { openAPIV3Schema: os } }] : [],
      },
    } as ClusterClassObject);
  const size = { vcpus: 2, memoryGiB: 4, diskGiB: 40 };
  const form: ClusterForm = {
    name: 'api',
    namespace: 'tenant-team-a',
    className: 'hosted-v0.2.0',
    version: 'v1.36.7',
    controlPlaneReplicas: 3,
    controlPlaneSize: { vcpus: NaN, memoryGiB: 4, diskGiB: 40 },
    nodeOS: 'flatcar',
    pools: [],
  };
  const defaults = { controlPlaneSize: size, workerSize: size };

  it('offers the operating systems a class declares, its default first', () => {
    const os = { type: 'string', default: 'ubuntu', enum: ['flatcar', 'ubuntu'] };
    expect(offeredClass(cls('standard-v0.6.0', 'standard', 'v0.6.0', os)).nodeOS).toEqual([
      'ubuntu',
      'flatcar',
    ]);
    expect(offeredClass(cls('standard-v0.1.0', 'standard', 'v0.1.0')).nodeOS).toEqual([]);
  });
  it('shows the newest release of each family first', () => {
    const offered = offeredClasses([
      cls('hosted-v0.1.0', 'hosted', 'v0.1.0'),
      cls('standard-v0.3.1', 'standard', 'v0.3.1'),
      cls('standard-v0.6.0', 'standard', 'v0.6.0'),
      cls('own-a', '', ''),
      cls('own-b', '', ''),
      cls('hosted-v0.2.0', 'hosted', 'v0.2.0'),
    ]);
    expect(newestReleases(offered).map(o => o.name)).toEqual([
      'standard-v0.6.0',
      'hosted-v0.2.0',
      'own-a',
      'own-b',
    ]);
  });
  it('writes a hosted cluster without a control plane of its own', () => {
    expect(formProblems(form)).toEqual({});
    const topo = buildCluster(form, defaults).spec.topology;
    expect(topo).not.toHaveProperty('controlPlane');
    expect(topo?.variables).toEqual([{ name: 'nodeOS', value: 'flatcar' }]);
  });
  it('writes the operating system only when it is not the default', () => {
    const standard = { ...form, className: 'standard-v0.6.0', controlPlaneSize: size };
    expect(buildCluster({ ...standard, nodeOS: '' }, defaults).spec.topology).not.toHaveProperty(
      'variables'
    );
    const topo = buildCluster({ ...standard, controlPlaneSize: { ...size, vcpus: 4 } }, defaults)
      .spec.topology;
    expect(topo?.controlPlane).toEqual({ replicas: 3 });
    expect(topo?.variables?.map(v => v.name)).toEqual(['controlPlaneSize', 'nodeOS']);
  });
  it('reads them back from a cluster and its pools', () => {
    const c = buildCluster(form, defaults);
    c.spec.topology!.workers!.machineDeployments = [
      { class: 'worker', name: 'a' },
      {
        class: 'worker',
        name: 'b',
        variables: { overrides: [{ name: 'nodeOS', value: 'ubuntu' }] },
      },
    ];
    expect(controlPlaneNodes(c)).toBeNull();
    expect([nodeOS(c), nodeOS(c, 'a'), nodeOS(c, 'b')]).toEqual(['flatcar', 'flatcar', 'ubuntu']);
    c.spec.topology!.classRef.name = 'standard-v0.1.0';
    delete c.spec.topology!.variables;
    expect(controlPlaneNodes(c)).toBe(1);
    expect(nodeOS(c)).toBe('ubuntu');
  });
  it('does not call a pool with replicas and bounds autoscaled', () => {
    const annotations = {
      'cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size': '0',
      'cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size': '3',
    };
    const c = buildCluster(form, defaults);
    c.spec.topology!.workers!.machineDeployments = [
      { class: 'worker', name: 'a', metadata: { annotations } },
      { class: 'worker', name: 'b', replicas: 2, metadata: { annotations } },
    ];
    expect(poolSizes(c)).toEqual([
      { name: 'a', class: 'worker', min: 0, max: 3 },
      { name: 'b', class: 'worker', replicas: 2 },
    ]);
  });
});

describe('backups', () => {
  const snap = (name: string, uid: string, time: string, expires?: string): EtcdSnapshotObject => ({
    metadata: { name },
    spec: {
      clusterName: 'web',
      clusterUID: uid,
      time,
      reason: 'scheduled',
      kubernetesVersion: 'v1.36.7',
      class: 'standard-v0.5.0',
      sizeBytes: 1024 ** 3,
      expires,
    },
  });
  const all = [
    snap('web-1', 'new', '2026-12-21T18:00:05Z'),
    snap('web-2', 'new', '2026-12-22T00:00:11Z'),
    snap('web-0', 'old', '2026-12-20T00:00:00Z', '2026-12-28T00:00:00Z'),
  ];
  const cluster = (annotations?: Record<string, string>): ClusterObject => ({
    metadata: { name: 'web', uid: 'new', annotations },
    spec: {},
  });
  it('lists the snapshots of this very cluster, newest first', () => {
    expect(snapshotsOf(cluster(), all).map(s => s.metadata.name)).toEqual(['web-2', 'web-1']);
    expect(snapshotsOfDeleted(all).map(s => s.metadata.name)).toEqual(['web-0']);
  });
  it('counts all of them, those of deleted clusters too, in the quota', () => {
    expect(backupUsage(tenant, all)).toMatchObject({ quotaGiB: 10, count: 3, percent: 30 });
    const off = { ...tenant.spec.quota, etcdBackups: { storageGiB: 0 } };
    const t = { ...tenant, spec: { ...tenant.spec, quota: off } };
    expect(backupUsage(t, all)).toMatchObject({ quotaGiB: 0, percent: 0 });
  });
  it('reads the schedule, with the defaults of the operator', () => {
    expect(backupSchedule(cluster())).toEqual({ hours: 6, keep: 28 });
    expect(
      backupSchedule(
        cluster({
          'kurnik.run/etcd-backup-every-hours': '12',
          'kurnik.run/etcd-backup-keep': '0',
        })
      )
    ).toEqual({ hours: 12, keep: 0 });
  });
  it('writes sizes for people', () => {
    expect([0, 900, 2811904, 10 * 1024 ** 3, 150 * 1024 ** 2].map(formatBytes)).toEqual([
      '0 B',
      '900 B',
      '2.7 MiB',
      '10.0 GiB',
      '150 MiB',
    ]);
  });
});

describe('backup schedule', () => {
  const cluster = (annotations: Record<string, string>): ClusterObject => ({
    metadata: { name: 'web', annotations },
    spec: {},
  });
  const hours = 'kurnik.run/etcd-backup-every-hours';
  const keep = 'kurnik.run/etcd-backup-keep';
  it('writes only what changes', () => {
    expect(scheduleChange(cluster({}), { hours: '6', keep: '28' })).toEqual({});
    expect(scheduleChange(cluster({}), { hours: '12', keep: '28' })).toEqual({ [hours]: '12' });
    const own = cluster({ [hours]: '12', [keep]: '14' });
    expect(scheduleChange(own, { hours: '12', keep: '14' })).toEqual({});
    // Back to the platform's schedule: the annotation goes.
    expect(scheduleChange(own, { hours: '6', keep: '14' })).toEqual({ [hours]: null });
    expect(scheduleChange(own, { hours: '12', keep: '0' })).toEqual({ [keep]: '0' });
    expect(scheduleChange(cluster({ [keep]: '0' }), { hours: '6', keep: '28' })).toEqual({
      [keep]: null,
    });
  });
  it('counts the backups that a smaller number deletes', () => {
    const taken = (reason: string) => ({ spec: { reason } } as EtcdSnapshotObject);
    const own = [taken('scheduled'), taken('before-v1.36.8'), taken('scheduled')];
    expect(droppedBy(1, own)).toBe(1);
    expect(droppedBy(2, own)).toBe(0);
    expect(droppedBy(0, own)).toBe(0);
  });
});

describe('upgrades', () => {
  const offered = ['v1.36.7', 'v1.36.8', 'v1.36.10', 'v1.37.4', 'v1.38.0'];
  it('offers newer versions, by one minor at most', () => {
    expect(upgradeVersions('v1.36.7', offered)).toEqual(['v1.36.8', 'v1.36.10', 'v1.37.4']);
    expect(upgradeVersions('1.36.10', offered)).toEqual(['v1.37.4']);
    expect(upgradeVersions('v1.35.2', offered)).toEqual(['v1.36.7', 'v1.36.8', 'v1.36.10']);
    expect(upgradeVersions('v1.38.0', offered)).toEqual([]);
    expect(upgradeVersions('', offered)).toEqual([]);
  });
  it('reads how far an upgrade is from the nodes', () => {
    const cluster = (status: 'True' | 'False'): ClusterObject => ({
      metadata: { name: 'web' },
      spec: { topology: { classRef: { name: 'standard-v0.6.0' }, version: 'v1.37.4' } },
      status: { conditions: [{ type: 'TopologyReconciled', status, message: 'waits' }] },
    });
    const at = (...versions: string[]) =>
      versions.map((version, i) => ({
        metadata: { name: `m${i}` },
        spec: { clusterName: 'web', version },
        status: { phase: 'Running' },
      }));
    const some = at('v1.37.4', 'v1.36.7', 'v1.36.7');
    const progress = { to: 'v1.37.4', done: 1, old: 2, message: 'waits' };
    expect(upgradeOf(cluster('False'), some)).toEqual(progress);
    // A node that only starts has not done it.
    some[0].status.phase = 'Provisioning';
    expect(upgradeOf(cluster('False'), some)).toEqual({ ...progress, done: 0 });
    expect(upgradeOf(cluster('True'), at('v1.36.7'))?.message).toBeNull();
    expect(upgradeOf(cluster('False'), at('v1.37.4', '1.37.4'))).toBeNull();
    expect(upgradeOf(cluster('False'), [])).toBeNull();
    expect(upgradeOf(cluster('False'), null)).toBeNull();
  });
});

describe('class moves', () => {
  const cls = (release: string, from?: string): ClusterClassObject => ({
    metadata: {
      name: `standard-${release}`,
      labels: { 'kurnik.run/class-family': 'standard', 'kurnik.run/release': release },
      annotations: from ? { 'kurnik.run/moves-from': from } : {},
    },
    spec: {},
  });
  const moving = (state: string): ClusterObject => ({
    metadata: {
      name: 'web',
      annotations: { 'kurnik.run/granted': 'true', 'kurnik.run/class-move': state },
    },
    spec: {},
    status: {
      conditions: [
        { type: 'Available', status: 'True' },
        { type: 'ClassMove', status: 'False', reason: 'Preparing', message: 'takes a backup' },
      ],
    },
  });
  it('offers the classes that take the cluster, newest first', () => {
    const all = [
      cls('v0.4.0'),
      cls('v0.5.0', 'standard-v0.4.0'),
      cls('v0.6.0', 'standard-v0.4.0, standard-v0.5.0'),
    ];
    const names = (c: string) => classesTaking(c, all).map(o => o.name);
    expect(names('standard-v0.4.0')).toEqual(['standard-v0.6.0', 'standard-v0.5.0']);
    expect(names('standard-v0.5.0')).toEqual(['standard-v0.6.0']);
    expect(names('standard-v0.6.0')).toEqual([]);
    expect(names('')).toEqual([]);
  });
  it('reads a move and whether it can be cancelled', () => {
    const c = moving('{"from":["a"],"to":"b","phase":"Preparing"}');
    expect(clusterState(c).phase).toBe('moving');
    expect(classMove(c)).toEqual({
      from: ['a'],
      to: 'b',
      phase: 'Preparing',
      message: 'takes a backup',
      cancelTo: 'a',
    });
    const cancelTo = (s: string) => classMove(moving(s))?.cancelTo;
    expect(cancelTo('{"from":["a"],"to":"b","phase":"UpdatingAddons"}')).toBeNull();
    // Sent on to a newer release: its add-ons have begun to change.
    expect(cancelTo('{"from":["a","b"],"to":"c","phase":"Preparing"}')).toBeNull();
    expect(classMove(moving('not JSON'))).toMatchObject({ to: '', cancelTo: null });
    expect(classMove({ metadata: { name: 'web' }, spec: {} })).toBeNull();
  });
});

describe('restores', () => {
  const denied = 'admission webhook "cluster-pause.kurnik.run" denied the request: ';
  it("tells the webhook's question from a refusal", () => {
    expect(
      restoreQuestion(
        denied +
          '[EtcdRestore] Cluster "web" would go back to its state of 2026-12-22 00:00 UTC, 9 h 5 min ago (snapshot web-1). ' +
          'Volumes keep their present data. To confirm, set annotation kurnik.run/etcd-restore-confirm to web-1 together with x.'
      )
    ).toEqual([
      'Cluster "web" would go back to its state of 2026-12-22 00:00 UTC, 9 h 5 min ago (snapshot web-1).',
      'Volumes keep their present data.',
    ]);
    expect(restoreQuestion(`${denied}[EtcdRestore] Cluster "web" is paused.`)).toBeNull();
    expect(restoreQuestion('Forbidden. To confirm, set annotation x')).toBeNull();
    expect(restoreQuestion(null)).toBeNull();
  });
  const cluster = (annotations: Record<string, string>, status = 'Unknown'): ClusterObject => ({
    metadata: { name: 'web', annotations: { 'kurnik.run/granted': 'true', ...annotations } },
    spec: {},
    status: {
      conditions: [
        { type: 'Available', status: 'False' },
        { type: 'EtcdRestore', status: status as 'True', message: 'told' },
      ],
    },
  });
  const state = (s: string) => cluster({ 'kurnik.run/etcd-restore-state': s });
  it('reads a restore and whether it can be cancelled', () => {
    const c = cluster({
      'kurnik.run/etcd-restore-snapshot': 'web-1',
      'kurnik.run/etcd-restore-state': '{"snapshot":"web-1","phase":"PreparingSnapshot"}',
    });
    expect(clusterState(c).phase).toBe('restoring');
    expect(etcdRestore(c)).toEqual({
      snapshot: 'web-1',
      phase: 'PreparingSnapshot',
      message: 'told',
      cancellable: true,
      cancelling: false,
    });
    delete c.metadata.annotations!['kurnik.run/etcd-restore-snapshot'];
    expect(etcdRestore(c)?.cancelling).toBe(true);
    const cancellable = (s: string) => etcdRestore(state(s))?.cancellable;
    expect(cancellable('{"phase":"RemovingControlPlane"}')).toBe(false);
    expect(cancellable('{"phase":"PreparingSnapshot","again":true}')).toBe(false);
    expect(cancellable('not JSON')).toBe(false);
  });
  it('shows the last result only when no restore is under way', () => {
    expect(lastRestore(cluster({}, 'True'))?.message).toBe('told');
    expect(lastRestore(cluster({}))).toBeNull();
    expect(lastRestore(cluster({ 'kurnik.run/etcd-restore-state': '{}' }, 'True'))).toBeNull();
  });
  it('finds what an earlier restore from the same snapshot left', () => {
    const c = cluster({ 'kurnik.run/etcd-restore-snapshot': 'web-1' });
    expect(restoreMarked(c, 'web-1')).toBe(true);
    expect(restoreMarked(c, 'web-2')).toBe(false);
    expect(restoreMarked(cluster({}), 'web-1')).toBe(false);
  });
  it('compares answers without the age of the snapshot', () => {
    const at = (age: string, rest = 'Volumes stay.') => [
      `Cluster "web" would go back to its state of 2026-12-22 00:00 UTC, ${age} ago (snapshot web-1).`,
      rest,
    ];
    expect(sameLoss(at('59 min'), at('1 h 0 min'))).toBe(true);
    expect(sameLoss(at('59 min'), at('2 d 3 h'))).toBe(true);
    expect(sameLoss(at('59 min'), at('59 min', 'The present state is NOT saved first.'))).toBe(
      false
    );
    expect(sameLoss(at('59 min'), null)).toBe(false);
  });
  it('notices what changes the answer', () => {
    const before = restoreSituation(cluster({}));
    expect(restoreSituation(cluster({ other: 'x' }))).toBe(before);
    expect(restoreSituation(state('{"snapshot":"web-1","phase":"SavingPresentState"}'))).not.toBe(
      before
    );
    const full = cluster({});
    full.status!.conditions!.push({ type: 'EtcdBackup', status: 'False', reason: 'QuotaUsedUp' });
    expect(restoreSituation(full)).not.toBe(before);
  });
});

describe('volumesToLose', () => {
  const refusal = 'admission webhook "cluster-delete.kurnik.run" denied the request: ';
  it('says what stays, without the command', () => {
    expect(
      volumesToLose(
        refusal +
          '[RetainedVolumes] Cluster "web" has volumes with reclaim policy Retain: vm-1-pvc-a. They stay when the cluster ' +
          'is deleted. Agree, then delete the cluster: kubectl annotate'
      )
    ).toEqual({
      reason: 'RetainedVolumes',
      text:
        'Cluster "web" has volumes with reclaim policy Retain: vm-1-pvc-a. They stay when the cluster ' +
        'is deleted.',
    });
    expect(
      volumesToLose(
        refusal +
          '[VolumesUnknown] Cluster "web" did not say. Try again when its API answers. If it never will, agree, ' +
          'then delete it: kubectl annotate'
      )?.text
    ).toBe('Cluster "web" did not say. Try again when its API answers.');
  });
  it('is agreed to again when other volumes stay', () => {
    const kept = (reason: string, text: string) => ({ reason, text });
    expect(sameVolumes(kept('RetainedVolumes', 'a'), kept('RetainedVolumes', 'a'))).toBe(true);
    expect(sameVolumes(kept('RetainedVolumes', 'a, b'), kept('RetainedVolumes', 'a'))).toBe(false);
    expect(sameVolumes(kept('VolumesUnknown', 'x'), kept('VolumesUnknown', 'y'))).toBe(true);
    expect(sameVolumes(kept('RetainedVolumes', 'a'), kept('VolumesUnknown', 'a'))).toBe(false);
    expect(sameVolumes(null, kept('RetainedVolumes', 'a'))).toBe(false);
  });
  it('is not for other refusals', () => {
    expect(volumesToLose('[PartOfCluster] part')).toBeNull();
    expect(volumesToLose(null)).toBeNull();
  });
});

describe('retained volumes', () => {
  const vol = (
    name: string,
    status: RetainedVolumeObject['status'],
    wanted = '',
    deletionTimestamp?: string
  ): RetainedVolumeObject => ({
    metadata: { name, deletionTimestamp },
    spec: { clusterName: wanted },
    status,
  });
  const ready = (reason: string, status: 'True' | 'False' = 'True', message = 'm') => [
    { type: 'Ready', status, reason, message },
  ];
  it('tells where a volume is', () => {
    const state = (...args: Parameters<typeof vol>) => volumeState(vol(...args));
    expect(state('a', { conditions: ready('Retained') })).toBe('free');
    expect(state('a', { conditions: ready('CannotLook', 'False') })).toBe('problem');
    expect(state('a', { conditions: ready('Released', 'False') })).toBe('free');
    expect(state('a', { conditions: ready('NewCluster', 'False') }, 'web')).toBe('newCluster');
    expect(state('a', { conditions: ready('NoCluster', 'False') }, 'web')).toBe('waiting');
    expect(state('a', { clusterName: 'web', conditions: ready('InCluster') }, 'web')).toBe('used');
    expect(
      state('a', { clusterName: 'web', conditions: ready('CannotLook', 'False') }, 'web')
    ).toBe('used');
    expect(state('a', { clusterName: 'web' }, 'shop')).toBe('leaving');
    expect(state('a', { clusterName: 'web', releasingSince: '2026-12-24T00:00:00Z' }, 'web')).toBe(
      'leaving'
    );
    expect(state('a', { clusterName: 'web' }, 'web', '2026-12-24T00:00:00Z')).toBe('deleting');
  });
  it('says what it waits for, not what is well', () => {
    expect(volumeProblem(vol('a', { conditions: ready('InCluster') }))).toBeUndefined();
    expect(volumeProblem(vol('a', { conditions: ready('Retained', 'True', '') }))).toBeUndefined();
    expect(volumeProblem(vol('a', { conditions: ready('InUse', 'False') }))?.message).toBe('m');
  });
  it('sorts and sums them, and offers the other clusters', () => {
    const all = [
      vol('c', { fromClusterName: 'web', sizeGiB: 3 }),
      vol('b', { fromClusterName: 'api', claimNamespace: 'x', claimName: 'z', sizeGiB: 4 }),
      vol('a', { fromClusterName: 'web' }),
    ];
    expect(sortVolumes(all).map(v => v.metadata.name)).toEqual(['b', 'a', 'c']);
    expect(totalGiB(all)).toBe(7);
    const clusters = [
      { metadata: { name: 'web' }, spec: {} },
      { metadata: { name: 'shop' }, spec: {} },
      { metadata: { name: 'gone', deletionTimestamp: '2026-12-24T00:00:00Z' }, spec: {} },
      { metadata: { name: 'api' }, spec: {} },
    ] as ClusterObject[];
    expect(clustersFor(vol('a', {}, 'web'), clusters)).toEqual(['api', 'shop']);
  });
});
