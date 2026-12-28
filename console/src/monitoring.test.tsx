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
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { useAlerts } from './api';

vi.mock('@kinvolk/headlamp-plugin/lib', () => ({ ApiProxy: { request: vi.fn() }, Utils: {} }));
const request = vi.mocked(ApiProxy.request);
const alerts = (...names: string[]) => ({
  status: 'success',
  data: { alerts: names.map(alertname => ({ state: 'firing', labels: { alertname } })) },
});
const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.useRealTimers();
  request.mockReset();
});

it('reads again after an answer and after a failure, and keeps what it had', async () => {
  request.mockResolvedValueOnce(alerts('A'));
  request.mockRejectedValueOnce(Object.assign(new Error('Busy - try later'), { status: 503 }));
  request.mockResolvedValue(alerts());
  const { result, unmount } = renderHook(() => useAlerts('a'));
  expect(result.current).toEqual({ value: null, error: null, off: false });
  await pass(0);
  expect(result.current.value?.map(a => a.name)).toEqual(['A']);
  await pass(30_000);
  expect(result.current.value?.map(a => a.name)).toEqual(['A']);
  expect(result.current.error).toBe('try later');
  await pass(30_000);
  expect(result.current).toEqual({ value: [], error: null, off: false });
  unmount();
  await pass(120_000);
  expect(request).toHaveBeenCalledTimes(3);
});

it('takes 404 for monitoring that is off, and another answer for an error', async () => {
  request.mockRejectedValueOnce(Object.assign(new Error('Not Found'), { status: 404 }));
  request.mockResolvedValue('<html>');
  const { result } = renderHook(() => useAlerts('a'));
  await pass(0);
  expect(result.current).toEqual({ value: null, error: null, off: true });
  await pass(30_000);
  expect(result.current).toEqual({ value: null, error: 'unexpected answer', off: false });
});

it('forgets the alerts of another tenant', async () => {
  request.mockResolvedValueOnce(alerts('A'));
  request.mockReturnValue(new Promise(() => {}));
  const { result, rerender } = renderHook(({ tenant }) => useAlerts(tenant), {
    initialProps: { tenant: 'a' },
  });
  await pass(0);
  expect(result.current.value).toHaveLength(1);
  rerender({ tenant: 'b' });
  expect(result.current.value).toBeNull();
  expect(request).toHaveBeenLastCalledWith(expect.stringContaining('/tenants/b/'));
});
