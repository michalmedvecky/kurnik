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

import { ApiProxy } from '@kinvolk/headlamp-plugin/lib';
import { useEffect, useState } from 'react';
import { apiErrorMessage } from './lib/reasons';
import { ResourceRule, rulesReviewRequest, Viewer, viewerFromRules } from './lib/whoami';

export async function fetchViewer(): Promise<Viewer> {
  const res = await ApiProxy.request('/apis/authorization.k8s.io/v1/selfsubjectrulesreviews', {
    method: 'POST',
    body: JSON.stringify(rulesReviewRequest('default')),
    headers: { 'Content-Type': 'application/json' },
  });
  const rules: ResourceRule[] = res?.status?.resourceRules ?? [];
  return viewerFromRules(rules);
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
    fetchViewer()
      .then(viewer => live && setState({ viewer, error: null }))
      .catch(err => live && setState({ viewer: null, error: apiErrorMessage(err) }));
    return () => {
      live = false;
    };
  }, []);
  return state;
}
