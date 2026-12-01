import { expect, test } from '@playwright/test';
import { device, IOT, MockGateway, toast } from './mock';

const ESP = 'a1b2c3d4-0000-4000-8000-000000000042';

// M12: the device detail with the data of Phase 2: identity, lease, active faults with parameters,
// affected packets and remaining TTL, counters; removing a fault.
test('the device detail shows identity, lease, faults and counters', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.goto(`/devices/${ESP}`);

  await expect(page.getByRole('heading', { name: 'ESP32-42' })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toContainText('Devices / ESP32-42');
  await expect(page.getByTestId('device-identity')).toContainText('Online');
  await expect(page.getByTestId('device-identity')).toContainText('10.10.0.42 · 02:00:00:00:00:2a · IoT network');

  // the device's own fault with its parameters and TTL, and the network's profile it inherits
  const faults = page.getByTestId('active-fault');
  await expect(faults).toHaveCount(2);
  await expect(faults.nth(0)).toContainText('→ TCP 8883');
  await expect(faults.nth(0)).toContainText('↑↓ 200 ms ±50');
  await expect(faults.nth(0)).toContainText('18 342 pkts');
  const ttl = await faults.nth(0).getByTestId('fault-expiry').textContent();
  expect(ttl).toMatch(/^4:\d\d$/);
  await expect(faults.nth(0).getByTestId('fault-expiry')).not.toHaveText(ttl!, { timeout: 3_000 }); // it counts down
  await expect(faults.nth(1)).toContainText('via Network IoT');
  await expect(faults.nth(1)).toContainText('profile LTE');

  await expect(page.getByTestId('device-lease').getByRole('link', { name: 'IoT' })).toHaveAttribute('href', '/networks/0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21');
  await expect(page.getByTestId('device-lease')).toContainText('10.10.0.42 · active');
  await expect(page.getByTestId('device-lease')).toContainText(/5\d:\d\d left/);
  await expect(page.getByTestId('device-lease')).toContainText('host name esp32-42');
  await expect(page.getByTestId('device-network')).toHaveText('IoT · 10.10.0.0/24');
  await expect(page.getByTestId('device-gateway')).toHaveText('10.10.0.1');
  await expect(page.getByTestId('device-dns')).toHaveText('10.10.0.1 (proxy)');
  await expect(page.getByTestId('device-counters')).toContainText('3.1 KB/s');
  await expect(page.getByTestId('device-counters')).toContainText('2.4 KB/s');
  await expect(page.getByTestId('device-counters')).toContainText('Active connections3');

  // remove the device's fault
  await faults.nth(0).getByRole('button', { name: /^Remove / }).click();
  await expect(toast(page, 'Fault removed')).toBeVisible();
  await expect(page.getByTestId('active-fault')).toHaveCount(1);
  expect(gw.requestsTo('DELETE', '/overlays/f0000000-0000-4000-8000-000000000001')).toHaveLength(1);
});

test("removing a network's fault from a device's page asks first, since it lifts it for every device", async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.goto(`/devices/${ESP}`);
  const faults = page.getByTestId('active-fault');
  await expect(faults.nth(1)).toContainText('via Network IoT');
  await faults.nth(1).getByRole('button', { name: /^Remove / }).click();
  const dialog = page.getByRole('dialog', { name: 'Remove the fault for everyone?' });
  await expect(dialog).toContainText('It acts on Network IoT, not only on this device.');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toBeHidden();
  expect(gw.requestsTo('DELETE', '/overlays/f0000000-0000-4000-8000-000000000002')).toHaveLength(0);
  await faults.nth(1).getByRole('button', { name: /^Remove / }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove for everyone' }).click();
  await expect(toast(page, 'Fault removed')).toBeVisible();
  expect(gw.requestsTo('DELETE', '/overlays/f0000000-0000-4000-8000-000000000002')).toHaveLength(1);
});

test('faults cannot be removed while a revision waits for confirmation or the gateway is offline', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.state = { ...gw.state, pending_confirm: { revision: 42, deadline: new Date(Date.now() + 45_000).toISOString() } };
  await gw.install(page);
  await page.goto(`/devices/${ESP}`);
  const remove = page.getByTestId('active-fault').nth(0).getByRole('button', { name: /^Remove / });
  await expect(remove).toBeDisabled();
  // confirmed: removing works again, until the gateway stops answering
  await page.getByTestId('countdown-banner').getByRole('button', { name: 'Confirm' }).click();
  await expect(remove).toBeEnabled();
  gw.unreachable = true;
  await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
  await expect(page.getByTestId('banner-offline')).toBeVisible();
  await expect(remove).toBeDisabled();
});

test('a configured fault that wins for the device is listed with its compact chips', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.goto('/devices/a1b2c3d4-0000-4000-8000-000000000057');
  // the network's profile (an overlay) and the device's configured fault
  const faults = page.getByTestId('active-fault');
  await expect(faults).toHaveCount(2);
  const configured = faults.filter({ hasText: 'fault sensor7-slow' });
  await expect(configured.locator('[title]')).toHaveText(['↓ 64 kbit/s']);
  await expect(configured).toContainText('configuration');
  await expect(configured).toContainText('2 104 pkts');
});

test('the router and the DNS servers are the ones the network hands out', async ({ page }) => {
  const gw = MockGateway.sample();
  const iot = gw.networks.find((n) => n.id === '0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21')!;
  iot.config = { ...iot.config, dhcp: { ...(iot.config as { dhcp?: object }).dhcp, options: { router: '10.10.0.254', dns_servers: ['1.1.1.1', '9.9.9.9'] } } } as typeof iot.config;
  await gw.install(page);
  await page.goto(`/devices/${ESP}`);
  await expect(page.getByTestId('device-gateway')).toHaveText('10.10.0.254');
  // not the gateway's DNS proxy
  await expect(page.getByTestId('device-dns')).toHaveText('1.1.1.1, 9.9.9.9');
});

// #166: a configured device's name in the gateway's DNS, as GET /devices/{id} sends it (`dns`): the name and
// its address while the DNS proxy answers it, else why not; the adopt dialog says the name a device will have.
test("the device detail shows the device's DNS name and the address it resolves to, or why it does not resolve", async ({ page }) => {
  const KAMERA = 'a1b2c3d4-0000-4000-8000-0000000000c1';
  const COPY = 'a1b2c3d4-0000-4000-8000-0000000000c2';
  const gw = MockGateway.sample();
  const iot = gw.networks.find((n) => n.id === IOT)!;
  iot.config = { ...iot.config, dns: { domain: 'lab.internal' } } as typeof iot.config;
  // the active configuration has the networks too: the adopt dialog reads the domain from the draft's base
  gw.config = { ...gw.config, networks: Object.fromEntries(gw.networks.map((n) => [n.id, n.config])) };
  gw.devices.push(
    device({ id: KAMERA, name: 'Kamera_Flur_1', config: { name: 'Kamera_Flur_1', identifiers: { macs: ['02:00:00:00:00:c1'] }, network: IOT }, observed: { online: true, macs: ['02:00:00:00:00:c1'], addresses: ['10.10.0.11'] } }),
    // a device placed by observation whose name the first one has: the gateway says so (status taken)
    device({
      id: COPY,
      name: 'Kamera-Flur-1',
      config: { name: 'Kamera-Flur-1', identifiers: { macs: ['02:00:00:00:00:c2'] } },
      observed: { online: true, macs: ['02:00:00:00:00:c2'], addresses: ['10.10.0.12'] },
      dns: { name: 'kamera-flur-1', derived: true, network: IOT, fqdn: 'kamera-flur-1.lab.internal', address: '10.10.0.12', status: 'taken', taken_by: KAMERA },
    }),
  );
  await gw.install(page);
  await page.goto(`/devices/${KAMERA}`);
  await expect(page.getByTestId('device-hostname-value')).toHaveText('kamera-flur-1.lab.internal → 10.10.0.11');
  await expect(page.getByRole('button', { name: 'Edit the DNS name of Kamera_Flur_1' })).toBeVisible();
  await page.goto(`/devices/${COPY}`);
  await expect(page.getByTestId('device-hostname-value')).toHaveText('kamera-flur-1.lab.internal: taken by Kamera_Flur_1, which has the name too; set a DNS name');
  // a device without an address in its network has a name that is not answered
  await page.goto('/devices/a1b2c3d4-0000-4000-8000-000000000059');
  await expect(page.getByTestId('device-hostname-value')).toHaveText('sensor-09.lab.internal: no address yet, the name is not answered (NXDOMAIN)');
  // one in a network without a domain
  await page.goto('/devices/a1b2c3d4-0000-4000-8000-000000000015');
  await expect(page.getByTestId('device-hostname-value')).toHaveText("none: the device's network has no DNS domain");
  // a discovered device has no DNS name; adopted, it gets the label of the name it is adopted under
  await page.goto('/devices/d15c0000-0000-4000-8000-3af19c2207b4');
  await expect(page.getByTestId('device-hostname')).toHaveCount(0);
  await page.getByRole('button', { name: 'Adopt' }).click();
  const adopt = page.getByRole('dialog', { name: 'Adopt device' });
  await adopt.getByLabel('Name').fill('Thermostat_A');
  await expect(adopt.getByTestId('adopt-dns')).toHaveText('Reachable as thermostat-a.lab.internal (the DNS name, derived from the name).');
  // the list finds a device by its DNS name
  await page.goto('/devices');
  await page.getByRole('searchbox').fill('kamera-flur-1.lab');
  await expect(page.getByTestId('device-row')).toHaveCount(2);
});

test('a device adopted in the changes is marked, and Undo takes the adoption back', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.goto('/devices/d15c0000-0000-4000-8000-3af19c2207b4');
  await page.getByRole('button', { name: 'Adopt' }).click();
  await page.getByRole('dialog', { name: 'Adopt device' }).getByLabel('Name').fill('Thermostat-A');
  await page.getByRole('dialog', { name: 'Adopt device' }).getByRole('button', { name: 'Preview & apply' }).click();
  await page.getByRole('dialog', { name: 'Preview revision 43' }).getByRole('button', { name: 'Close' }).click();
  await expect(page.getByTestId('device-adopted-mark')).toHaveText('ADOPTED as Thermostat-A · not applied yet');
  await expect(page.getByRole('button', { name: 'Adopt', exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Undo the adoption of dev-3a-f1-9c-22-07-b4' }).click();
  await expect(page.getByTestId('device-adopted-mark')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Adopt', exact: true })).toBeFocused();
  await expect(page.getByTestId('unapplied-bar')).toBeHidden();
});

test('a device without faults says its traffic is unimpaired', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.overlays = [];
  await gw.install(page);
  await page.goto('/devices/a1b2c3d4-0000-4000-8000-000000000015');
  await expect(page.getByTestId('empty-state')).toContainText("No active faults: this device's traffic passes unimpaired.");
  await expect(page.getByTestId('empty-state').getByRole('button', { name: 'Add a fault' })).toBeVisible();
  await expect(page.getByTestId('device-lease')).toContainText('no DHCP lease');
});

test('an unknown device is reported as such', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.goto('/devices/ghost');
  await expect(page.getByRole('heading', { name: 'No such device' })).toBeVisible();
});
