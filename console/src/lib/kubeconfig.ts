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

// A kubeconfig for a workload cluster, built from its ConfigMap
// <cluster>-access (console contract, C7) as docs/poc-quickstart.md builds
// it by hand: the API address, the CA certificate, and sign-in through the
// cluster's OIDC provider with the kubelogin plugin. It holds no secret.

export interface AccessData {
  server?: string;
  'ca.crt'?: string;
  oidcIssuerURL?: string;
  oidcClientID?: string;
}

/** True when the ConfigMap has everything a kubeconfig needs. */
export function canBuildKubeconfig(d: AccessData | undefined | null): boolean {
  return !!d?.server && !!d['ca.crt'] && !!d.oidcIssuerURL && !!d.oidcClientID;
}

function base64(s: string): string | null {
  // The CA certificate is PEM, so ASCII; anything else is not a certificate.
  try {
    return btoa(s);
  } catch {
    return null;
  }
}

const q = (s: string) => JSON.stringify(s);

/** The kubeconfig as YAML, or null when the ConfigMap lacks a field. */
export function buildKubeconfig(cluster: string, d: AccessData): string | null {
  if (!canBuildKubeconfig(d)) {
    return null;
  }
  const ca = base64(d['ca.crt']!);
  if (ca === null) {
    return null;
  }
  const user = `${cluster}-oidc`;
  return [
    'apiVersion: v1',
    'kind: Config',
    'clusters:',
    `- name: ${q(cluster)}`,
    '  cluster:',
    `    server: ${q(d.server!)}`,
    `    certificate-authority-data: ${ca}`,
    'users:',
    `- name: ${q(user)}`,
    '  user:',
    '    exec:',
    '      apiVersion: client.authentication.k8s.io/v1',
    '      command: kubectl',
    '      interactiveMode: IfAvailable',
    '      args:',
    '      - oidc-login',
    '      - get-token',
    `      - ${q('--oidc-issuer-url=' + d.oidcIssuerURL)}`,
    `      - ${q('--oidc-client-id=' + d.oidcClientID)}`,
    '      - --oidc-extra-scope=email',
    '      - --oidc-extra-scope=groups',
    'contexts:',
    `- name: ${q(cluster)}`,
    '  context:',
    `    cluster: ${q(cluster)}`,
    `    user: ${q(user)}`,
    `current-context: ${q(cluster)}`,
    '',
  ].join('\n');
}

export type AccessProblem =
  /** No ConfigMap yet: the control plane has not been reached. */
  | 'notYet'
  /** The cluster trusts no OIDC provider. */
  | 'noProvider'
  /** A provider without a client ID, or a CA that is not PEM. */
  | 'incomplete'
  | null;

export function accessProblem(d: AccessData | null | undefined): AccessProblem {
  if (!d) {
    return 'notYet';
  }
  if (!d.oidcIssuerURL) {
    return 'noProvider';
  }
  return canBuildKubeconfig(d) && base64(d['ca.crt']!) !== null ? null : 'incomplete';
}

/**
 * True when the cluster's OIDC provider is the one the platform set. The
 * operator marks that with kurnik.run/oidc: platform, an annotation owners
 * cannot write; the webhook removes it when an owner sets their own
 * provider (console contract, C7).
 */
export function providerFromPlatform(annotations: Record<string, string> | undefined): boolean {
  return annotations?.['kurnik.run/oidc'] === 'platform';
}
