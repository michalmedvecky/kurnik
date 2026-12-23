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
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { agreeToLoseVolumes, deleteCluster, losesVolumes } from '../api';
import { DeleteClusterDialog } from './DeleteCluster';

vi.mock('@kinvolk/headlamp-plugin/lib', () => {
  const t = (key: string, values: Record<string, string> = {}) =>
    key.replace(/{{(\w+)}}/g, (_, name) => values[name]);
  return { useTranslation: () => ({ t }) };
});
vi.mock('@kinvolk/headlamp-plugin/lib/CommonComponents', () => ({}));
vi.mock('../api', () => ({
  agreeToLoseVolumes: vi.fn(),
  deleteCluster: vi.fn(),
  losesVolumes: vi.fn(),
}));

const ok = { warnings: [], error: null };
const gone = { warnings: [], error: 'timeout', status: 504, unreachable: true };
const failed = { warnings: [], error: 'etcdserver: request timed out', status: 500 };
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
  beforeEach(() => {
    vi.mocked(losesVolumes).mockResolvedValue(false);
  });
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

  /** Agrees to the loss of vm-1-a and presses the button. */
  async function agreeAndDelete() {
    const dialog = open();
    await screen.findByText(/vm-1-a/);
    dialog.type();
    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(dialog.button());
    return dialog;
  }

  it('says that the volumes are not protected when the agreement stays', async () => {
    vi.mocked(deleteCluster).mockImplementation(async (_n, _c, dryRun) =>
      dryRun ? keeps('vm-1-a') : gone
    );
    vi.mocked(agreeToLoseVolumes).mockImplementation(async (_n, _c, agree) => (agree ? ok : gone));
    const { button } = await agreeAndDelete();
    await screen.findByText(/may have started/);
    expect(done()).toEqual(['agree', 'delete', 'take back', 'take back']);
    screen.getByText(/are not protected/);
    screen.getByText(/Could not protect the volumes again: timeout/);
    expect(button().disabled).toBe(true);
  });

  it('takes back an agreement that may have been written', async () => {
    vi.mocked(deleteCluster).mockResolvedValue(keeps('vm-1-a'));
    vi.mocked(agreeToLoseVolumes).mockImplementation(async (_n, _c, agree) =>
      agree ? failed : ok
    );
    await agreeAndDelete();
    await screen.findByText(/was not deleted/);
    expect(done()).toEqual(['agree', 'take back']);
  });

  it('does not agree when nothing is left to lose', async () => {
    vi.mocked(deleteCluster).mockResolvedValueOnce(keeps('vm-1-a')).mockResolvedValue(ok);
    const { onClose } = await agreeAndDelete();
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(done()).toEqual(['delete']);
  });

  it('asks when only the real deletion is refused', async () => {
    vi.mocked(deleteCluster).mockImplementation(async (_n, _c, dryRun) =>
      dryRun ? gone : keeps('vm-1-a')
    );
    const { button, type } = open();
    await screen.findByText(/Could not ask/);
    type();
    fireEvent.click(button());
    await screen.findByText(/vm-1-a/);
    screen.getByRole('checkbox');
    expect(button().disabled).toBe(true);
    expect(done()).toEqual(['delete']);
  });

  it('warns of a cluster that is already marked, and protects it again', async () => {
    vi.mocked(deleteCluster).mockResolvedValueOnce(ok).mockResolvedValue(keeps('vm-1-a'));
    vi.mocked(losesVolumes).mockResolvedValue(true);
    vi.mocked(agreeToLoseVolumes).mockResolvedValue(ok);
    const { button, type } = open();
    await screen.findByText(/are not protected/);
    type();
    expect(button().disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Protect them again' }));
    await screen.findByText(/vm-1-a/);
    expect(button().disabled).toBe(true);
    expect(done()).toEqual(['take back']);
  });

  it('warns when it cannot find out whether the volumes are protected', async () => {
    vi.mocked(deleteCluster).mockResolvedValue(gone);
    vi.mocked(losesVolumes).mockResolvedValue(null);
    const { button, type } = open();
    await screen.findByText(/Could not find out/);
    type();
    expect(button().disabled).toBe(true);
    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(button());
    await screen.findByText(/may have started/);
    expect(done()).toEqual(['delete']);
  });

  it('asks again when the cluster was marked since', async () => {
    vi.mocked(deleteCluster).mockResolvedValueOnce(keeps('vm-1-a')).mockResolvedValue(ok);
    vi.mocked(losesVolumes).mockResolvedValue(true);
    const { button } = await agreeAndDelete();
    await screen.findByText(/are not protected/);
    expect(button().disabled).toBe(true);
    expect(done()).toEqual([]);
  });

  it('names the volumes when the take-back worked but its answer was lost', async () => {
    vi.mocked(deleteCluster).mockImplementation(async (_n, _c, dryRun) =>
      dryRun ? keeps('vm-1-a') : gone
    );
    vi.mocked(agreeToLoseVolumes).mockImplementation(async (_n, _c, agree) => (agree ? ok : gone));
    const { button } = await agreeAndDelete();
    await screen.findByText(/Could not protect the volumes again/);
    fireEvent.click(screen.getByRole('checkbox'));
    fireEvent.click(button());
    await screen.findByText(/vm-1-a/);
    expect(screen.queryByText(/Could not protect the volumes again/)).toBeNull();
    expect(button().disabled).toBe(true);
  });
});
