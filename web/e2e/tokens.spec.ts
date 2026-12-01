import { expect, test, type Locator, type Page } from '@playwright/test';
import type { ApiTokenCreate } from '../src/api/generated/model';
import { cannotCopy, ctrlC, openOverPlainHttp, readClipboard, writeSentinel } from './clipboard';
import { MockGateway, toast } from './mock';

// Issue #169: the API tokens screen against the mocked API. The list (every state), the sidebar entry next to Log
// out, Revoke with its question, and New token: the form with its checks, the one-time display of the value with the
// lines to copy, and that the value is gone once the dialog closes, the session ends or the page is left. Rows are
// always found by the token's name, never by their position or count.

const CI = '70000000-0000-4000-8000-0000000000c3';
const DAY = 86_400_000;

async function open(gw: MockGateway, page: Page, path = '/tokens') {
  await gw.install(page);
  await page.goto(path);
}

const row = (page: Page, name: string) => page.locator(`[data-testid="token-row"][data-name="${name}"]`);
const confirm = (page: Page) => page.getByRole('dialog', { name: 'Revoke token' });

test('the API tokens page is reached from the sidebar next to Log out and lists every token with scope, creation, last use and expiry, never a value', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page, '/');
  const nav = page.getByRole('navigation', { name: 'Main' });
  const link = nav.getByRole('link', { name: 'API tokens' });
  // in the footer, right above Log out, not in the list of lab screens
  const logout = nav.getByRole('button', { name: 'Log out' });
  expect((await link.boundingBox())!.y).toBeLessThan((await logout.boundingBox())!.y);
  expect((await link.boundingBox())!.y).toBeGreaterThan((await nav.getByRole('link', { name: 'Diagnostics' }).boundingBox())!.y);
  await link.click();
  await expect(page).toHaveURL(/\/tokens$/);
  await expect(page.getByRole('heading', { name: 'API tokens', level: 1 })).toBeVisible();
  await expect(link).toHaveAttribute('aria-current', 'page');

  const ci = row(page, 'ci-nightly');
  await expect(ci.getByTestId('token-name')).toHaveText('ci-nightly');
  await expect(ci).toContainText('70000000');
  await expect(ci.getByTestId('token-scope')).toHaveText('overlays');
  await expect(ci.getByTestId('token-created')).toContainText(/^\d{4}-\d\d-\d\d \d\d:\d\d/);
  await expect(ci.getByTestId('token-created')).toContainText('2 d ago');
  await expect(ci.getByTestId('token-last-used')).toHaveText('5 min ago');
  await expect(ci.getByTestId('token-expires')).toContainText(/in (59|60) d/);
  await expect(ci.getByTestId('token-expired')).toHaveCount(0);

  const grafana = row(page, 'grafana');
  await expect(grafana.getByTestId('token-scope')).toHaveText('read');
  await expect(grafana.getByTestId('token-last-used')).toHaveText('never');
  await expect(grafana.getByTestId('token-expires')).toHaveText('never');

  const old = row(page, 'old-ci');
  await expect(old.getByTestId('token-scope')).toHaveText('full');
  await expect(old.getByTestId('token-expired')).toHaveText('Expired');
  await expect(old.getByTestId('token-expires')).toContainText(/\d{4}-\d\d-\d\d \d\d:\d\d/);

  // newest first, so a token just made is at the top
  const names = await page.getByTestId('token-name').allTextContents();
  expect(names.indexOf('ci-nightly')).toBeLessThan(names.indexOf('grafana'));
  expect(names.indexOf('grafana')).toBeLessThan(names.indexOf('old-ci'));

  await expect(page.getByRole('columnheader', { name: 'Last used' })).toHaveAttribute('title', /reads never again after the gateway restarts/);
  await expect(page.getByTestId('tokens-footnote')).toContainText('revoking a token never logs you out here');
  // the gateway never lists a value, and the page shows none
  expect(await page.content()).not.toContain('cgw_');
});

test('an expired token is marked against the gateway clock, not the browser clock', async ({ page }) => {
  const gw = MockGateway.sample();
  // the gateway's clock is 2 h ahead of the browser's
  gw.clockSkewMs = 2 * 3_600_000;
  const at = (ms: number) => new Date(gw.now() + ms).toISOString();
  gw.tokens = [
    // expired on the gateway an hour ago, but an hour in the future on the browser's clock
    { id: '70000000-0000-4000-8000-0000000000e1', name: 'gone-on-gw', scope: 'read', created_at: at(-DAY), expires_at: at(-3_600_000) },
    // three hours left on the gateway's clock, five on the browser's
    { id: '70000000-0000-4000-8000-0000000000e2', name: 'live-on-gw', scope: 'read', created_at: at(-DAY), expires_at: at(3 * 3_600_000 + 60_000) },
  ];
  await open(gw, page);
  await expect(row(page, 'gone-on-gw').getByTestId('token-expired')).toHaveText('Expired');
  await expect(row(page, 'live-on-gw').getByTestId('token-expired')).toHaveCount(0);
  await expect(row(page, 'live-on-gw').getByTestId('token-expires')).toContainText('in 3 h');
});

test('without tokens the page says what they are for, links to the API guide and opens New token', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.tokens = [];
  await open(gw, page);
  const empty = page.getByTestId('empty-state');
  await expect(empty).toContainText('No API tokens yet. A token lets a script, a CI job or chaosctl use the gateway\'s API without your password.');
  const guide = empty.getByRole('link', { name: 'How tokens and scopes work' });
  await expect(guide).toHaveAttribute('href', 'https://github.com/Andste82/chaos-gateway/blob/main/docs/api-guide.md#tokens-and-scopes');
  await expect(guide).toHaveAttribute('target', '_blank');
  await expect(guide).toHaveAttribute('rel', 'noopener');
  await expect(page.getByTestId('new-token')).toBeEnabled();
  await expect(page.getByTestId('token-row')).toHaveCount(0);
  await empty.getByRole('button', { name: 'New token' }).click();
  const d = page.getByRole('dialog', { name: 'New token' });
  await expect(d.getByLabel('Name')).toHaveValue('');
  await expect(d.getByTestId('token-scope-overlays')).toBeChecked();
  await d.getByRole('button', { name: 'Cancel' }).click();
  await expect(d).toBeHidden();
});

test('while the list loads the page says so, and a list that cannot be loaded says so with Retry', async ({ page }) => {
  const gw = MockGateway.sample();
  let release!: () => void;
  gw.holding['/auth/tokens'] = new Promise<void>((r) => (release = r));
  await open(gw, page);
  await expect(page.getByRole('status').filter({ hasText: 'Loading the API tokens…' })).toBeVisible();
  await expect(page.getByTestId('empty-state')).toHaveCount(0);
  release();
  delete gw.holding['/auth/tokens'];
  await expect(row(page, 'ci-nightly')).toBeVisible();
  await expect(page.getByText('Loading the API tokens…')).toHaveCount(0);

  gw.failing['/auth/tokens'] = 500;
  await page.reload();
  const error = page.getByTestId('load-error').filter({ hasText: 'The API tokens are not loaded' });
  await expect(error).toBeVisible();
  // not "no tokens": the gateway did not say that
  await expect(page.getByTestId('empty-state')).toHaveCount(0);
  delete gw.failing['/auth/tokens'];
  await error.getByRole('button', { name: 'Try again' }).click();
  await expect(row(page, 'ci-nightly')).toBeVisible();
  await expect(page.getByTestId('load-error')).toHaveCount(0);
});

test('a session without the scope full is told it needs it, sees no list and cannot open New token', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.sessionScope = 'overlays';
  await open(gw, page);
  await expect(page.getByTestId('tokens-need-full')).toHaveText('Needs the scope full: this session cannot list, create or revoke tokens.');
  await expect(page.getByTestId('tokens-need-full')).toHaveAttribute('role', 'note');
  const create = page.getByTestId('new-token');
  await expect(create).toBeDisabled();
  await expect(create).toHaveAttribute('title', 'Needs the scope full: this session cannot list, create or revoke tokens.');
  await expect(page.getByTestId('token-row')).toHaveCount(0);
  await expect(page.getByTestId('load-error')).toHaveCount(0);
  // nothing is asked that the gateway would refuse with 403
  await page.waitForTimeout(300);
  expect(gw.requestsTo('GET', '/auth/tokens')).toHaveLength(0);
});

test('Revoke asks first, names the token with its id, scope and creation, says that new requests get 401 at once and that what it started keeps going; Cancel keeps it, Revoke deletes it', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  const ci = row(page, 'ci-nightly');
  await ci.getByRole('button', { name: 'Revoke ci-nightly (id 70000000)', exact: true }).click();
  const d = confirm(page);
  const what = d.getByTestId('token-revoke-what');
  await expect(what).toContainText(/Revoke ci-nightly \(id 70000000, scope overlays, created \d{4}-\d\d-\d\d \d\d:\d\d\)\?/);
  await expect(what).toContainText('Every new request of a script or CI job that uses it gets 401 at once');
  await expect(what).toContainText('an event stream it has open ends within 15 seconds');
  // revoking removes the credential only: the token's faults and runs stay, and the token cannot reset them any more
  await expect(what).toContainText(
    'What it started keeps going and it can no longer reset it itself: remove its faults on the Faults page, abort its runs and stop its captures.',
  );
  await expect(what).toContainText('This cannot be undone');
  await expect(what).not.toContainText('expired');

  await d.getByRole('button', { name: 'Cancel' }).click();
  await expect(d).toBeHidden();
  await expect(ci).toBeVisible();
  expect(gw.requestsTo('DELETE', `/auth/tokens/${CI}`)).toHaveLength(0);

  await page.getByRole('button', { name: '</> API' }).click();
  await ci.getByRole('button', { name: 'Revoke ci-nightly' }).click();
  await confirm(page).getByTestId('token-revoke-confirm').click();
  await expect(toast(page, 'ci-nightly (id 70000000) revoked')).toBeVisible();
  await expect(confirm(page)).toBeHidden();
  await expect(row(page, 'ci-nightly')).toHaveCount(0);
  await expect(row(page, 'grafana')).toBeVisible();
  const [del] = gw.requestsTo('DELETE', `/auth/tokens/${CI}`);
  expect(del.headers['x-csrf-token']).toBe('csrf-1');
  expect(gw.tokens.map((t) => t.name)).not.toContain('ci-nightly');
  const panel = page.getByTestId('api-panel');
  await expect(panel).toContainText('Last action: Revoke token');
  await expect(panel.getByTestId('api-call')).toContainText(`DELETE /api/v1/auth/tokens/${CI}`);
});

test('two tokens with the same name, scope and creation minute are told apart by their id on the button, in the question and in the toast', async ({ page }) => {
  const gw = MockGateway.sample();
  const at = new Date(Date.now() - DAY).toISOString();
  const A = 'a1b2c3d4-0000-4000-8000-000000000001';
  const B = 'e5f6a7b8-0000-4000-8000-000000000002';
  gw.tokens = [...gw.tokens, { id: A, name: 'ci', scope: 'overlays', created_at: at }, { id: B, name: 'ci', scope: 'overlays', created_at: at }];
  await open(gw, page);
  const list = page.getByTestId('token-list');
  await expect(list.getByRole('button', { name: 'Revoke ci (id a1b2c3d4)', exact: true })).toBeVisible();
  await list.getByRole('button', { name: 'Revoke ci (id e5f6a7b8)', exact: true }).click();
  await expect(confirm(page).getByTestId('token-revoke-what')).toContainText(/Revoke ci \(id e5f6a7b8, scope overlays, created /);
  await confirm(page).getByTestId('token-revoke-confirm').click();
  await expect(toast(page, 'ci (id e5f6a7b8) revoked')).toBeVisible();
  expect(gw.requestsTo('DELETE', `/auth/tokens/${B}`)).toHaveLength(1);
  expect(gw.requestsTo('DELETE', `/auth/tokens/${A}`)).toHaveLength(0);
  await expect(list.getByRole('button', { name: 'Revoke ci (id e5f6a7b8)', exact: true })).toHaveCount(0);
  await expect(list.getByRole('button', { name: 'Revoke ci (id a1b2c3d4)', exact: true })).toBeVisible();
});

test('revoking an expired token says it has expired already and removes it from the list', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await row(page, 'old-ci').getByRole('button', { name: 'Revoke old-ci' }).click();
  await expect(confirm(page).getByTestId('token-revoke-what')).toContainText('It has expired already; revoking removes it from the list.');
  await confirm(page).getByTestId('token-revoke-confirm').click();
  await expect(toast(page, 'old-ci (id 70000000) revoked')).toBeVisible();
  await expect(row(page, 'old-ci')).toHaveCount(0);
});

test('revoking a token that is gone already refreshes the list and says so', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await row(page, 'ci-nightly').getByRole('button', { name: 'Revoke ci-nightly' }).click();
  await expect(confirm(page)).toBeVisible();
  // revoked elsewhere (chaosctl, another browser) while the question is open
  gw.tokens = gw.tokens.filter((t) => t.id !== CI);
  const reads = gw.requestsTo('GET', '/auth/tokens').length;
  await confirm(page).getByTestId('token-revoke-confirm').click();
  await expect(toast(page, 'ci-nightly (id 70000000) was revoked already')).toBeVisible();
  await expect(toast(page, 'could not be revoked')).toHaveCount(0);
  await expect(confirm(page)).toBeHidden();
  await expect(row(page, 'ci-nightly')).toHaveCount(0);
  expect(gw.requestsTo('GET', '/auth/tokens').length).toBeGreaterThan(reads);
});

test('after a revoke by keyboard the focus is on Revoke of the row that took its place, and on New token once the list is empty, never on the page body', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await expect(row(page, 'ci-nightly')).toBeVisible();
  // the row the focus goes to is the next one in the list, else the one before
  const names = await page.locator('[data-testid="token-row"]').evaluateAll((rows) => rows.map((r) => (r as HTMLElement).dataset.name!));
  const at = names.indexOf('ci-nightly');
  const heir = names[at + 1] ?? names[at - 1]!;
  const focused = () => page.evaluate(() => (document.activeElement === document.body ? 'BODY' : (document.activeElement?.getAttribute('aria-label') ?? document.activeElement?.textContent?.trim())));

  await row(page, 'ci-nightly').getByRole('button', { name: 'Revoke ci-nightly' }).focus();
  await page.keyboard.press('Enter');
  await expect(confirm(page)).toBeVisible();
  await confirm(page).getByTestId('token-revoke-confirm').focus();
  await page.keyboard.press('Enter');
  await expect(row(page, 'ci-nightly')).toHaveCount(0);
  const heirRevoke = row(page, heir).getByRole('button', { name: `Revoke ${heir}` });
  await expect(heirRevoke).toBeFocused();
  // and it stays there: neither the closing confirmation nor a later render sends it to <body>
  await page.waitForTimeout(500);
  await expect(heirRevoke).toBeFocused();

  // the last token: the empty list's New token takes the focus
  gw.tokens = gw.tokens.filter((t) => t.name === heir);
  await page.reload();
  await expect(page.locator('[data-testid="token-row"]')).toHaveCount(1);
  await row(page, heir).getByRole('button', { name: `Revoke ${heir}` }).focus();
  await page.keyboard.press('Enter');
  await confirm(page).getByTestId('token-revoke-confirm').focus();
  await page.keyboard.press('Enter');
  await expect(page.getByTestId('new-token-empty')).toBeFocused();
  await page.waitForTimeout(500);
  expect(await focused()).toBe('New token');
});

test('a revoke the gateway fails says so and keeps the row', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.rejectTokenDelete = { status: 500, code: 'internal', detail: 'the token store could not be written' };
  await open(gw, page);
  await row(page, 'ci-nightly').getByRole('button', { name: 'Revoke ci-nightly' }).click();
  const reads = gw.requestsTo('GET', '/auth/tokens').length;
  await confirm(page).getByTestId('token-revoke-confirm').click();
  const failed = toast(page, 'ci-nightly (id 70000000) could not be revoked');
  await expect(failed).toBeVisible();
  await expect(failed).toContainText('the token store could not be written');
  await expect(confirm(page)).toBeHidden();
  // the list was read again, and the gateway still has the token
  await expect.poll(() => gw.requestsTo('GET', '/auth/tokens').length).toBeGreaterThan(reads);
  await expect(row(page, 'ci-nightly')).toBeVisible();
  await expect(row(page, 'ci-nightly').getByRole('button', { name: 'Revoke ci-nightly' })).toBeEnabled();
});

test('New token and Revoke are disabled while the gateway does not answer', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await expect(row(page, 'ci-nightly')).toBeVisible();
  gw.unreachable = true;
  await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
  await expect(page.getByTestId('banner-offline')).toBeVisible();
  // the last list stays, greyed out, and nothing can be changed
  await expect(row(page, 'ci-nightly')).toBeVisible();
  await expect(page.getByTestId('new-token')).toBeDisabled();
  for (const name of ['ci-nightly', 'grafana', 'old-ci']) await expect(row(page, name).getByRole('button', { name: `Revoke ${name}` })).toBeDisabled();

  gw.unreachable = false;
  await page.evaluate(() => (window as unknown as { __sse: { reopen: () => void } }).__sse.reopen());
  await expect(page.getByTestId('banner-offline')).toBeHidden();
  await expect(page.getByTestId('new-token')).toBeEnabled();
  await expect(row(page, 'ci-nightly').getByRole('button', { name: 'Revoke ci-nightly' })).toBeEnabled();
});

test('the API panel of the screen lists the token operations and that they need the scope full', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await page.getByRole('button', { name: '</> API' }).click();
  const calls = page.getByTestId('api-panel').getByTestId('api-call');
  await expect(calls.nth(0)).toContainText('GET /api/v1/auth/tokens');
  await expect(page.getByTestId('api-panel')).toContainText('all need the scope full');
  await expect(calls.nth(1)).toContainText('POST /api/v1/auth/tokens');
  await expect(calls.nth(2)).toContainText('DELETE /api/v1/auth/tokens/{id}');
});

// ---- New token and the one-time display

const form = (page: Page) => page.getByRole('dialog', { name: 'New token' });
const result = (page: Page, name: string) => page.getByRole('dialog', { name: `Token ${name}` });
const expires = (d: Locator, label: string) => d.getByRole('group', { name: 'Expires' }).getByRole('button', { name: label, exact: true });
const posts = (gw: MockGateway) => gw.requestsTo('POST', '/auth/tokens');

/** Opens New token from the page header, fills in the name and lets `choose` pick the rest. */
async function fill(page: Page, name: string, choose?: (d: Locator) => Promise<void>) {
  await page.getByTestId('new-token').click();
  const d = form(page);
  await expect(d.getByLabel('Name')).toBeVisible();
  await d.getByLabel('Name').fill(name);
  if (choose) await choose(d);
  return d;
}

/** Makes a token through the dialog and returns the request it sent; the value is then shown. */
async function create(page: Page, gw: MockGateway, name: string, choose?: (d: Locator) => Promise<void>): Promise<ApiTokenCreate> {
  const before = posts(gw).length;
  const d = await fill(page, name, choose);
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(result(page, name).getByTestId('token-value')).toHaveText(gw.lastTokenValue!);
  const sent = posts(gw);
  expect(sent).toHaveLength(before + 1);
  return sent.at(-1)!.body as ApiTokenCreate;
}

/** Where the value of the last token could still be in the page: the DOM, the URL and the browser's storages. */
async function traces(page: Page, value: string): Promise<string[]> {
  const where: string[] = [];
  if ((await page.content()).includes(value) || (await page.content()).includes('cgw_')) where.push('DOM');
  if (page.url().includes(value)) where.push('URL');
  const stores = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]));
  if (stores.includes(value) || stores.includes('cgw_')) where.push('storage');
  return where;
}

test('New token explains each scope, warns for overlays and full, and sends name, scope and the 90-day preset with the CSRF header', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  const d = await fill(page, '  ci-pipeline ');
  const scope = d.getByTestId('token-scope');
  await expect(scope).toContainText('Dashboards and monitoring: every read, the event stream and explain, including the download of captures not marked sensitive; changes nothing.');
  await expect(scope).toContainText('CI jobs and tests: faults, profiles, runs, captures and diagnostics; not the configuration.');
  await expect(scope).toContainText('Everything you can do: the configuration, tokens, the certificate, WireGuard key exports.');
  // overlays is the default, and its warning is there from the start
  await expect(d.getByTestId('token-scope-overlays')).toBeChecked();
  const warning = d.getByTestId('token-scope-warning');
  await expect(warning).toHaveText(/Not tied to one device: it can impair any target.*Treat it as a lab-wide credential\./);
  await expect(warning).toHaveAttribute('role', 'note');
  await d.getByTestId('token-scope-full').check();
  await expect(warning).toHaveText(/A full token can do everything the admin can.*Give CI the scope overlays unless it changes the configuration\./);
  await d.getByTestId('token-scope-read').check();
  await expect(warning).toHaveCount(0);
  await d.getByTestId('token-scope-overlays').check();

  await expect(expires(d, '90 days')).toHaveAttribute('aria-pressed', 'true');
  await expect(d.getByTestId('token-expiry-preview')).toHaveText(/^Expires about \d{4}-\d\d-\d\d \d\d:\d\d \(gateway time\)$/);
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(result(page, 'ci-pipeline')).toBeVisible();
  const [post] = posts(gw);
  expect(post.body).toEqual({ name: 'ci-pipeline', scope: 'overlays', expires_in: '2160h' });
  expect(post.headers['x-csrf-token']).toBe('csrf-1');
  expect(gw.tokens.find((t) => t.name === 'ci-pipeline')).toMatchObject({ scope: 'overlays' });
});

test('the expiry presets, Never and a custom duration in days become expires_in, and a custom duration that is none is refused under its field before anything is sent', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  const done = async (name: string) => {
    await result(page, name).getByRole('button', { name: 'Done' }).click();
    await expect(result(page, name)).toBeHidden();
  };
  expect(await create(page, gw, 't-30d', (d) => expires(d, '30 days').click())).toEqual({ name: 't-30d', scope: 'overlays', expires_in: '720h' });
  await done('t-30d');
  expect(await create(page, gw, 't-1y', (d) => expires(d, '1 year').click())).toEqual({ name: 't-1y', scope: 'overlays', expires_in: '8760h' });
  await done('t-1y');
  const never = await create(page, gw, 't-never', async (d) => {
    await expires(d, 'Never').click();
    await expect(d.getByTestId('token-expiry-preview')).toHaveText('Never expires; revoke it when it is no longer needed.');
  });
  // Never leaves the key out, never sends ""
  expect(never).toEqual({ name: 't-never', scope: 'overlays' });
  expect('expires_in' in never).toBe(false);
  await done('t-never');
  expect(
    await create(page, gw, 't-14d', async (d) => {
      await expires(d, 'Custom').click();
      await d.getByLabel('Expires in').fill('14d');
    }),
  ).toEqual({ name: 't-14d', scope: 'overlays', expires_in: '336h' });
  await done('t-14d');
  await expect(row(page, 't-never').getByTestId('token-expires')).toHaveText('never');
  await expect(row(page, 't-14d').getByTestId('token-expires')).toContainText(/in 1[34] d/);

  const sent = posts(gw).length;
  // a new form is quiet: neither the empty name nor the empty custom field is marked before it is typed into
  await page.getByTestId('new-token').click();
  const d = form(page);
  await expect(d.getByLabel('Name')).toHaveAttribute('aria-invalid', 'false');
  await expect(d.getByLabel('Name')).toHaveAccessibleDescription('Where it is used; names may repeat.');
  await expires(d, 'Custom').click();
  await expect(d.getByLabel('Expires in')).toHaveAttribute('aria-invalid', 'false');
  await expect(d.getByTestId('token-custom-error')).toHaveCount(0);
  await d.getByLabel('Name').fill('t-soon');
  await d.getByLabel('Expires in').fill('soon');
  await expect(d.getByTestId('token-custom-error')).toHaveText('Like 14d or 12h');
  await expect(d.getByLabel('Expires in')).toHaveAttribute('aria-invalid', 'true');
  // Create on a form with an error sends nothing and waits for a valid one
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(d.getByRole('button', { name: 'Create token' })).toBeDisabled();
  await d.getByLabel('Expires in').fill('3651d');
  await expect(d.getByTestId('token-custom-error')).toHaveText('At most 3650 days');
  await d.getByLabel('Name').fill('');
  await expect(d.getByText('A name is required')).toBeVisible();
  expect(posts(gw)).toHaveLength(sent);
});

test("the gateway's refusal appears under the field it names", async ({ page }) => {
  const gw = MockGateway.sample();
  gw.rejectToken = {
    errors: [
      { path: '/name', code: 'max_length', message: 'at most 64 characters (the gateway)' },
      { path: '/expires_in', code: 'pattern', message: 'a positive Go duration such as 720h' },
    ],
  };
  await open(gw, page);
  const d = await fill(page, 'refused');
  await d.getByRole('button', { name: 'Create token' }).click();
  const name = d.getByLabel('Name');
  await expect(name).toHaveAttribute('aria-invalid', 'true');
  await expect(name).toHaveAccessibleDescription('at most 64 characters (the gateway)');
  await expect(d.getByRole('group', { name: 'Expires' })).toHaveAccessibleDescription('a positive Go duration such as 720h');
  await expect(d.getByTestId('token-error')).toHaveText('The gateway refused the token; see the marked fields.');
  await expect(d.getByTestId('token-value')).toHaveCount(0);
  // an edit takes the gateway's messages away; the form is sent again as it is now
  await name.fill('refused-2');
  await expect(d.getByText('at most 64 characters (the gateway)')).toHaveCount(0);
  await expect(d.getByText('a positive Go duration such as 720h')).toHaveCount(0);
  await expect(d.getByTestId('token-error')).toHaveCount(0);
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(result(page, 'refused-2').getByTestId('token-value')).toHaveText(gw.lastTokenValue!);
});

test('a create the gateway fails says so under the form, keeps the form and refreshes the list', async ({ page }) => {
  const gw = MockGateway.sample();
  gw.rejectToken = { status: 500, code: 'internal', detail: 'the token store could not be written' };
  await open(gw, page);
  await expect(row(page, 'ci-nightly')).toBeVisible();
  const d = await fill(page, 'kept', (d) => d.getByTestId('token-scope-read').check());
  await expires(d, '1 year').click();
  const reads = gw.requestsTo('GET', '/auth/tokens').length;
  await d.getByRole('button', { name: 'Create token' }).click();
  const error = d.getByTestId('token-error');
  await expect(error).toContainText('the token store could not be written');
  await expect(error).toHaveAttribute('role', 'alert');
  // still the form, with what was filled in
  await expect(d.getByLabel('Name')).toHaveValue('kept');
  await expect(d.getByTestId('token-scope-read')).toBeChecked();
  await expect(expires(d, '1 year')).toHaveAttribute('aria-pressed', 'true');
  await expect(d.getByRole('button', { name: 'Create token' })).toBeEnabled();
  await expect.poll(() => gw.requestsTo('GET', '/auth/tokens').length).toBeGreaterThan(reads);
});

test('a create whose answer is lost says the token may exist without its value and how to get rid of it', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await expect(row(page, 'ci-nightly')).toBeVisible();
  // the request reaches the gateway, the answer never comes back
  await page.route('**/api/v1/auth/tokens', (route) => (route.request().method() === 'POST' ? route.abort('connectionreset') : route.fallback()));
  const d = await fill(page, 'lost');
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(d.getByTestId('token-error')).toContainText('If the gateway created it, it is in the list without its value: revoke it and make a new one.');
  await expect(d.getByTestId('token-value')).toHaveCount(0);
  await expect(d.getByLabel('Name')).toHaveValue('lost');
});

test('the token is shown once with ready-to-copy chaosctl and curl lines for this gateway and says this page is plain HTTP', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await create(page, gw, 'ci-snippets');
  const r = result(page, 'ci-snippets');
  const value = gw.lastTokenValue!;
  const origin = new URL(page.url()).origin;
  await expect(r.getByTestId('token-once')).toHaveText(
    'Copy the token now. The gateway keeps only its hash and cannot show it again; closing this dialog removes it from the page.',
  );
  await expect(r.getByTestId('token-value')).toHaveText(value);
  // the page runs on http://127.0.0.1: no fingerprint, and the certificate is not asked for
  await expect(r.getByTestId('token-env')).toHaveText(`export CHAOSGW_URL='${origin}' CHAOSGW_TOKEN='${value}'`);
  await expect(r.getByTestId('token-curl')).toHaveText('curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/auth/session"');
  await expect(r.getByTestId('token-curl')).not.toContainText('cgw_');
  await expect(r.getByTestId('token-hint-http')).toHaveText('This page uses plain HTTP: the token travels unencrypted. Prefer the https address with the fingerprint.');
  await expect(r.getByTestId('token-hint-url')).toContainText('CHAOSGW_URL is the address this browser used');
  await expect(r.getByTestId('token-hint-secret')).toContainText('CHAOSGW_TOKEN_FILE instead of CHAOSGW_TOKEN');
  await expect(r.getByTestId('token-hint-tls')).toHaveCount(0);
  expect(gw.requestsTo('GET', '/system/certificate')).toHaveLength(0);
  // the value is no input a password manager would offer to save
  await expect(r.locator('input')).toHaveCount(0);
});

test('Copy token, Copy for chaosctl and Copy curl put exactly their text into the clipboard', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await create(page, gw, 'ci-copy');
  const r = result(page, 'ci-copy');
  for (const [label, id] of [
    ['Copy token', 'token-value'],
    ['Copy for chaosctl', 'token-env'],
    ['Copy curl', 'token-curl'],
  ] as const) {
    await writeSentinel(page);
    await r.getByRole('button', { name: label }).click();
    await expect(r.getByRole('button', { name: 'Copied', exact: true })).toBeVisible();
    expect(await readClipboard(page)).toBe(await r.getByTestId(id).textContent());
    // after two seconds the button reads as before
    await expect(r.getByRole('button', { name: label })).toBeVisible({ timeout: 5_000 });
  }
  expect(await readClipboard(page)).not.toContain('cgw_');
  await expect(r.getByTestId('token-copy-failed')).toHaveCount(0);
});

test('over plain HTTP the copy falls back inside the dialog', async ({ page }) => {
  const gw = MockGateway.sample();
  await writeSentinel(page);
  await openOverPlainHttp(page, '/tokens', gw, 'API tokens');
  await create(page, gw, 'ci-http');
  const r = result(page, 'ci-http');
  await expect(r.getByTestId('token-env')).toHaveText(`export CHAOSGW_URL='http://gateway.lan' CHAOSGW_TOKEN='${gw.lastTokenValue}'`);
  await r.getByRole('button', { name: 'Copy token' }).click();
  await expect(r.getByRole('button', { name: 'Copied', exact: true })).toBeVisible();
  await expect(r.getByRole('button', { name: 'Copied', exact: true })).toBeFocused();
  await expect(r.locator('textarea')).toHaveCount(0);
  expect(await readClipboard(page)).toBe(gw.lastTokenValue);
  await r.getByRole('button', { name: 'Copy for chaosctl' }).click();
  await expect(r.getByTestId('token-copy-env')).toHaveText('Copied');
  expect(await readClipboard(page)).toBe(await r.getByTestId('token-env').textContent());
});

test('a copy that fails selects the text for Ctrl+C, says so, and Ctrl+C copies exactly the snippet', async ({ page }) => {
  const gw = MockGateway.sample();
  await cannotCopy(page);
  await open(gw, page);
  await create(page, gw, 'ci-ctrlc');
  const r = result(page, 'ci-ctrlc');
  const env = `export CHAOSGW_URL='${new URL(page.url()).origin}' CHAOSGW_TOKEN='${gw.lastTokenValue}'`;
  for (const [label, text] of [
    ['Copy token', gw.lastTokenValue!],
    ['Copy for chaosctl', env],
    ['Copy curl', 'curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/auth/session"'],
  ] as const) {
    await r.getByRole('button', { name: label }).click();
    const failed = r.getByTestId('token-copy-failed');
    await expect(failed).toHaveText('Copying failed: the text is selected, copy it with Ctrl+C.');
    await expect(failed).toHaveAttribute('role', 'alert');
    expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(text);
    // exactly the text, without a stray newline
    expect(await ctrlC(page)).toBe(text);
  }
});

test('after Done the value is gone: not in the page, the URL, local or session storage or the console; the new row shows the token without it, and New token opens an empty form', async ({ page }) => {
  const gw = MockGateway.sample();
  const console: string[] = [];
  page.on('console', (m) => console.push(m.text()));
  await open(gw, page);
  for (const close of ['Done', 'Escape', 'the X'] as const) {
    const name = `gone-${close.replace(/\W/g, '').toLowerCase()}`;
    await create(page, gw, name, (d) => d.getByTestId('token-scope-read').check());
    const value = gw.lastTokenValue!;
    const r = result(page, name);
    if (close === 'Done') await r.getByRole('button', { name: 'Done' }).click();
    else if (close === 'Escape') await page.keyboard.press('Escape');
    else await r.getByRole('button', { name: 'Close' }).click();
    await expect(r).toBeHidden();
    expect(await traces(page, value), close).toEqual([]);
    // the list shows the new token, from the gateway, without its value
    const added = row(page, name);
    await expect(added.getByTestId('token-scope')).toHaveText('read');
    await expect(added.getByTestId('token-last-used')).toHaveText('never');
    await expect(added).not.toContainText('cgw_');
    // the focus is back on the button that opened the dialog
    await expect(page.getByTestId('new-token')).toBeFocused();
  }
  expect(console.join('\n')).not.toContain('cgw_');

  await page.getByTestId('new-token').click();
  const d = form(page);
  await expect(d.getByLabel('Name')).toHaveValue('');
  await expect(d.getByTestId('token-scope-overlays')).toBeChecked();
  await expect(expires(d, '90 days')).toHaveAttribute('aria-pressed', 'true');
  await expect(d.getByTestId('token-value')).toHaveCount(0);
});

test('a click outside the dialog does not throw the shown value away', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await create(page, gw, 'ci-outside');
  const r = result(page, 'ci-outside');
  await page.mouse.click(8, 8);
  await page.mouse.click(8, (page.viewportSize()?.height ?? 600) - 8);
  await expect(r).toBeVisible();
  await expect(r.getByTestId('token-value')).toHaveText(gw.lastTokenValue!);
  await r.getByRole('button', { name: 'Done' }).click();
  await expect(r).toBeHidden();
});

test('a session that ends while the value is shown takes it away, and the next login shows no trace of it', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  await create(page, gw, 'ci-ended');
  const value = gw.lastTokenValue!;
  // the session expired on the gateway; the next request the page sends gets 401
  gw.loggedIn = false;
  await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
  await expect(page).toHaveURL(/\/login\?next=(%2F|\/)tokens$/);
  await expect(page.getByRole('dialog')).toHaveCount(0);
  expect(await traces(page, value)).toEqual([]);

  await page.getByLabel('Password').fill(gw.password);
  await page.getByRole('button', { name: 'Log in' }).click();
  await expect(page).toHaveURL(/\/tokens$/);
  await expect(row(page, 'ci-ended')).toBeVisible();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  expect(await traces(page, value)).toEqual([]);
  await page.getByTestId('new-token').click();
  await expect(form(page).getByLabel('Name')).toHaveValue('');
  await expect(form(page).getByTestId('token-value')).toHaveCount(0);
});

test('the dialog cannot be closed while the gateway creates the token, and the page cannot be left', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page, '/');
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'API tokens' }).click();
  await expect(page).toHaveURL(/\/tokens$/);
  let release!: () => void;
  gw.holding['POST /auth/tokens'] = new Promise<void>((r) => (release = r));
  const d = await fill(page, 'ci-slow');
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(d.getByRole('button', { name: 'Creating…' })).toBeDisabled();
  await expect(d.getByRole('button', { name: 'Cancel' })).toBeDisabled();
  await expect(d.getByRole('button', { name: 'Close' })).toBeDisabled();
  await page.keyboard.press('Escape');
  await page.mouse.click(8, 8);
  await expect(d).toBeVisible();
  // Back and an in-app link wait for the answer (the link behind the modal dialog, hidden from the user and from
  // assistive technology while it is open, is clicked from script)
  await page.goBack();
  await expect(page).toHaveURL(/\/tokens$/);
  await page.locator('nav a[href="/devices"]').dispatchEvent('click');
  await page.waitForTimeout(300);
  await expect(page).toHaveURL(/\/tokens$/);
  await expect(d).toBeVisible();

  release();
  delete gw.holding['POST /auth/tokens'];
  await expect(result(page, 'ci-slow').getByTestId('token-value')).toHaveText(/^cgw_/);
  expect(await result(page, 'ci-slow').getByTestId('token-value').textContent()).toBe(gw.lastTokenValue);
  await result(page, 'ci-slow').getByRole('button', { name: 'Done' }).click();
  // the page can be left again
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Devices' }).click();
  await expect(page).toHaveURL(/\/devices$/);
});

test('a session that ends while the gateway creates the token leaves the page for the login, and the late answer changes nothing', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  let release!: () => void;
  gw.holding['POST /auth/tokens'] = new Promise<void>((r) => (release = r));
  const d = await fill(page, 'ci-ending');
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(d.getByRole('button', { name: 'Creating…' })).toBeDisabled();
  // the session expired on the gateway while the create is held: the route guard lets the redirect to the login through
  gw.loggedIn = false;
  await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
  await expect(page).toHaveURL(/\/login\?next=(%2F|\/)tokens$/);
  await expect(page.getByRole('dialog')).toHaveCount(0);

  // the held request is answered with 401 as well: no token, no toast, the login stays
  release();
  delete gw.holding['POST /auth/tokens'];
  await page.waitForTimeout(300);
  expect(gw.lastTokenValue).toBeUndefined();
  await expect(toast(page, 'was created, but its value was not shown')).toHaveCount(0);
  await expect(page).toHaveURL(/\/login\?next=(%2F|\/)tokens$/);
});

test('a create on a gateway that stops answering is given up: the dialog says the token may exist without its value and neither it nor the page stays locked', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  let release!: () => void;
  gw.holding['POST /auth/tokens'] = new Promise<void>((r) => (release = r));
  const d = await fill(page, 'ci-dead');
  await d.getByRole('button', { name: 'Create token' }).click();
  await expect(d.getByRole('button', { name: 'Creating…' })).toBeDisabled();
  // the connection went dead without a reset: the POST would hang until the browser gives up, the health reads fail
  gw.unreachable = true;
  await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
  await expect(page.getByTestId('banner-offline')).toBeVisible();
  await expect(d.getByTestId('token-error')).toContainText('If the gateway created it, it is in the list without its value: revoke it and make a new one.');
  await expect(d.getByRole('button', { name: 'Create token' })).toBeDisabled();
  await expect(d.getByRole('button', { name: 'Cancel' })).toBeEnabled();
  await d.getByRole('button', { name: 'Cancel' }).click();
  await expect(d).toBeHidden();
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Devices' }).click();
  await expect(page).toHaveURL(/\/devices$/);

  // an answer the gateway still sends is not taken: the request was given up
  release();
  delete gw.holding['POST /auth/tokens'];
  await page.waitForTimeout(300);
  await expect(page.getByRole('dialog')).toHaveCount(0);
  if (gw.lastTokenValue) expect(await traces(page, gw.lastTokenValue)).toEqual([]);
});

test('after Create token the focus is on Copy token, which is described by the one-time warning', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page);
  const d = await fill(page, 'ci-keys');
  await d.getByLabel('Name').press('Enter');
  const r = result(page, 'ci-keys');
  await expect(r.getByTestId('token-value')).toHaveText(gw.lastTokenValue!);
  const copy = r.getByRole('button', { name: 'Copy token' });
  await expect(copy).toBeFocused();
  await expect(copy).toHaveAccessibleDescription(/^Copy the token now\. The gateway keeps only its hash and cannot show it again/);
  // it stays there, not taken away to the dialog by the removal of the form
  await page.waitForTimeout(200);
  await expect(copy).toBeFocused();
});

test('the API panel links to the API tokens page instead of naming the POST request, and shows the draft only while the form is open', async ({ page }) => {
  const gw = MockGateway.sample();
  await open(gw, page, '/devices');
  await page.getByRole('button', { name: '</> API' }).click();
  const panel = page.getByTestId('api-panel');
  await expect(panel).toContainText('This screen: the devices');
  await expect(panel).toContainText('Authenticate with an API token (Authorization: Bearer …); make one on the API tokens page.');
  await expect(panel).not.toContainText('auth/tokens');
  await panel.getByTestId('api-panel-tokens').click();
  await expect(page).toHaveURL(/\/tokens$/);
  await expect(page.getByRole('heading', { name: 'API tokens', level: 1 })).toBeVisible();

  // the draft of New token is in the panel while the form is open, and gone after Cancel
  await expect(panel).toContainText('This screen: the API tokens');
  const d = await fill(page, 'ci-panel');
  await expect(panel).toContainText('This dialog: New token');
  await expect(panel.getByTestId('api-call')).toContainText('POST /api/v1/auth/tokens');
  await expect(panel.getByTestId('api-call')).toContainText('"name": "ci-panel"');
  await d.getByRole('button', { name: 'Cancel' }).click();
  await expect(d).toBeHidden();
  await expect(panel).toContainText('This screen: the API tokens');
  await expect(panel).not.toContainText('ci-panel');

  // after the create the panel shows the request as the last action, never the value, also once the dialog is done
  await create(page, gw, 'ci-panel');
  await expect(panel).not.toContainText('This dialog');
  await expect(panel).toContainText('Last action: New token');
  await expect(panel.getByTestId('api-call')).toContainText('"name": "ci-panel"');
  await expect(panel).not.toContainText('cgw_');
  await result(page, 'ci-panel').getByRole('button', { name: 'Done' }).click();
  await expect(result(page, 'ci-panel')).toBeHidden();
  await expect(panel).toContainText('Last action: New token');
  await expect(panel).not.toContainText('cgw_');
});
