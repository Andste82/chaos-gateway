import { readFileSync, writeFileSync } from 'node:fs';
import { expect, test, type Page } from '@playwright/test';
import jsQR from 'jsqr';
import { PNG } from 'pngjs';

// M14 (plan §5): create a WireGuard client in the UI against the real gateway in the namespace testbed;
// after the apply its configuration opens by itself (#167): scan its QR code (the decoded text equals the
// download) and save the configuration, from which the Go
// test TestAWireGuardClientCreatedInTheBrowserBringsUpItsTunnel brings the tunnel up in the remote client's
// namespace; the client list then shows it online. Then rC is renamed to rD in its row (#167): after the apply
// the list shows rD online again, no configuration opened, and the marker file CHAOSGW_RENAMED_OUT (holding the
// client's id) tells the Go test that the rename is active, which then checks that the same client with the same
// key carries traffic through the file saved before the rename. Then commit-confirm: a client of the management
// hub waits for confirmation, nobody confirms, and the UI shows the rollback after the timeout without opening
// the configuration of that client. Under software emulation an apply takes minutes.
const env = (name: string): string => {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is not set`);
  return v;
};
const applyTimeout = 10 * 60_000;

async function scanQr(page: Page): Promise<string | undefined> {
  const png = PNG.sync.read(await page.getByTestId('client-qr').screenshot());
  return jsQR(new Uint8ClampedArray(png.data), png.width, png.height)?.data;
}

test('a WireGuard client from the UI: QR code and download, its tunnel comes up and stays up through a rename; an unconfirmed change is rolled back', async ({ page }) => {
  await page.goto('/networks');
  await expect(page).toHaveURL(/\/login/);
  await page.getByLabel('Password').fill(env('CHAOSGW_ADMIN_PASSWORD'));
  await page.getByRole('button', { name: 'Log in' }).click();
  await expect(page.getByRole('heading', { name: 'Networks', exact: true })).toBeVisible();

  // 1. the hub lab-hub with its client rA; a new client gets the next free address
  await page.getByTestId('network-card').filter({ hasText: 'lab-hub' }).click();
  const rows = page.getByTestId('client-row');
  await expect(rows.filter({ hasText: 'rA' })).toContainText('10.99.0.2');
  await page.getByRole('button', { name: 'Add client' }).first().click();
  const dialog = page.getByRole('dialog', { name: 'Add client to lab-hub' });
  await expect(dialog.getByLabel('Tunnel address')).toHaveValue('10.99.0.3');
  await dialog.getByLabel('Name').fill('rC');
  await dialog.getByRole('button', { name: 'Preview & apply' }).click();
  const drawer = page.getByRole('dialog', { name: /^Preview revision \d+$/ });
  await expect(drawer.getByTestId('preview-changes')).toContainText('rC', { timeout: applyTimeout });
  await drawer.getByRole('button', { name: 'Show Linux changes' }).click();
  await expect(drawer.getByTestId('preview-linux')).toContainText('allowed 10.99.0.3/32');
  await drawer.getByRole('button', { name: /^Apply revision/ }).click();
  await expect(drawer).toBeHidden({ timeout: applyTimeout });
  const rc = rows.filter({ hasText: 'rC' });
  await expect(rc).toContainText('10.99.0.3');
  await expect(rc).not.toContainText('NEW');

  // 2. its configuration opens by itself after the apply: the QR code decodes to the file the download saves
  const config = page.getByRole('dialog', { name: 'Configuration of rC' });
  await expect(config.getByRole('img', { name: 'QR code of the configuration of rC' })).toBeVisible();
  const [download] = await Promise.all([page.waitForEvent('download'), config.getByRole('button', { name: 'Download rC.conf' }).click()]);
  const saved = readFileSync((await download.path())!, 'utf8');
  expect(saved).toContain('PrivateKey = ');
  expect(saved).toContain('Address = 10.99.0.3/32');
  expect(await scanQr(page)).toBe(saved);
  // the Go test brings the tunnel up from it
  await download.saveAs(env('CHAOSGW_CONF_OUT'));
  await config.getByRole('button', { name: 'Close' }).first().click();

  // 3. the handshake: the client list shows rC online
  await expect(rc).toContainText('Online', { timeout: 5 * 60_000 });
  await expect(rc).toContainText(/handshake (just now|\d+ s ago|\d+ min ago)/);

  // 4. rename rC to rD (#167): the name only, through the draft and the apply; the tunnel and the saved file stay
  const id = await rc.getByRole('button', { name: 'Configuration and QR code of rC' }).getAttribute('data-config-of');
  expect(id).toBeTruthy();
  await rc.getByRole('button', { name: 'Rename rC', exact: true }).click();
  const rename = page.getByRole('dialog', { name: 'Rename rC' });
  await rename.getByLabel('Name').fill('rD');
  await rename.getByRole('button', { name: 'Rename', exact: true }).click();
  await expect(rename).toBeHidden();
  // the row is found by its id: its text changes with the name
  const row = rows.filter({ has: page.locator(`[data-config-of="${id}"]`) });
  await expect(row.getByTestId('client-renamed')).toHaveText('Renamed from rC once applied; its tunnel and configuration stay.');
  await page.getByRole('button', { name: 'Preview & apply' }).click();
  await expect(drawer.getByTestId('preview-changes')).toContainText('rD', { timeout: applyTimeout });
  await drawer.getByRole('button', { name: /^Apply revision/ }).click();
  await expect(drawer).toBeHidden({ timeout: applyTimeout });
  await expect(row.getByRole('button', { name: 'Configuration and QR code of rD' })).toBeVisible();
  await expect(row).not.toContainText('CHANGED');
  await expect(row).toContainText('Online', { timeout: 5 * 60_000 });
  await expect(page.getByRole('dialog', { name: /^Configuration of/ })).toHaveCount(0);
  writeFileSync(env('CHAOSGW_RENAMED_OUT'), id!);

  // 5. commit-confirm: a client of the management hub admin waits for confirmation; nobody confirms
  await page.getByTestId('network-card').filter({ hasText: 'admin' }).click();
  await page.getByRole('button', { name: 'Add client' }).first().click();
  const adm = page.getByRole('dialog', { name: 'Add client to admin' });
  await expect(adm.getByLabel('Tunnel address')).toHaveValue('10.98.0.3');
  await adm.getByLabel('Name').fill('adm2');
  await adm.getByRole('button', { name: 'Preview & apply' }).click();
  await expect(drawer).toContainText('This change can cut you off from the gateway', { timeout: applyTimeout });
  await drawer.getByRole('button', { name: /^Apply revision/ }).click();
  await expect(drawer).toBeHidden({ timeout: applyTimeout });
  const banner = page.getByTestId('countdown-banner');
  await expect(banner).toContainText('waits for confirmation');
  await expect(banner.getByRole('button', { name: 'Roll back now' })).toBeVisible();
  const pending = (await banner.textContent())?.match(/Revision (\d+) is applied/)?.[1];
  expect(pending).toBeDefined();
  // the views show the active revision: the client would be listed once confirmed
  await expect(rows.filter({ hasText: 'adm2' })).toHaveCount(0);
  // the deadline passes: the gateway rolls back, the UI says so, and nothing of the change is left
  await expect(page.locator('[data-kind]').filter({ hasText: `Revision ${pending} rolled back` })).toContainText('It was not confirmed in time. Rolled back to revision', {
    timeout: applyTimeout,
  });
  await expect(banner).toBeHidden();
  await expect(rows.filter({ hasText: 'adm2' })).toHaveCount(0, { timeout: applyTimeout });
  await expect(rows.filter({ hasText: 'adm' })).toHaveCount(1);
  // the client rolled back never opened its configuration
  await expect(page.getByRole('dialog', { name: /^Configuration of/ })).toHaveCount(0);
});
