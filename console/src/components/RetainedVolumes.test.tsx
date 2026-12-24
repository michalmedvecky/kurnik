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
import { deleteRetainedVolume, setVolumeCluster } from '../api';
import { ClusterObject, RetainedVolumeObject } from '../resources/types';
import { DeleteVolumeDialog, GiveVolumeDialog, RetainedVolumesSection } from './RetainedVolumes';

vi.mock('@kinvolk/headlamp-plugin/lib', () => {
  const t = (key: string, values: Record<string, string> = {}) =>
    key.replace(/{{(\w+)}}/g, (_, name) => values[name]);
  return { useTranslation: () => ({ t }) };
});
vi.mock('@kinvolk/headlamp-plugin/lib/CommonComponents', () => ({
  SectionBox: ({ title, children }: any) => (
    <section>
      <h2>{title}</h2>
      {children}
    </section>
  ),
  SimpleTable: ({ columns, data }: any) => (
    <table>
      <tbody>
        {data.map((d: any) => (
          <tr key={d.metadata.name}>
            {columns.map((c: any) => (
              <td key={c.label}>{c.getter(d)}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  ),
}));
vi.mock('../api', () => ({ deleteRetainedVolume: vi.fn(), setVolumeCluster: vi.fn() }));

const ok = { warnings: [], error: null };
const clusters = ['web', 'shop'].map(name => ({ metadata: { name }, spec: {} } as ClusterObject));
const volume = (resourceVersion: string, has = ''): RetainedVolumeObject => ({
  metadata: { name: 'vm-1-a', namespace: 'tenant-a', uid: 'u', resourceVersion },
  spec: { clusterName: has },
  status: {
    fromClusterName: 'old',
    claimNamespace: 'db',
    claimName: 'data',
    sizeGiB: 5,
    clusterName: has,
  },
});
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const enabled = (name: string) =>
  !(screen.getByRole('button', { name }) as HTMLButtonElement).disabled;
const type = (value: string) =>
  fireEvent.change(screen.getByRole('textbox'), { target: { value } });

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

describe('RetainedVolumesSection', () => {
  it('is not there without volumes, but says when they cannot be read', () => {
    const { container, rerender } = render(<RetainedVolumesSection volumes={[]} clusters={[]} />);
    expect(container.textContent).toBe('');
    rerender(<RetainedVolumesSection volumes={null} clusters={[]} error="no" />);
    screen.getByText('no');
  });

  it('offers to take back only what is to be in a cluster', () => {
    const { rerender } = render(
      <RetainedVolumesSection volumes={[volume('1')]} clusters={clusters} />
    );
    screen.getByText('db/data');
    expect(screen.queryByRole('button', { name: /Take back/ })).toBeNull();
    rerender(<RetainedVolumesSection volumes={[volume('1', 'web')]} clusters={clusters} />);
    screen.getByText('In cluster web');
    press('Take back: vm-1-a');
    screen.getByText('Take volume vm-1-a back');
  });
});

describe('GiveVolumeDialog', () => {
  it('says nothing of clusters that it does not know', () => {
    render(
      <GiveVolumeDialog volume={volume('1')} clusters={null} takeBack={false} onClose={vi.fn()} />
    );
    screen.getByText('The clusters are not known yet.');
  });

  it('offers nothing for a volume that is being deleted', () => {
    const v = volume('1', 'web');
    v.metadata.deletionTimestamp = '2026-12-24T00:00:00Z';
    render(<GiveVolumeDialog volume={v} clusters={clusters} takeBack onClose={vi.fn()} />);
    screen.getByText(/is being deleted/);
    expect(screen.queryByText(/stay/)).toBeNull();
    expect(setVolumeCluster).not.toHaveBeenCalled();
  });

  it('gives the volume to the cluster picked, after a dry run', async () => {
    vi.mocked(setVolumeCluster).mockResolvedValue(ok);
    const onClose = vi.fn();
    render(
      <GiveVolumeDialog
        volume={volume('1', 'web')}
        clusters={clusters}
        takeBack={false}
        onClose={onClose}
      />
    );
    screen.getByText(/Cluster web loses the volume/);
    expect(enabled('Give the volume')).toBe(false);
    fireEvent.mouseDown(screen.getByRole('combobox'));
    expect(screen.getAllByRole('option').map(o => o.textContent)).toEqual(['shop']);
    fireEvent.click(screen.getByRole('option', { name: 'shop' }));
    await waitFor(() => expect(enabled('Give the volume')).toBe(true));
    press('Give the volume');
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(vi.mocked(setVolumeCluster).mock.calls).toEqual([
      ['tenant-a', 'vm-1-a', 'shop', '1', true],
      ['tenant-a', 'vm-1-a', 'shop', '1', false],
    ]);
  });

  it('takes it back', async () => {
    vi.mocked(setVolumeCluster).mockResolvedValue(ok);
    const onClose = vi.fn();
    render(
      <GiveVolumeDialog
        volume={volume('1', 'web')}
        clusters={clusters}
        takeBack
        onClose={onClose}
      />
    );
    await waitFor(() => expect(enabled('Take the volume back')).toBe(true));
    press('Take the volume back');
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(vi.mocked(setVolumeCluster).mock.calls[1]).toEqual([
      'tenant-a',
      'vm-1-a',
      '',
      '1',
      false,
    ]);
  });
});

describe('DeleteVolumeDialog', () => {
  it('deletes the volume as the user saw it, and asks again when it changed', async () => {
    vi.mocked(deleteRetainedVolume)
      .mockResolvedValueOnce({ warnings: [], error: 'changed', status: 409 })
      .mockResolvedValue(ok);
    const onClose = vi.fn();
    const { rerender } = render(<DeleteVolumeDialog volume={volume('1')} onClose={onClose} />);
    type('vm-1');
    expect(enabled('Delete volume')).toBe(false);
    type('vm-1-a');
    rerender(<DeleteVolumeDialog volume={volume('2', 'web')} onClose={onClose} />);
    press('Delete volume');
    await screen.findByText(/was not deleted: changed/);
    screen.getByText(/Cluster web loses the volume/);
    expect(enabled('Delete volume')).toBe(false);
    type('vm-1-a');
    press('Delete volume');
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(vi.mocked(deleteRetainedVolume).mock.calls.map(c => c[2].resourceVersion)).toEqual([
      '1',
      '2',
    ]);
  });

  it('says so when no answer came', async () => {
    vi.mocked(deleteRetainedVolume).mockResolvedValue({
      warnings: [],
      error: 'timeout',
      status: 504,
      unreachable: true,
    });
    const onClose = vi.fn();
    render(<DeleteVolumeDialog volume={volume('1')} onClose={onClose} />);
    type('vm-1-a');
    press('Delete volume');
    await screen.findByText(/may have started. timeout/);
    expect(onClose).not.toHaveBeenCalled();
  });

  it('is done when the volume is gone already', async () => {
    vi.mocked(deleteRetainedVolume).mockResolvedValue({ warnings: [], error: 'x', status: 404 });
    const onClose = vi.fn();
    render(<DeleteVolumeDialog volume={volume('1')} onClose={onClose} />);
    type('vm-1-a');
    press('Delete volume');
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  it('says so when the volume is being deleted by now', () => {
    const { rerender } = render(<DeleteVolumeDialog volume={volume('1')} onClose={vi.fn()} />);
    type('vm-1-a');
    const v = volume('2');
    v.metadata.deletionTimestamp = '2026-12-24T00:00:00Z';
    rerender(<DeleteVolumeDialog volume={v} onClose={vi.fn()} />);
    screen.getByText(/is being deleted/);
    expect(screen.queryByRole('button', { name: 'Delete volume' })).toBeNull();
  });
});
