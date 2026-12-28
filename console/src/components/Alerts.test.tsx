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
import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { firingAlerts, hasSeries, metricsPath, tenantOfNamespace } from '../lib/alerts';
import { ClusterObject } from '../resources/types';
import { AlertsView,alertTitle } from './Alerts';

vi.mock('@kinvolk/headlamp-plugin/lib', () => {
  const t = (key: string, values: Record<string, string> = {}) =>
    key.replace(/{{(\w+)}}/g, (_, name) => values[name]);
  return { useTranslation: () => ({ t }) };
});
vi.mock('@kinvolk/headlamp-plugin/lib/CommonComponents', () => ({
  Link: ({ children }: any) => <a href="/">{children}</a>,
  StatusLabel: ({ children }: any) => <span>{children}</span>,
  SectionBox: ({ title, children }: any) => (
    <section>
      <h2>{title}</h2>
      {children}
    </section>
  ),
  SimpleTable: ({ columns, data, emptyMessage }: any) =>
    data === null ? (
      <p>loading</p>
    ) : data.length === 0 ? (
      <p>{emptyMessage}</p>
    ) : (
      <table>
        <tbody>
          {data.map((d: any) => (
            <tr key={d.key}>
              {columns.map((c: any) => (
                <td key={c.label}>{c.getter(d)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    ),
}));
vi.mock('../api', () => ({ useAlerts: vi.fn(), useReporting: vi.fn() }));
afterEach(cleanup);

const alert = (alertname: string, cluster: string, more: object = {}) => ({
  labels: { alertname, severity: 'warning', ...(cluster && { cluster }) },
  annotations: { summary: `about ${cluster || 'the tenant'}` },
  state: 'firing',
  activeAt: '2026-12-28T10:00:00Z',
  ...more,
});
const answer = (...alerts: object[]) => ({ status: 'success', data: { alerts } });
const cluster = (name: string, variables: object[] = []) =>
  ({ metadata: { name }, spec: { topology: { variables } } } as ClusterObject);
const view = (alerts: object[], of?: ClusterObject) =>
  render(
    <AlertsView
      state={{ value: firingAlerts(answer(...alerts)), error: null, off: false }}
      cluster={of}
      namespace="tenant-a"
    />
  );
const rows = () => screen.queryAllByRole('row').map(r => r.textContent);

describe('firingAlerts', () => {
  it('keeps those that fire, the most serious and then the newest first', () => {
    const got = firingAlerts(
      answer(
        alert('Old', 'web'),
        alert('Pending', 'web', { state: 'pending' }),
        alert('New', 'web', { activeAt: '2026-12-28T11:00:00Z' }),
        alert('Bad', 'web', { labels: { alertname: 'Bad', severity: 'critical' } })
      )
    );
    expect(got?.map(a => a.name)).toEqual(['Bad', 'New', 'Old']);
  });
  it('takes no alerts for none, and another answer for no answer', () => {
    expect(firingAlerts({ status: 'success', data: { alerts: null } })).toEqual([]);
    expect(firingAlerts({ status: 'error' })).toBeNull();
    expect(firingAlerts('<html>')).toBeNull();
    expect(firingAlerts(null)).toBeNull();
  });
  it('knows the tenant of a namespace and its path', () => {
    expect(tenantOfNamespace('tenant-tenant-a')).toBe('tenant-a');
    expect(tenantOfNamespace('default')).toBeNull();
    expect(metricsPath('a', 'alerts')).toBe(
      '/apis/monitoring.kurnik.run/v1alpha1/tenants/a/prometheus/api/v1/alerts'
    );
  });
});

describe('AlertsView', () => {
  it('has a title for every default alert of the platform', () => {
    const rules = readFileSync('../internal/monitoring/platform-rules.yaml', 'utf8');
    const names = [...rules.matchAll(/^- alert: (\w+)/gm)].map(m => m[1]);
    expect(names.length).toBeGreaterThan(10);
    expect(names.filter(n => alertTitle(k => k, n) === n)).toEqual([]);
  });
  it('shows a tenant all its alerts', () => {
    view([alert('KurnikNodeNotReady', 'web'), alert('KurnikQuotaNearlyUsed', '')]);
    expect(rows()).toHaveLength(2);
    expect(rows()[0]).toContain('A node is not ready');
    expect(rows().join()).toContain('about the tenant');
  });
  it('shows on a page of a cluster only the alerts of that cluster', () => {
    view(
      [alert('Mine', 'web'), alert('Other', 'web2'), alert('KurnikQuotaNearlyUsed', '')],
      cluster('web')
    );
    expect(rows()).toHaveLength(1);
    expect(rows()[0]).toContain('Mine');
  });
  it('says that there are none only when it knows', () => {
    view([]);
    screen.getByText('No alerts are firing.');
    cleanup();
    render(
      <AlertsView state={{ value: null, error: 'timeout', off: false }} namespace="tenant-a" />
    );
    screen.getByText('Could not read the alerts: timeout');
    expect(screen.queryByText('No alerts are firing.')).toBeNull();
    cleanup();
    render(<AlertsView state={{ value: null, error: null, off: true }} namespace="tenant-a" />);
    screen.getByText(/is off for this tenant/);
    expect(screen.queryByText('No alerts are firing.')).toBeNull();
  });
  it('keeps the alerts it had when a later read fails', () => {
    const alerts = firingAlerts(answer(alert('Mine', 'web')));
    render(<AlertsView state={{ value: alerts, error: 'timeout', off: false }} namespace="tenant-a" />);
    screen.getByText(/may be old: timeout/);
    expect(rows()).toHaveLength(1);
  });
  it('says on a page of a cluster when the platform does not report', () => {
    view([alert('KurnikPlatformMetricsMissing', '')], cluster('web'));
    expect(rows()[0]).toContain('The platform does not report');
  });
  it('says when metrics of a cluster do not arrive', () => {
    const page = (reporting: boolean | null) =>
      render(
        <AlertsView
          state={{ value: [], error: null, off: false }}
          cluster={cluster('web')}
          reporting={reporting}
          namespace="tenant-a"
        />
      );
    page(hasSeries({ status: 'success', data: { result: [] } }));
    screen.getByText(/No metrics of this cluster arrive/);
    for (const known of [hasSeries({ status: 'success', data: { result: [{}] } }), null]) {
      cleanup();
      page(known);
      expect(screen.queryByText(/No metrics of this cluster arrive/)).toBeNull();
    }
  });
  it('says when a cluster sends no metrics', () => {
    view([], cluster('web', [{ name: 'managedMonitoring', value: false }]));
    screen.getByText(/sends no metrics/);
  });
});
