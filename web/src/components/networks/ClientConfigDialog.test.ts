// The configuration dialog of a WireGuard client (#167): an export-once text is the only copy of the client's key, so
// no opening may lose it. What the browser shows is tested in e2e/networks.spec.ts; this is the case the mocked
// Playwright tests reach only by timing: the dialog unmounted while its export is still running.
import { flushPromises, mount } from '@vue/test-utils';
import { createPinia, setActivePinia } from 'pinia';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { exportWireGuardClient } from '../../api/generated/hooks/wireguard/wireguard';
import type { WireGuardClientView } from '../../api/generated/model';
import ClientConfigDialog from './ClientConfigDialog.vue';

vi.mock('../../api/generated/hooks/wireguard/wireguard', () => ({ exportWireGuardClient: vi.fn() }));
const exportMock = vi.mocked(exportWireGuardClient);

beforeEach(() => setActivePinia(createPinia()));
afterEach(() => {
  exportMock.mockReset();
  document.body.innerHTML = '';
});

const SECRET = '[Interface]\nPrivateKey = cHJpdmF0ZS1rZXktb2YtckM=\nAddress = 10.99.0.3/32\n';
const PLACEHOLDER = '[Interface]\nPrivateKey = <PRIVATE_KEY>\nAddress = 10.99.0.3/32\n';

it('an export-once answer that comes after the dialog was unmounted (another hub, another page) is shown by the next opening, without a second export', async () => {
  let answer!: (text: string) => void;
  exportMock.mockImplementationOnce(() => new Promise<Blob>((r) => (answer = (t) => r(t as unknown as Blob))));
  // a second export would get only the placeholder: the gateway deleted the key with the first
  exportMock.mockImplementation(() => Promise.resolve(PLACEHOLDER as unknown as Blob));
  const client = { id: 'c1000000-0000-4000-8000-000000000001', config: { name: 'rC', address: '10.99.0.3', key: { mode: 'generated', export_once: true } } } as unknown as WireGuardClientView;
  // the configuration that opened by itself on the hub's page; the page is left while it exports, the parent's `open` stays true
  const first = mount(ClientConfigDialog, { props: { network: 'hub-c1', client, open: false }, attachTo: document.body });
  await first.setProps({ open: true });
  await flushPromises();
  expect(exportMock).toHaveBeenCalledTimes(1);
  first.unmount();
  answer(SECRET);
  await flushPromises();

  const second = mount(ClientConfigDialog, { props: { network: 'hub-c1', client, open: false }, attachTo: document.body });
  await second.setProps({ open: true });
  await flushPromises();
  expect(exportMock).toHaveBeenCalledTimes(1);
  const dialog = document.querySelector('[data-testid="client-config"]')!;
  expect(dialog.textContent).toContain('The gateway deletes the key after this export: save the file now.');
  expect(dialog.textContent).not.toContain('<PRIVATE_KEY>');
  second.unmount();
});
