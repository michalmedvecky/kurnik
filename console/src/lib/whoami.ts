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

// Which view a user gets, from their own permissions and nothing else.
//
// A tenant owner cannot list Tenants: the operator gives them a ClusterRole
// kurnik:tenant-reader:<tenant> with resourceNames [<tenant>] and a
// ClusterRoleBinding to it (console contract, C4). A SelfSubjectRulesReview
// returns the rules of the user's ClusterRoleBindings (and of their
// RoleBindings in the namespace asked about), so the names of the tenants
// they own are in it. Whether the user is a platform administrator is asked
// directly, with a SelfSubjectAccessReview for listing tenants: a rule seen
// in one namespace's review does not say that.

export interface ResourceRule {
  verbs: string[];
  apiGroups?: string[];
  resources?: string[];
  resourceNames?: string[];
}

export interface Viewer {
  /** Can list every Tenant: gets the administrator screens. */
  admin: boolean;
  /** Tenants the user may read by name, sorted. */
  tenants: string[];
  /**
   * The API server said the rules it returned may be incomplete (for
   * example with a webhook authoriser): an empty list of tenants is then
   * not proof that the user owns none.
   */
  incomplete: boolean;
}

const matches = (list: string[] | undefined, want: string) =>
  !!list && (list.includes(want) || list.includes('*'));

/** The tenants the rules let the user get by name, sorted. */
export function ownedTenants(rules: ResourceRule[]): string[] {
  const tenants = new Set<string>();
  for (const r of rules) {
    if (
      matches(r.apiGroups, 'kurnik.run') &&
      matches(r.resources, 'tenants') &&
      matches(r.verbs, 'get')
    ) {
      (r.resourceNames ?? []).forEach(n => tenants.add(n));
    }
  }
  return [...tenants].sort();
}

/** The body of a SelfSubjectRulesReview in a namespace. */
export function rulesReviewRequest(namespace: string) {
  return {
    apiVersion: 'authorization.k8s.io/v1',
    kind: 'SelfSubjectRulesReview',
    spec: { namespace },
  };
}

/** The body of a SelfSubjectAccessReview: may the user list every Tenant? */
export function adminReviewRequest() {
  return {
    apiVersion: 'authorization.k8s.io/v1',
    kind: 'SelfSubjectAccessReview',
    spec: { resourceAttributes: { group: 'kurnik.run', resource: 'tenants', verb: 'list' } },
  };
}

/**
 * What the cluster overview route ("/") shows. A tenant owner cannot read
 * anything Headlamp's overview shows (nodes, events of every namespace), so
 * it greets them with permission errors: owners go to the console instead.
 * Administrators and people who own no tenant (Headlamp may point at a
 * cluster without kurnik) keep Headlamp's overview. So does a failed lookup,
 * on purpose: it must never lock an administrator out of the overview. A
 * view of several clusters at once is Headlamp's and is left alone.
 */
export type Landing = 'wait' | 'console' | 'overview';

export function clusterLanding(
  viewer: Viewer | null,
  failed: boolean,
  severalClusters: boolean
): Landing {
  if (severalClusters || failed) {
    return 'overview';
  }
  if (!viewer) {
    return 'wait';
  }
  return !viewer.admin && viewer.tenants.length > 0 ? 'console' : 'overview';
}
