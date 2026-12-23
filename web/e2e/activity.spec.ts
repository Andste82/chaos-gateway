import { readFileSync } from 'node:fs';
import { expect, test, type Page } from '@playwright/test';
import type { AuditEntry } from '../src/api/generated/model';
import { MockGateway } from './mock';

// Issue #180: the Activity screen against the mocked API. The sidebar entry (only with the scope full), the audit log
// with its words, links and filters (asked of the gateway and kept in the address), paging, the download of what the
// filters match, the note for a session without the scope full, and the live events of the stream.

const TOKEN = '7c1e2a3b-0000-4000-8000-000000000001';
const RUN = '3f2a9c01-0000-4000-8000-000000000001';
const MIN = 60_000;

function lab(): MockGateway {
  const gw = MockGateway.sample();
  const at = (minutesAgo: number) => new Date(Date.now() - minutesAgo * MIN).toISOString();
  gw.audit = [
    { id: '6', time: at(1), actor: { type: 'token', id: TOKEN, name: 'nightly' }, via: 'api', action: 'overlay.create', object: { kind: 'overlay', id: 'aaaaaaaa-0000-4000-8000-000000000001' }, detail: 'fault' },
    { id: '5', time: at(2), actor: { type: 'run', id: RUN, name: 'reconnect' }, via: 'system', action: 'overlay.delete', object: { kind: 'overlay', id: 'aaaaaaaa-0000-4000-8000-000000000002' } },
    { id: '4', time: at(3), actor: { type: 'user', id: 'admin', name: 'admin' }, via: 'ui', action: 'revision.apply_failed', revision: 43, object: { kind: 'revision', id: '43' }, detail: 'verify failed' },
    { id: '3', time: at(4), actor: { type: 'user', id: 'admin', name: 'admin' }, via: 'ui', action: 'revision.create', revision: 43, object: { kind: 'revision', id: '43' } },
    { id: '2', time: at(5), actor: { type: 'user', id: 'admin', name: 'admin' }, via: 'ui', action: 'revision.apply', revision: 42, object: { kind: 'revision', id: '42' } },
    { id: '1', time: at(60 * 30), actor: { type: 'user', id: 'admin' }, via: 'ui', action: 'auth.login_failed', detail: 'from 192.0.2.9' },
  ];
  return gw;
}

async function open(gw: MockGateway, page: Page, path = '/activity') {
  await gw.install(page);
  await page.goto(path);
}

const entries = (page: Page) => page.getByTestId('audit-entry');

test('Activity is the last entry of the sidebar and lists the audit log newest first in words, with the actor, the channel, the object and the detail', async ({ page }) => {
  const gw = lab();
  await open(gw, page, '/');
  const nav = page.getByRole('navigation', { name: 'Main' });
  const link = nav.getByRole('link', { name: 'Activity' });
  expect((await link.boundingBox())!.y).toBeGreaterThan((await nav.getByRole('link', { name: 'Diagnostics' }).boundingBox())!.y);
  await link.click();
  await expect(page).toHaveURL(/\/activity$/);
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  await expect(page.getByRole('tab', { name: 'Audit log' })).toHaveAttribute('aria-selected', 'true');

  await expect(entries(page)).toHaveCount(6);
  const first = entries(page).nth(0);
  await expect(first).toContainText('token nightly (7c1e2a3b)');
  await expect(first).toContainText('api');
  await expect(first).toContainText('Added an overlay');
  await expect(first).toContainText('overlay.create');
  await expect(first.getByRole('link', { name: 'Overlay aaaaaaaa' })).toHaveAttribute('href', '/faults');
  await expect(first).toContainText('min ago');
  // a run links to its run, a failure is in the colour of a block
  await expect(entries(page).nth(1).getByRole('link', { name: 'run reconnect (3f2a9c01)' })).toHaveAttribute('href', `/runs/${RUN}`);
  await expect(entries(page).nth(2).getByTestId('audit-action-text')).toHaveText('Failed to apply a revision');
  await expect(entries(page).nth(2).getByTestId('audit-action-text')).toHaveClass(/text-block-text/);
  await expect(entries(page).nth(5)).toContainText('from 192.0.2.9');
  await expect(page.getByTestId('audit-count')).toHaveText('6 entries, newest first');
  await expect(page.getByTestId('audit-retention')).toContainText('settings.retention.audit says (one year by default) and at most 100,000 entries');
});

test('the filters are asked of the gateway and kept in the address, and a revision leads to its entries', async ({ page }) => {
  const gw = lab();
  await open(gw, page);
  await expect(entries(page)).toHaveCount(6);

  await page.getByLabel('Action').selectOption('revision');
  await expect(page).toHaveURL(/\/activity\?action=revision$/);
  await expect(entries(page)).toHaveCount(3);
  expect(gw.requestsTo('GET', '/audit').some((r) => r.query.action === 'revision')).toBe(true);

  await page.getByLabel('Via').selectOption('ui');
  await page.getByLabel('Actor name or id').fill('admin');
  await expect(page).toHaveURL(/action=revision&actor=admin&via=ui/);
  await expect(entries(page)).toHaveCount(3);

  // the time span is counted back from now: the failed login of 30 hours ago is not in the last 24 hours
  await page.getByLabel('Action').selectOption('');
  await page.getByLabel('Via').selectOption('');
  await page.getByLabel('Actor name or id').fill('');
  await page.getByLabel('Time').selectOption('24h');
  await expect(entries(page)).toHaveCount(5);
  expect(gw.requestsTo('GET', '/audit').some((r) => r.query.since !== undefined)).toBe(true);
  await page.getByLabel('Time').selectOption('');

  // a revision links to the entries about it
  await entries(page).nth(4).getByTestId('audit-revision-42').click();
  await expect(page).toHaveURL(/\/activity\?revision=42$/);
  await expect(entries(page)).toHaveCount(1);
  await expect(page.getByTestId('audit-revision-filter')).toContainText('Entries about revision 42');
  await page.getByRole('button', { name: 'Show all revisions' }).click();
  await expect(entries(page)).toHaveCount(6);

  // nothing matches: a way back
  await page.getByLabel('Actor', { exact: true }).selectOption('system');
  await expect(page.getByTestId('audit-none-match')).toBeVisible();
  await page.getByRole('button', { name: 'Clear the filters' }).click();
  await expect(entries(page)).toHaveCount(6);
  await expect(page).toHaveURL(/\/activity$/);
});

test('an address with filters opens with them, and one the gateway would refuse is left out', async ({ page }) => {
  const gw = lab();
  await open(gw, page, '/activity?actor_type=token&via=mail&action=Revision');
  await expect(entries(page)).toHaveCount(1);
  await expect(page.getByLabel('Actor', { exact: true })).toHaveValue('token');
  await expect(page.getByLabel('Via')).toHaveValue('');
  for (const r of gw.requestsTo('GET', '/audit')) {
    expect(r.query.via).toBeUndefined();
    expect(r.query.action).toBeUndefined();
  }
});

test('a long log is read a page of 100 at a time with Show older', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.audit = Array.from({ length: 150 }, (_, i): AuditEntry => ({
    id: String(150 - i),
    time: new Date(Date.now() - i * MIN).toISOString(),
    actor: { type: 'user', id: 'admin' },
    via: 'ui',
    action: 'diagnostic.run',
  }));
  await open(gw, page);
  await expect(entries(page)).toHaveCount(100);
  await expect(page.getByTestId('audit-count')).toHaveText('100 entries so far, newest first');
  await page.getByTestId('audit-older').click();
  await expect(entries(page)).toHaveCount(150);
  await expect(page.getByTestId('audit-older')).toHaveCount(0);
  await expect(page.getByTestId('audit-count')).toBeFocused();
});

test('Download saves what the filters match as JSON Lines, oldest first, and the export is recorded', async ({ page }) => {
  const gw = lab();
  await open(gw, page, '/activity?action=revision');
  await expect(entries(page)).toHaveCount(3);
  await expect(page.getByTestId('audit-export')).toHaveAttribute('href', '/api/v1/audit/export?action=revision');
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByTestId('audit-export').click()]);
  expect(download.suggestedFilename()).toBe('chaosgw-audit-20261222T120000Z.jsonl');
  const lines = readFileSync((await download.path())!, 'utf8').trim().split('\n').map((l) => JSON.parse(l) as AuditEntry);
  expect(lines.map((l) => l.action)).toEqual(['revision.apply', 'revision.create', 'revision.apply_failed']);
  expect(gw.audit[0].action).toBe('audit.export');
});

test('without the scope full there is no Activity entry, the page says why, and the overview shows the live events only', async ({ page }) => {
  const gw = lab();
  gw.sessionScope = 'overlays';
  await open(gw, page, '/');
  await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Diagnostics' })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Activity' })).toHaveCount(0);
  await expect(page.getByText('Nothing happened yet.')).toBeVisible();
  await page.goto('/activity');
  await expect(page.getByTestId('audit-needs-full')).toContainText('Needs the scope full');
  await expect(page.getByTestId('audit-export')).toHaveCount(0);
  expect(gw.requestsTo('GET', '/audit')).toHaveLength(0);
});

test('Live events lists what the stream delivered since the web app was opened, and a new entry of the log comes with its event', async ({ page }) => {
  const gw = lab();
  await open(gw, page, '/activity?tab=live');
  await expect(page.getByRole('tab', { name: 'Live events' })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByTestId('live-empty')).toBeVisible();
  await gw.emit(page, { type: 'device_online', subject: { kind: 'device', id: 'a1b2c3d4-0000-4000-8000-000000000042', name: 'ESP32-42' }, message: 'ESP32-42 is online' });
  const ev = page.getByTestId('live-event');
  await expect(ev).toHaveCount(1);
  await expect(ev.getByRole('link', { name: 'ESP32-42 is online' })).toHaveAttribute('href', '/devices/a1b2c3d4-0000-4000-8000-000000000042');
  await expect(ev).toContainText('device_online');

  // back on the audit log, an overlay created elsewhere shows up with its event
  await page.getByRole('tab', { name: 'Audit log' }).click();
  await expect(entries(page)).toHaveCount(6);
  gw.audit = [{ id: '7', time: new Date().toISOString(), actor: { type: 'token', id: TOKEN, name: 'nightly' }, via: 'api', action: 'overlay.create', object: { kind: 'overlay', id: 'bbbbbbbb-0000-4000-8000-000000000001' } }, ...gw.audit];
  await gw.emit(page, { type: 'overlay_created', subject: { kind: 'overlay', id: 'bbbbbbbb-0000-4000-8000-000000000001' } });
  await expect(entries(page)).toHaveCount(7);
});

test('the recent events of the overview use the words of the Activity screen', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page, '/');
  await expect(page.getByTestId('recent-events')).toContainText('Applied a revision · revision 42 · by admin');
});
