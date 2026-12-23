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

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { agreeToLoseVolumes, deleteCluster } from '../api';
import { DeleteClusterDialog } from './DeleteCluster';

vi.mock('@kinvolk/headlamp-plugin/lib', () => {
  const t = (key: string, values: Record<string, string> = {}) =>
    key.replace(/{{(\w+)}}/g, (_, name) => values[name]);
  return { useTranslation: () => ({ t }) };
});
vi.mock('@kinvolk/headlamp-plugin/lib/CommonComponents', () => ({}));
vi.mock('../api', () => ({ agreeToLoseVolumes: vi.fn(), deleteCluster: vi.fn() }));

const ok = { warnings: [], error: null };
const keeps = (disk: string) => ({
  warnings: [],
  error: `[RetainedVolumes] Deleting deletes them too: ${disk}. Copy the data you need. Then agree to the loss and delete the cluster: kubectl annotate`,
});

function open() {
  const onClose = vi.fn();
  render(<DeleteClusterDialog namespace="tenant-a" name="web" open onClose={onClose} />);
  const button = () => screen.getByRole('button', { name: 'Delete cluster' }) as HTMLButtonElement;
  const type = () => fireEvent.change(screen.getByRole('textbox'), { target: { value: 'web' } });
  return { onClose, button, type };
}

/** What was done for real, in order. */
function done(): string[] {
  const calls = [
    ...vi
      .mocked(deleteCluster)
      .mock.calls.map((c, i) => [
        vi.mocked(deleteCluster).mock.invocationCallOrder[i],
        c[2] ? '' : 'delete',
      ]),
    ...vi
      .mocked(agreeToLoseVolumes)
      .mock.calls.map((c, i) => [
        vi.mocked(agreeToLoseVolumes).mock.invocationCallOrder[i],
        c[2] ? 'agree' : 'take back',
      ]),
  ] as [number, string][];
  return calls
    .sort((a, b) => a[0] - b[0])
    .map(c => c[1])
    .filter(Boolean);
}

describe('DeleteClusterDialog', () => {
  afterEach(() => {
    cleanup();
    vi.resetAllMocks();
  });

  it('deletes a cluster with nothing to keep once its name is typed', async () => {
    vi.mocked(deleteCluster).mockResolvedValue(ok);
    const { onClose, button, type } = open();
    await waitFor(() => expect(deleteCluster).toHaveBeenCalled());
    expect(button().disabled).toBe(true);
    type();
    await waitFor(() => expect(button().disabled).toBe(false));
    fireEvent.click(button());
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(done()).toEqual(['delete']);
  });

  it('wants agreement to lose volumes, and gives it before it deletes', async () => {
    vi.mocked(deleteCluster).mockImplementation(async (_n, _c, dryRun) =>
      dryRun ? keeps('vm-1-a') : ok
    );
    vi.mocked(agreeToLoseVolumes).mockResolvedValue(ok);
    const { onClose, button, type } = open();
    await screen.findByText(/vm-1-a/);
    type();
    expect(button().disabled).toBe(true);
    fireEvent.click(screen.getByRole('checkbox'));
    expect(button().disabled).toBe(false);
    fireEvent.click(button());
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(done()).toEqual(['agree', 'delete']);
  });

  it('asks again when other volumes would be lost by now', async () => {
    vi.mocked(deleteCluster)
      .mockResolvedValueOnce(keeps('vm-1-a'))
      .mockResolvedValue(keeps('vm-1-b'));
    const { button, type } = open();
    await screen.findByText(/vm-1-a/);
    type();
    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(button());
    await screen.findByText(/vm-1-b/);
    expect(button().disabled).toBe(true);
    expect(done()).toEqual([]);
  });

  it('takes the agreement back when the cluster is not deleted', async () => {
    vi.mocked(deleteCluster).mockImplementation(async (_n, _c, dryRun) =>
      dryRun ? keeps('vm-1-a') : { warnings: [], error: 'no', status: 500 }
    );
    vi.mocked(agreeToLoseVolumes).mockResolvedValue(ok);
    const { onClose, button, type } = open();
    await screen.findByText(/vm-1-a/);
    type();
    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(button());
    await screen.findByText(/was not deleted/);
    expect(done()).toEqual(['agree', 'delete', 'take back']);
    expect(onClose).not.toHaveBeenCalled();
  });
});
