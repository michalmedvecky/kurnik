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

// Headlamp classes for the objects of the console contract. The console
// reads them through the user's own token; nothing here adds a privilege.

import { KubeObject, KubeObjectInterface } from '@kinvolk/headlamp-plugin/lib/k8s/cluster';
import {
  AlertReceiverObject,
  ClusterClassObject,
  ClusterObject,
  EtcdSnapshotObject,
  MachineDeploymentObject,
  MachineObject,
  ProxmoxEnvironmentObject,
  RetainedVolumeObject,
  TenantObject,
} from './types';

type Kube<T> = KubeObjectInterface & Omit<T, 'metadata' | 'kind' | 'apiVersion'>;

export class Tenant extends KubeObject<Kube<TenantObject>> {
  static kind = 'Tenant';
  static apiName = 'tenants';
  static apiVersion = 'kurnik.run/v1alpha1';
  static isNamespaced = false;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class ProxmoxEnvironment extends KubeObject<Kube<ProxmoxEnvironmentObject>> {
  static kind = 'ProxmoxEnvironment';
  static apiName = 'proxmoxenvironments';
  static apiVersion = 'kurnik.run/v1alpha1';
  static isNamespaced = false;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class CapiCluster extends KubeObject<Kube<ClusterObject>> {
  static kind = 'Cluster';
  static apiName = 'clusters';
  static apiVersion = 'cluster.x-k8s.io/v1beta2';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class MachineDeployment extends KubeObject<Kube<MachineDeploymentObject>> {
  static kind = 'MachineDeployment';
  static apiName = 'machinedeployments';
  static apiVersion = 'cluster.x-k8s.io/v1beta2';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class Machine extends KubeObject<Kube<MachineObject>> {
  static kind = 'Machine';
  static apiName = 'machines';
  static apiVersion = 'cluster.x-k8s.io/v1beta2';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class ClusterClass extends KubeObject<Kube<ClusterClassObject>> {
  static kind = 'ClusterClass';
  static apiName = 'clusterclasses';
  static apiVersion = 'cluster.x-k8s.io/v1beta2';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
}

export class AlertReceiver extends KubeObject<Kube<AlertReceiverObject>> {
  static kind = 'AlertReceiver';
  static apiName = 'alertreceivers';
  static apiVersion = 'kurnik.run/v1alpha1';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

export class EtcdSnapshot extends KubeObject<Kube<EtcdSnapshotObject>> {
  static kind = 'EtcdSnapshot';
  static apiName = 'etcdsnapshots';
  static apiVersion = 'kurnik.run/v1alpha1';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
}

export class RetainedVolume extends KubeObject<Kube<RetainedVolumeObject>> {
  static kind = 'RetainedVolume';
  static apiName = 'retainedvolumes';
  static apiVersion = 'kurnik.run/v1alpha1';
  static isNamespaced = true;

  get spec() {
    return this.jsonData.spec;
  }
  get status() {
    return this.jsonData.status;
  }
}

/** The label Cluster API sets on a cluster's machines and pools. */
export const labelClusterName = 'cluster.x-k8s.io/cluster-name';
