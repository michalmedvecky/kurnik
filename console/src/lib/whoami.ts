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
// kurnik:tenant-reader:<tenant> with resourceNames [<tenant>] (console
// contract, C4). A SelfSubjectRulesReview returns the rules of cluster
// roles bound to the user in any namespace, so the names of the tenants
// they own are in those rules. A platform administrator has a rule on
// tenants without resourceNames.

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
}

const matches = (list: string[] | undefined, want: string) =>
  !!list && (list.includes(want) || list.includes('*'));

export function viewerFromRules(rules: ResourceRule[]): Viewer {
  let admin = false;
  const tenants = new Set<string>();
  for (const r of rules) {
    if (!matches(r.apiGroups, 'kurnik.run') || !matches(r.resources, 'tenants')) {
      continue;
    }
    const names = r.resourceNames ?? [];
    if (names.length === 0) {
      if (matches(r.verbs, 'list')) {
        admin = true;
      }
      continue;
    }
    if (matches(r.verbs, 'get')) {
      names.forEach(n => tenants.add(n));
    }
  }
  return { admin, tenants: [...tenants].sort() };
}

/** The body of a SelfSubjectRulesReview in a namespace. */
export function rulesReviewRequest(namespace: string) {
  return {
    apiVersion: 'authorization.k8s.io/v1',
    kind: 'SelfSubjectRulesReview',
    spec: { namespace },
  };
}
