#!/usr/bin/env node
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

// Loads the console fixtures into the cluster of the current kubectl
// context: the CRDs (with --crds), the ClusterClasses of this repository,
// then every object of objects.yaml and rbac.yaml. A `status` in a fixture
// is written through the status subresource, as a controller would.
//
//   node fixtures/load.mjs [--crds]

import { execFileSync } from 'node:child_process';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseAllDocuments } from 'yaml';

// The Cluster API release whose CRDs the console is written against.
const capiVersion = 'v1.15.0';
const capiCRDs = ['clusters', 'machinedeployments', 'machines', 'clusterclasses'];

const here = dirname(fileURLToPath(import.meta.url));
const repo = join(here, '..', '..');
const kubectl = process.env.KUBECTL || 'kubectl';

function run(args, input) {
  return execFileSync(kubectl, args, { input, stdio: ['pipe', 'pipe', 'inherit'] }).toString();
}

function docs(file) {
  return parseAllDocuments(readFileSync(file, 'utf8'))
    .map(d => d.toJS())
    .filter(Boolean);
}

function yamlFiles(dir) {
  return readdirSync(dir).flatMap(name => {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      return yamlFiles(p);
    }
    return /\.ya?ml$/.test(name) ? [p] : [];
  });
}

// A snapshot belongs to one Cluster by its UID, which only the API server knows.
const ofPresentCluster = 'UID of the cluster';

function apply(obj) {
  if (obj.kind === 'EtcdSnapshot' && obj.spec.clusterUID === ofPresentCluster) {
    const get = ['get', 'clusters.cluster.x-k8s.io', obj.spec.clusterName];
    obj.spec.clusterUID = run([...get, '-n', obj.metadata.namespace, '-o', 'jsonpath={.metadata.uid}']);
  }
  if (obj.kind === 'ConfigMap' && obj.metadata.name.endsWith('-access')) {
    // The console takes it only from its own Cluster.
    const name = obj.metadata.name.slice(0, -'-access'.length);
    const get = ['get', 'clusters.cluster.x-k8s.io', name, '-n', obj.metadata.namespace];
    const uid = run([...get, '-o', 'jsonpath={.metadata.uid}']);
    obj.metadata.ownerReferences = [{ apiVersion: 'cluster.x-k8s.io/v1beta2', kind: 'Cluster', name, uid }];
  }
  const { status, ...rest } = obj;
  process.stdout.write(run(['apply', '--server-side', '--force-conflicts', '-f', '-'], JSON.stringify(rest)));
  if (status && Object.keys(status).length > 0) {
    const args = ['patch', `${obj.kind}.${obj.apiVersion.split('/')[0]}`, obj.metadata.name];
    if (!obj.apiVersion.includes('/')) {
      args[1] = obj.kind;
    }
    if (obj.metadata.namespace) {
      args.push('-n', obj.metadata.namespace);
    }
    args.push('--subresource=status', '--type=merge', '-p', JSON.stringify({ status }));
    process.stdout.write(run(args));
  }
}

if (process.argv.includes('--crds')) {
  run(['apply', '--server-side', '-f', join(repo, 'config', 'crd', 'bases')]);
  for (const r of capiCRDs) {
    run([
      'apply',
      '--server-side',
      '-f',
      `https://raw.githubusercontent.com/kubernetes-sigs/cluster-api/${capiVersion}/core/config/crd/bases/cluster.x-k8s.io_${r}.yaml`,
    ]);
  }
  run(['wait', '--for=condition=Established', '--timeout=60s', 'crd', '--all']);
}

const objects = docs(join(here, 'objects.yaml'));
// Namespaces first, so the classes have kurnik-system.
objects.filter(o => o.kind === 'Namespace').forEach(apply);
for (const f of yamlFiles(join(repo, 'classes'))) {
  docs(f)
    .filter(o => o.kind === 'ClusterClass')
    .forEach(apply);
}
objects.filter(o => o.kind !== 'Namespace').forEach(apply);
docs(join(here, 'rbac.yaml')).forEach(apply);
