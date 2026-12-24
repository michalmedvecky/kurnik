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

import { ApiProxy } from '@kinvolk/headlamp-plugin/lib';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { deleteRetainedVolume, setVolumeCluster } from './api';

vi.mock('@kinvolk/headlamp-plugin/lib', () => ({ ApiProxy: { request: vi.fn() }, Utils: {} }));

const path = '/apis/kurnik.run/v1alpha1/namespaces/tenant-a/retainedvolumes/vm-1-a';

/** The path, method and body of the only request. */
function sent() {
  const [[url, request]] = vi.mocked(ApiProxy.request).mock.calls as any;
  return [url, request.method, JSON.parse(request.body)];
}

describe('retained volumes', () => {
  afterEach(() => vi.resetAllMocks());

  it('are deleted only as the user saw them', async () => {
    vi.mocked(ApiProxy.request).mockRejectedValue(
      Object.assign(new Error('Conflict - it has changed'), { status: 409 })
    );
    const answer = await deleteRetainedVolume('tenant-a', 'vm-1-a', {
      uid: 'u',
      resourceVersion: '7',
    });
    expect(answer).toMatchObject({ error: 'it has changed', status: 409, unreachable: false });
    const [url, method, body] = sent();
    expect([url, method]).toEqual([path, 'DELETE']);
    expect(body.preconditions).toEqual({ uid: 'u', resourceVersion: '7' });
  });

  it('are given to a cluster only as the user saw them', async () => {
    vi.mocked(ApiProxy.request).mockResolvedValue(new Response());
    await setVolumeCluster('tenant-a', 'vm-1-a', '', '7', true);
    expect(sent()).toEqual([
      path + '?dryRun=All',
      'PATCH',
      { metadata: { resourceVersion: '7' }, spec: { clusterName: null } },
    ]);
  });
});
