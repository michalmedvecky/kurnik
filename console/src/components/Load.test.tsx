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

import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loadPath, loadPoints, loadSummary, volumesPath, volumeUses } from '../lib/load';
import { LoadView } from './Load';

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
          <tr key={d.claim}>
            {columns.map((c: any) => (
              <td key={c.label}>{c.getter(d)}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  ),
}));
vi.mock('../api', () => ({ useLoad: vi.fn(), useVolumes: vi.fn() }));
// jsdom has no layout, so recharts would draw nothing and warn.
vi.mock('recharts', () => {
  const none = () => null;
  return {
    ResponsiveContainer: () => <div data-testid="chart" />,
    Area: none,
    AreaChart: none,
    CartesianGrid: none,
    Tooltip: none,
    XAxis: none,
    YAxis: none,
  };
});
afterEach(cleanup);

const range = (...values: [number, string][]) => ({
  status: 'success',
  data: { resultType: 'matrix', result: [{ metric: {}, values }] },
});
const none = { status: 'success', data: { result: [] } };
const is = <V,>(value: V | null, error: string | null = null) => ({ value, error, off: false });

describe('loadPoints', () => {
  it('leaves a gap where steps are missing, and leaves out what is no number', () => {
    expect(
      loadPoints(range([300, '0.1'], [600, 'NaN'], [900, '0.3'], [1200, '1.2'], [1500, '-0.1']))
    ).toEqual([
      { time: 300_000, used: 0.1 },
      { time: 600_000, used: null },
      { time: 900_000, used: 0.3 },
      { time: 1_200_000, used: 1 },
      { time: 1_500_000, used: 0 },
    ]);
  });
  it('tells no metrics from no answer', () => {
    expect(loadPoints(none)).toEqual([]);
    expect(loadPoints({ status: 'error' })).toBeNull();
    expect(loadSummary([], 0)).toBeNull();
    expect(volumeUses('<html>')).toBeNull();
  });
});

it('asks for whole steps of the last day of one cluster', () => {
  const url = new URL(loadPath('a', 'web', undefined, 'cpu', 86_400_000 * 2 + 299_999), 'http://x');
  expect(url.pathname).toMatch(/tenants\/a\/prometheus\/api\/v1\/query_range$/);
  expect(url.searchParams.get('start')).toBe('86400');
  expect(url.searchParams.get('end')).toBe('172800');
  expect(url.searchParams.get('query')).toContain('cluster="web"');
  expect(decodeURIComponent(volumesPath('a', 'web'))).toContain('cluster="web"');
});

it('does not ask for the time before the cluster was created', () => {
  const start = (created: string) =>
    new URL(loadPath('a', 'web', created, 'memory', 86_400_000 * 2), 'http://x').searchParams.get(
      'start'
    );
  expect(start('1970-01-02T12:01:00Z')).toBe(String(86400 + 12 * 3600 + 300));
  expect(start('1970-01-01T01:00:00Z')).toBe('86400');
  expect(start('1970-01-03T00:00:30Z')).toBe('172800');
});

describe('LoadView', () => {
  const day = (end: number) =>
    loadPoints(range([end - 600, '0.5'], [end - 300, '0.92'], [end, '0.31']))!;
  const points = day(Date.now() / 1000 - 400);
  it('says the latest and the highest load, and lists the fullest volumes first', () => {
    const volumes = volumeUses({
      status: 'success',
      data: {
        result: [
          { metric: { namespace: 'web', persistentvolumeclaim: 'uploads' }, value: [0, '0.41'] },
          { metric: { namespace: 'db', persistentvolumeclaim: 'data' }, value: [0, '0.934'] },
          { metric: { namespace: 'db', persistentvolumeclaim: 'odd' }, value: [0, 'NaN'] },
        ],
      },
    });
    render(<LoadView cpu={is(points)} memory={is(points)} volumes={is(volumes)} />);
    expect(screen.getAllByText('Latest 31%, highest 92% in 24 hours')).toHaveLength(2);
    expect(screen.getAllByRole('row').map(r => r.textContent)).toEqual([
      'datadb93%',
      'uploadsweb41%',
    ]);
  });
  it('draws nothing without metrics, and says why', () => {
    render(<LoadView cpu={is(loadPoints(none))} memory={is(null, 'timeout')} volumes={is([])} />);
    screen.getByText('No metrics yet.');
    screen.getByText('Could not read it: timeout');
    expect(screen.queryByTestId('chart')).toBeNull();
  });
  it('does not take an old load for the load of now', () => {
    const old = day(Date.now() / 1000 - 3600);
    render(<LoadView cpu={is(old)} memory={is(old)} volumes={is([])} />);
    expect(screen.getAllByText(/^No metrics since .+ highest 92% in 24 hours$/)).toHaveLength(2);
    expect(screen.queryByText(/Latest/)).toBeNull();
  });
  it('does not blame the cluster when a read fails', () => {
    const old = day(Date.now() / 1000 - 3600);
    const volumes = [{ namespace: 'db', claim: 'data', used: 0.5 }];
    render(
      <LoadView cpu={is(points, 'busy')} memory={is(old, 'busy')} volumes={is(volumes, 'busy')} />
    );
    expect(screen.getAllByText(/^31% at .+; could not read it since: busy$/)).toHaveLength(2);
    screen.getByText('Could not read how full the volumes are now: busy');
    expect(screen.getAllByRole('row')).toHaveLength(1);
  });
  it('leaves the section out when monitoring is off', () => {
    const off = { value: null, error: null, off: true };
    render(<LoadView cpu={off} memory={off} volumes={off} />);
    expect(screen.queryByText('Load')).toBeNull();
  });
});
