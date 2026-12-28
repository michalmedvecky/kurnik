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

// Calls to the management cluster's API that the Headlamp classes do not
// cover. All go through Headlamp's backend with the user's own token.

import { ApiProxy, Utils } from '@kinvolk/headlamp-plugin/lib';
import { useEffect, useState } from 'react';
import { annotationTestAlert } from './lib/alertReceivers';
import { FiringAlert, firingAlerts, hasSeries, metricsPath, reportingPath } from './lib/alerts';
import { annotationDeleteRetained } from './lib/deleteCluster';
import { annotationRestoreConfirm, annotationRestoreSnapshot } from './lib/etcdRestore';
import {
  LoadKind,
  loadPath,
  LoadPoint,
  loadPoints,
  volumesPath,
  VolumeUse,
  volumeUses,
} from './lib/load';
import { apiErrorMessage, parseWarningHeader } from './lib/reasons';
import {
  adminReviewRequest,
  ownedTenants,
  ResourceRule,
  rulesReviewRequest,
  Viewer,
} from './lib/whoami';
import { AlertReceiverObject, Quota } from './resources/types';

function post(path: string, body: object) {
  return ApiProxy.request(path, {
    method: 'POST',
    body: JSON.stringify(body),
    headers: { 'Content-Type': 'application/json' },
  });
}

export async function fetchViewer(): Promise<Viewer> {
  const [rules, admin] = await Promise.all([
    post('/apis/authorization.k8s.io/v1/selfsubjectrulesreviews', rulesReviewRequest('default')),
    post('/apis/authorization.k8s.io/v1/selfsubjectaccessreviews', adminReviewRequest()),
  ]);
  const resourceRules: ResourceRule[] = rules?.status?.resourceRules ?? [];
  return {
    admin: admin?.status?.allowed === true,
    tenants: ownedTenants(resourceRules),
    incomplete: rules?.status?.incomplete === true,
  };
}

// Permissions rarely change while a page is open, and the cluster overview
// and the console's home both ask, one right after the other. One answer per
// cluster is kept for a minute; a failed lookup is not kept.
const viewerCacheMs = 60_000;
const viewerCache = new Map<string, { at: number; viewer: Promise<Viewer> }>();

function cachedViewer(): Promise<Viewer> {
  const key = Utils.getCluster() ?? '';
  const hit = viewerCache.get(key);
  if (hit && Date.now() - hit.at < viewerCacheMs) {
    return hit.viewer;
  }
  const viewer = fetchViewer();
  viewerCache.set(key, { at: Date.now(), viewer });
  viewer.catch(() => viewerCache.delete(key));
  return viewer;
}

export interface ViewerState {
  viewer: Viewer | null;
  error: string | null;
}

/** Who the user is to kurnik: administrator, owner of some tenants, or neither. */
export function useViewer(): ViewerState {
  const [state, setState] = useState<ViewerState>({ viewer: null, error: null });
  useEffect(() => {
    let live = true;
    cachedViewer()
      .then(viewer => live && setState({ viewer, error: null }))
      .catch(err => live && setState({ viewer: null, error: apiErrorMessage(err) }));
    return () => {
      live = false;
    };
  }, []);
  return state;
}

/** An answer of managed monitoring, read again and again. */
export interface Monitored<V> {
  /** The last answer; null until there is one. */
  value: V | null;
  /** Why the last read failed; the value is then that of an earlier one. */
  error: string | null;
  /** Managed monitoring is not installed, or off for the tenant. */
  off: boolean;
}

const monitoringEveryMs = 30_000;

/**
 * Reads a path of the read API again and again while the page is open. key
 * says what is read; path is asked before every read, as one may hold the time.
 * parse returns null for what is not an answer.
 */
function useMonitoring<V>(
  key: string,
  path: () => string,
  parse: (answer: unknown) => V | null,
  everyMs: (value: V | null) => number = () => monitoringEveryMs
): Monitored<V> {
  const nothing: Monitored<V> = { value: null, error: null, off: false };
  const [state, setState] = useState(nothing);
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout>;
    setState(nothing);
    const read = async () => {
      let value: V | null = null;
      let next: (was: Monitored<V>) => Monitored<V>;
      try {
        const got = parse(await ApiProxy.request(path()));
        value = got;
        next = was =>
          got !== null
            ? { value: got, error: null, off: false }
            : { ...was, error: 'unexpected answer', off: false };
      } catch (err) {
        // Without managed monitoring the API server does not know the path;
        // for a tenant that has it off, the gateway answers the same.
        const off = (err as { status?: number })?.status === 404;
        next = was =>
          off ? { ...nothing, off } : { ...was, error: apiErrorMessage(err), off: false };
      }
      if (live) {
        setState(next);
        timer = setTimeout(read, everyMs(value));
      }
    };
    read();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [key]);
  return state;
}

/** The alerts of a tenant that fire. */
export function useAlerts(tenant: string): Monitored<FiringAlert[]> {
  const path = metricsPath(tenant, 'alerts');
  return useMonitoring(path, () => path, firingAlerts);
}

/** Whether metrics that a cluster's own collector sends arrive now. */
export function useReporting(tenant: string, cluster: string): Monitored<boolean> {
  const path = reportingPath(tenant, cluster);
  return useMonitoring(path, () => path, hasSeries);
}

// A day in steps of five minutes: there is a new point no sooner. A failure
// and a cluster without metrics yet are looked at again sooner.
const loadEveryMs = 300_000;

/** The load of a cluster's nodes over the last day. */
export function useLoad(
  tenant: string,
  cluster: string,
  created: string | undefined,
  kind: LoadKind
): Monitored<LoadPoint[]> {
  return useMonitoring(
    [tenant, cluster, created, kind].join('/'),
    () => loadPath(tenant, cluster, created, kind, Date.now()),
    loadPoints,
    points => (points?.length ? loadEveryMs : monitoringEveryMs)
  );
}

/** How full the volumes of a cluster are. */
export function useVolumes(tenant: string, cluster: string): Monitored<VolumeUse[]> {
  const path = volumesPath(tenant, cluster);
  return useMonitoring(path, () => path, volumeUses);
}

/** The API server could not be asked: no answer, a timeout or a gateway error. */
function isUnreachable(status: number | undefined): boolean {
  return (
    status === undefined || status === 408 || status === 502 || status === 503 || status === 504
  );
}

export interface AdmissionAnswer {
  /** Admission warnings, each starting with its reason. */
  warnings: string[];
  /** The refusal, when the API server did not admit the object. */
  error: string | null;
  /** The API server could not be asked: a timeout or the backend unreachable. */
  unreachable?: boolean;
  /** HTTP status of a refusal, when there was one. */
  status?: number;
}

/**
 * Sends a new Cluster to the API server, as a dry run or for real, and
 * returns what admission said (console contract, section 5). The console
 * decides nothing itself: it shows these answers.
 */
export async function createCluster(
  obj: { metadata: { name: string; namespace?: string } },
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const path =
    `/apis/cluster.x-k8s.io/v1beta2/namespaces/${encodeURIComponent(
      obj.metadata.namespace ?? ''
    )}/clusters` + (dryRun ? '?dryRun=All' : '');
  try {
    const res: Response = await ApiProxy.request(path, {
      method: 'POST',
      body: JSON.stringify(obj),
      headers: { 'Content-Type': 'application/json' },
      isJSON: false,
    });
    return { warnings: parseWarningHeader(res.headers.get('Warning')), error: null };
  } catch (err) {
    const status = (err as { status?: number })?.status;
    return {
      warnings: [],
      error: apiErrorMessage(err),
      unreachable: isUnreachable(status),
      status,
    };
  }
}

/**
 * Changes a tenant's quota with a merge patch, as a dry run or for real
 * (platform administrators only; contract section 2).
 */
export async function patchTenantQuota(
  name: string,
  quota: Quota,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const path =
    `/apis/kurnik.run/v1alpha1/tenants/${encodeURIComponent(name)}` + (dryRun ? '?dryRun=All' : '');
  try {
    const res: Response = await ApiProxy.request(path, {
      method: 'PATCH',
      body: JSON.stringify({ spec: { quota } }),
      headers: { 'Content-Type': 'application/merge-patch+json' },
      isJSON: false,
    });
    return { warnings: parseWarningHeader(res.headers.get('Warning')), error: null };
  } catch (err) {
    return { warnings: [], error: apiErrorMessage(err) };
  }
}

/** Sends a merge patch of a Cluster, as a dry run or for real. */
async function patchCluster(
  namespace: string,
  name: string,
  patch: object,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const path =
    `/apis/cluster.x-k8s.io/v1beta2/namespaces/${encodeURIComponent(namespace)}` +
    `/clusters/${encodeURIComponent(name)}` +
    (dryRun ? '?dryRun=All' : '');
  try {
    const res: Response = await ApiProxy.request(path, {
      method: 'PATCH',
      body: JSON.stringify(patch),
      headers: { 'Content-Type': 'application/merge-patch+json' },
      isJSON: false,
    });
    return { warnings: parseWarningHeader(res.headers.get('Warning')), error: null };
  } catch (err) {
    const status = (err as { status?: number })?.status;
    return {
      warnings: [],
      error: apiErrorMessage(err),
      unreachable: isUnreachable(status),
      status,
    };
  }
}

/**
 * Moves a cluster to another class release (decision 0038): the one field a
 * user changes in the cluster's file. Putting the old class back while the
 * move is prepared cancels it.
 */
export function setClusterClass(
  namespace: string,
  name: string,
  className: string,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const patch = { spec: { topology: { classRef: { name: className } } } };
  return patchCluster(namespace, name, patch, dryRun);
}

/** Upgrades a cluster to another Kubernetes version: every node is replaced. */
export function setClusterVersion(
  namespace: string,
  name: string,
  version: string,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  return patchCluster(namespace, name, { spec: { topology: { version } } }, dryRun);
}

/** Changes how often a cluster is backed up; see scheduleChange in lib/backups. */
export function setBackupSchedule(
  namespace: string,
  name: string,
  annotations: Record<string, string | null>,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  return patchCluster(namespace, name, { metadata: { annotations } }, dryRun);
}

/**
 * Asks for a restore of a cluster's etcd from one of its snapshots (decision
 * 0039). Without the confirmation the webhook refuses and says what would be
 * lost, so ask that as a dry run first.
 */
export function restoreCluster(
  namespace: string,
  name: string,
  snapshot: string,
  confirmed: boolean
): Promise<AdmissionAnswer> {
  const annotations: Record<string, string> = { [annotationRestoreSnapshot]: snapshot };
  if (confirmed) {
    annotations[annotationRestoreConfirm] = snapshot;
  }
  return patchCluster(namespace, name, { metadata: { annotations } }, !confirmed);
}

/**
 * Takes the annotations of a restore off a cluster. While a restore can still
 * be cancelled this cancels it. With a resourceVersion the API server refuses
 * when the cluster has changed since.
 */
export function clearRestore(
  namespace: string,
  name: string,
  resourceVersion?: string
): Promise<AdmissionAnswer> {
  const annotations = { [annotationRestoreSnapshot]: null, [annotationRestoreConfirm]: null };
  return patchCluster(namespace, name, { metadata: { resourceVersion, annotations } }, false);
}

/** Agrees that the volumes a user wants to keep go with the cluster, or takes that back. */
export function agreeToLoseVolumes(
  namespace: string,
  name: string,
  agree: boolean
): Promise<AdmissionAnswer> {
  const annotations = { [annotationDeleteRetained]: agree ? 'true' : null };
  return patchCluster(namespace, name, { metadata: { annotations } }, false);
}

function retainedVolumePath(namespace: string, name: string, dryRun: boolean): string {
  return (
    `/apis/kurnik.run/v1alpha1/namespaces/${encodeURIComponent(namespace)}` +
    `/retainedvolumes/${encodeURIComponent(name)}` +
    (dryRun ? '?dryRun=All' : '')
  );
}

async function admission(path: string, request: object): Promise<AdmissionAnswer> {
  try {
    const res: Response = await ApiProxy.request(path, { ...request, isJSON: false });
    return { warnings: parseWarningHeader(res.headers.get('Warning')), error: null };
  } catch (err) {
    const status = (err as { status?: number })?.status;
    return {
      warnings: [],
      error: apiErrorMessage(err),
      unreachable: isUnreachable(status),
      status,
    };
  }
}

/**
 * Gives a retained volume to a cluster of the tenant, or to none for ''. The API
 * server refuses when the volume has changed since the user saw it.
 */
export function setVolumeCluster(
  namespace: string,
  name: string,
  cluster: string,
  resourceVersion: string | undefined,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  return admission(retainedVolumePath(namespace, name, dryRun), {
    method: 'PATCH',
    body: JSON.stringify({ metadata: { resourceVersion }, spec: { clusterName: cluster || null } }),
    headers: { 'Content-Type': 'application/merge-patch+json' },
  });
}

/**
 * Deletes a retained volume with its data, as the user saw it: the API server
 * refuses when it has changed since, for example gone to a cluster.
 */
export function deleteRetainedVolume(
  namespace: string,
  name: string,
  seen: { uid?: string; resourceVersion?: string }
): Promise<AdmissionAnswer> {
  return admission(retainedVolumePath(namespace, name, false), {
    method: 'DELETE',
    body: JSON.stringify({
      apiVersion: 'v1',
      kind: 'DeleteOptions',
      preconditions: { uid: seen.uid, resourceVersion: seen.resourceVersion },
    }),
    headers: { 'Content-Type': 'application/json' },
  });
}

function alertReceiverPath(namespace: string, name: string): string {
  return (
    `/apis/kurnik.run/v1alpha1/namespaces/${encodeURIComponent(namespace)}/alertreceivers` +
    (name && `/${encodeURIComponent(name)}`)
  );
}

/** Adds a place that the tenant's alerts are sent to. */
export function createAlertReceiver(
  receiver: AlertReceiverObject,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const path = alertReceiverPath(receiver.metadata.namespace ?? '', '');
  return admission(path + (dryRun ? '?dryRun=All' : ''), {
    method: 'POST',
    body: JSON.stringify(receiver),
    headers: { 'Content-Type': 'application/json' },
  });
}

/** Asks the platform to send a test alert there; the status then says what became of it. */
export function askTestAlert(namespace: string, name: string): Promise<AdmissionAnswer> {
  return admission(alertReceiverPath(namespace, name), {
    method: 'PATCH',
    body: JSON.stringify({
      metadata: { annotations: { [annotationTestAlert]: new Date().toISOString() } },
    }),
    headers: { 'Content-Type': 'application/merge-patch+json' },
  });
}

/** Deletes the receiver the user saw, not a later one of its name. */
export function deleteAlertReceiver(receiver: AlertReceiverObject): Promise<AdmissionAnswer> {
  const { name, namespace = '', uid } = receiver.metadata;
  return admission(alertReceiverPath(namespace, name), {
    method: 'DELETE',
    body: JSON.stringify({ apiVersion: 'v1', kind: 'DeleteOptions', preconditions: { uid } }),
    headers: { 'Content-Type': 'application/json' },
  });
}

/**
 * Whether the cluster is marked so that volumes to be kept go with it; null
 * when it cannot be read. Read now: a page's own copy of the cluster can be old.
 */
export async function losesVolumes(namespace: string, name: string): Promise<boolean | null> {
  const path =
    `/apis/cluster.x-k8s.io/v1beta2/namespaces/${encodeURIComponent(namespace)}` +
    `/clusters/${encodeURIComponent(name)}`;
  try {
    const cluster = await ApiProxy.request(path);
    return cluster.metadata.annotations?.[annotationDeleteRetained] === 'true';
  } catch {
    return null;
  }
}

/**
 * Deletes a Cluster, as a dry run or for real. Cluster API then removes its
 * machines, and the platform their VMs and volumes. The dry run asks the
 * API server whether it would allow the deletion, before the user confirms.
 */
export async function deleteCluster(
  namespace: string,
  name: string,
  dryRun: boolean
): Promise<AdmissionAnswer> {
  const path =
    `/apis/cluster.x-k8s.io/v1beta2/namespaces/${encodeURIComponent(namespace)}` +
    `/clusters/${encodeURIComponent(name)}` +
    (dryRun ? '?dryRun=All' : '');
  try {
    const res: Response = await ApiProxy.request(path, { method: 'DELETE', isJSON: false });
    return { warnings: parseWarningHeader(res.headers.get('Warning')), error: null };
  } catch (err) {
    const status = (err as { status?: number })?.status;
    return {
      warnings: [],
      error: apiErrorMessage(err),
      unreachable: isUnreachable(status),
      status,
    };
  }
}
