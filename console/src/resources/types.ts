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

// Shapes of the objects the console reads and writes, as the console
// contract (dev-docs/contracts/console-api.md) lists them. Plain types with
// no dependency on Headlamp, so the logic in src/lib is tested without it.

export interface ObjectMeta {
  name: string;
  namespace?: string;
  uid?: string;
  creationTimestamp?: string;
  deletionTimestamp?: string;
  generation?: number;
  resourceVersion?: string;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}

export interface Condition {
  type: string;
  status: 'True' | 'False' | 'Unknown';
  reason?: string;
  message?: string;
  lastTransitionTime?: string;
  observedGeneration?: number;
}

/** The units of a tenant's quota (api/v1alpha1/tenant_types.go). */
export interface Quota {
  vcpus: number;
  memoryGiB: number;
  diskGiB: number;
  clusters: number;
  /** Backups of the clusters' etcd; 10 GiB when unset, 0 turns them off. */
  etcdBackups?: { storageGiB?: number };
}

export type MeasuredUsage = Omit<Quota, 'clusters' | 'etcdBackups'>;

export interface Range {
  start: number;
  end: number;
}

export interface TenantSpec {
  environmentName: string;
  quota: Quota;
  network: {
    subnets: {
      cidr: string;
      gateway: string;
      addresses: string[];
      loadBalancerAddresses?: string[];
    }[];
    dnsServers?: string[];
    existingVnet?: string;
  };
  storage: string[];
  owners?: string[];
}

export interface TenantClusterStatus {
  name: string;
  class?: string;
  newerClass?: string;
  controllerVMID?: number;
  granted: boolean;
  reserved?: Quota;
  reason?: string;
  message?: string;
}

export interface TenantStatus {
  conditions?: Condition[];
  namespace?: string;
  proxmox?: {
    pool?: string;
    user?: string;
    vnet?: string;
    bootstrapStorage?: string;
    vmidRange?: Range;
    machineVMIDs?: Range;
    controllerVMIDs?: Range;
  };
  clusters?: TenantClusterStatus[];
  usage?: {
    reserved: Quota;
    measured?: MeasuredUsage;
    measuredTime?: string;
    /** Of measured: the volumes that outlived their cluster. */
    retainedVolumesGiB?: number;
  };
}

export interface TenantObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: TenantSpec;
  status?: TenantStatus;
}

/** A volume that outlived the cluster it was made in (decision 0045). */
export interface RetainedVolumeObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  /** clusterName: the cluster of the tenant that is to have the volume. */
  spec?: { clusterName?: string };
  status?: {
    conditions?: Condition[];
    fromClusterName?: string;
    claimNamespace?: string;
    claimName?: string;
    sizeGiB?: number;
    /** The cluster that has the volume now. */
    clusterName?: string;
    /** Set while the volume leaves that cluster. */
    releasingSince?: string;
    /** Set for a disk of a storage that only one Proxmox node has. */
    proxmoxNode?: string;
    persistentVolume?: { name?: string; nodeStageSecret?: { name?: string; namespace?: string } };
  };
}

export interface AlertReceiverSpec {
  minSeverity?: 'warning' | 'critical';
  /** One of email and webhook is set. */
  email?: { to: string[] };
  webhook?: { url: string; format: 'slack' | 'json' };
}

/** One place that a tenant's alerts are sent to (decision 0047). */
export interface AlertReceiverObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: AlertReceiverSpec;
  status?: {
    conditions?: Condition[];
    /** The generation with which alerts are sent now; 0 for none. */
    usedGeneration?: number;
    /** The request of the last test alert that ended. */
    lastTest?: string;
  };
}

/** A stored snapshot of a cluster's etcd (decision 0039); read only. */
export interface EtcdSnapshotObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: {
    clusterName: string;
    clusterUID: string;
    time: string;
    /** scheduled, before-restore, or before-<version or class release>. */
    reason: string;
    kubernetesVersion: string;
    class: string;
    sizeBytes: number;
    /** Set once the cluster is deleted: the snapshot goes then. */
    expires?: string;
  };
}

export interface NodeResources {
  name: string;
  online: boolean;
  vcpus: number;
  memoryGiB: number;
  allocatedVCPUs: number;
  allocatedMemoryGiB: number;
}

export interface ProxmoxEnvironmentObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: {
    endpoint: { urls: string[] };
    nodes?: string[];
    storage: string[];
    vmidRange: Range;
    vmidsPerTenant?: number;
  };
  status?: {
    conditions?: Condition[];
    proxmoxVersion?: string;
    proxmoxCluster?: string;
    nodes?: string[];
    nodeResources?: NodeResources[];
  };
}

export interface ClusterVariable {
  name: string;
  value: unknown;
}

export interface MachineDeploymentTopology {
  class: string;
  name: string;
  replicas?: number;
  metadata?: { annotations?: Record<string, string> };
  variables?: { overrides?: ClusterVariable[] };
}

/** A Cluster API `Cluster` (cluster.x-k8s.io/v1beta2). */
export interface ClusterObject {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: {
    paused?: boolean;
    controlPlaneEndpoint?: { host?: string; port?: number };
    topology?: {
      classRef: { name: string; namespace?: string };
      version: string;
      controlPlane?: { replicas?: number };
      workers?: { machineDeployments?: MachineDeploymentTopology[] };
      variables?: ClusterVariable[];
    };
  };
  status?: {
    conditions?: Condition[];
    phase?: string;
  };
}

export interface MachineDeploymentObject {
  metadata: ObjectMeta;
  spec: { clusterName: string; replicas?: number };
  status?: {
    replicas?: number;
    readyReplicas?: number;
    availableReplicas?: number;
    upToDateReplicas?: number;
    conditions?: Condition[];
  };
}

export interface MachineObject {
  metadata: ObjectMeta;
  spec: {
    clusterName: string;
    version?: string;
    infrastructureRef?: { apiGroup?: string; kind: string; name: string };
  };
  status?: {
    phase?: string;
    nodeRef?: { name: string };
    conditions?: Condition[];
  };
}

export interface SizeVariableSchema {
  type?: string;
  minimum?: number;
  maximum?: number;
  default?: unknown;
  enum?: unknown[];
  properties?: Record<string, SizeVariableSchema>;
}

export interface ClusterClassObject {
  metadata: ObjectMeta;
  spec: {
    workers?: { machineDeployments?: { class: string }[] };
    variables?: {
      name: string;
      required?: boolean;
      schema: { openAPIV3Schema: SizeVariableSchema };
    }[];
  };
}
