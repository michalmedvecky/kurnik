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
import { askTestAlert, createAlertReceiver, deleteAlertReceiver } from '../api';
import { AlertReceiverObject, Condition } from '../resources/types';
import { AlertReceiversSection } from './AlertReceivers';

vi.mock('@kinvolk/headlamp-plugin/lib', () => {
  const t = (key: string, values: Record<string, string> = {}) =>
    key.replace(/{{(\w+)}}/g, (_, name) => values[name]);
  return { useTranslation: () => ({ t }) };
});
vi.mock('@kinvolk/headlamp-plugin/lib/CommonComponents', () => ({
  StatusLabel: ({ children }: any) => <span>{children}</span>,
  SectionBox: ({ title, headerProps, children }: any) => (
    <section>
      <h2>{title}</h2>
      {headerProps?.actions}
      {children}
    </section>
  ),
  SimpleTable: ({ columns, data, emptyMessage }: any) => (
    <table>
      <tbody>
        {!data?.length && (
          <tr>
            <td>{emptyMessage}</td>
          </tr>
        )}
        {data?.map((d: any) => (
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
vi.mock('../api', () => ({
  askTestAlert: vi.fn(),
  createAlertReceiver: vi.fn(),
  deleteAlertReceiver: vi.fn(),
}));

const ok = { warnings: [], error: null };
const ready: Condition = { type: 'Ready', status: 'True', observedGeneration: 1 };
const receiver = (
  conditions: Condition[],
  annotations?: Record<string, string>,
  lastTest?: string
): AlertReceiverObject => ({
  metadata: { name: 'chat', namespace: 'tenant-a', uid: 'u', generation: 1, annotations },
  spec: { webhook: { url: 'https://hooks.example.com/services/secret', format: 'slack' } },
  status: {
    conditions,
    lastTest,
    usedGeneration: conditions[0].status === 'True' ? conditions[0].observedGeneration : 0,
  },
});
const show = (r: AlertReceiverObject | null) =>
  render(<AlertReceiversSection receivers={r ? [r] : []} namespace="tenant-a" />);
const button = (name: string) => screen.getByRole('button', { name }) as HTMLButtonElement;
const fill = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

describe('the list', () => {
  it('says that alerts go nowhere while there is no receiver', () => {
    show(null);
    screen.getByText('Alerts are only shown here; they are not sent to anyone.');
  });

  it('shows the server of a webhook, not its whole address', () => {
    const { container } = show(receiver([ready]));
    screen.getByText('hooks.example.com');
    expect(container.innerHTML).not.toContain('secret');
    screen.getByText('Alerts are sent here');
  });

  it('says why no alerts are sent, and offers no test then', () => {
    show(
      receiver([
        { ...ready, status: 'False', reason: 'WebhookAddressNotAllowed', message: 'Ask someone.' },
      ])
    );
    screen.getByText('Webhooks must not go to this address');
    screen.getByText('Ask someone.');
    expect(button('Send a test: chat').disabled).toBe(true);
  });

  it('does not take the state of an earlier address for the present one', () => {
    show(receiver([{ ...ready, observedGeneration: 0 }]));
    screen.getByText('Being set up');
  });
});

describe('what else the list says', () => {
  it('says that alerts are sent while only a repeated write failed', () => {
    const r = receiver([{ ...ready, status: 'False', reason: 'NotWritten', message: 'Later.' }]);
    r.status!.usedGeneration = 1;
    show(r);
    screen.getByText('Alerts are sent here');
    screen.getByText('Later.');
    expect(button('Send a test: chat').disabled).toBe(false);
  });

  it('is not there while monitoring is off, unless something is left', () => {
    const { container, rerender } = render(
      <AlertReceiversSection receivers={[]} namespace="tenant-a" off />
    );
    expect(container.textContent).toBe('');
    rerender(<AlertReceiversSection receivers={[receiver([ready])]} namespace="tenant-a" off />);
    screen.getByText('chat');
    expect(screen.queryByRole('button', { name: 'Add a destination' })).toBeNull();
  });
});

describe('a test alert', () => {
  const asked = { 'kurnik.run/test-alert': '2' };
  const tested = (status: Condition['status'], reason: string, message = ''): Condition => ({
    type: 'TestDelivered',
    status,
    reason,
    message,
    observedGeneration: 1,
  });

  it('is asked for, and a refusal is shown', async () => {
    vi.mocked(askTestAlert).mockResolvedValue({ warnings: [], error: 'not you' });
    show(receiver([ready]));
    fireEvent.click(button('Send a test: chat'));
    expect(askTestAlert).toHaveBeenCalledWith('tenant-a', 'chat');
    await screen.findByText('The platform refused or did not answer: not you');
  });

  it('of an earlier address does not count', () => {
    show(receiver([ready, { ...tested('True', 'Delivered'), observedGeneration: 0 }], asked, '2'));
    expect(screen.queryByText(/^Handed over/)).toBeNull();
  });

  it('runs until the platform has answered this request', () => {
    // The result is still the one of the request before.
    const { rerender } = show(receiver([ready, tested('True', 'Delivered')], asked, '1'));
    screen.getByText('Being sent');
    expect(button('Send a test: chat').disabled).toBe(true);
    const next = (c: Condition, last: string) =>
      rerender(
        <AlertReceiversSection
          receivers={[receiver([ready, c], asked, last)]}
          namespace="tenant-a"
        />
      );
    next(tested('Unknown', 'Waiting'), '1');
    screen.getByText('Waiting');
    next(tested('False', 'NotDelivered', 'Its server refused it.'), '2');
    screen.getByText(/^Not delivered/);
    screen.getByText('Its server refused it.');
    next(tested('True', 'Delivered'), '2');
    screen.getByText(/^Handed over/);
    expect(button('Send a test: chat').disabled).toBe(false);
  });
});

describe('adding and deleting', () => {
  it('asks the platform first, and sends what it accepted', async () => {
    vi.mocked(createAlertReceiver).mockResolvedValue(ok);
    show(null);
    fireEvent.click(button('Add a destination'));
    fill('Name', 'on-call');
    expect(createAlertReceiver).not.toHaveBeenCalled();
    fill('Addresses', 'a@example.com, b@example.com');
    await waitFor(() => expect(button('Send alerts there').disabled).toBe(false));
    const object = {
      apiVersion: 'kurnik.run/v1alpha1',
      kind: 'AlertReceiver',
      metadata: { name: 'on-call', namespace: 'tenant-a' },
      spec: { minSeverity: 'warning', email: { to: ['a@example.com', 'b@example.com'] } },
    };
    expect(vi.mocked(createAlertReceiver).mock.calls).toEqual([[object, true]]);
    fireEvent.click(button('Send alerts there'));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(vi.mocked(createAlertReceiver).mock.calls[1]).toEqual([object, false]);
  });

  it('makes a webhook for critical alerts, and says when a name does not fit', async () => {
    vi.mocked(createAlertReceiver).mockResolvedValue(ok);
    show(null);
    fireEvent.click(button('Add a destination'));
    const choose = async (label: string, choice: string) => {
      fireEvent.mouseDown(screen.getByLabelText(label));
      fireEvent.click(await screen.findByRole('option', { name: choice }));
    };
    await choose('Send by', 'Slack or Mattermost');
    await choose('Which alerts', 'Only critical alerts');
    fill('Address of the webhook', ' https://hooks.example.com/x ');
    fill('Name', 'On call');
    expect(screen.getByLabelText('Name').getAttribute('aria-invalid')).toBe('true');
    expect(createAlertReceiver).not.toHaveBeenCalled();
    fill('Name', 'on-call');
    await waitFor(() => expect(createAlertReceiver).toHaveBeenCalled());
    expect(vi.mocked(createAlertReceiver).mock.calls[0][0].spec).toEqual({
      minSeverity: 'critical',
      webhook: { url: 'https://hooks.example.com/x', format: 'slack' },
    });
  });

  it('shows a refusal and does not send', async () => {
    vi.mocked(createAlertReceiver).mockResolvedValue({
      warnings: [],
      error: 'denied the request: [MailServerMissing] Use a webhook.',
    });
    show(null);
    fireEvent.click(button('Add a destination'));
    fill('Name', 'on-call');
    fill('Addresses', 'a@example.com');
    await screen.findByText('Use a webhook.');
    expect(button('Send alerts there').disabled).toBe(true);
  });

  it('deletes once it is confirmed', async () => {
    vi.mocked(deleteAlertReceiver).mockResolvedValue(ok);
    const r = receiver([ready]);
    show(r);
    fireEvent.click(button('Delete: chat'));
    expect(deleteAlertReceiver).not.toHaveBeenCalled();
    fireEvent.click(button('Delete'));
    await waitFor(() => expect(deleteAlertReceiver).toHaveBeenCalledWith(r));
  });
});
