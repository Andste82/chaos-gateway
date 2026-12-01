import { spawnSync } from 'node:child_process';
import { expect, test, type APIRequestContext, type Page } from '@playwright/test';

// Issue #169 against the real stack: an API token made on the API tokens page works at once with the real chaosctl,
// run with the export line exactly as the dialog shows it, and with the API; once revoked in the UI, chaosctl and the
// API get 401. The Go test TestAnAPITokenMadeInTheBrowserWorksWithChaosctlAtOnceAndGets401OnceRevoked starts the
// gateway with the built web app, builds chaosctl and passes its path as CHAOSCTL; afterwards it checks that the
// gateway has no token named browser-check and that the audit has its token.create and token.delete. Rows are found
// by the token's name, never by their position.
const env = (name: string): string => {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is not set`);
  return v;
};
const NAME = 'browser-check';

/** Runs the dialog's export line in front of `chaosctl overlay list`, with an environment of PATH, HOME and CHAOSCTL only. */
function chaosctlWith(exportLine: string) {
  return spawnSync('sh', ['-c', `${exportLine}\n"$CHAOSCTL" overlay list`], {
    encoding: 'utf8',
    env: { PATH: process.env.PATH ?? '/usr/bin:/bin', HOME: process.env.HOME ?? '/tmp', CHAOSCTL: env('CHAOSCTL') },
  });
}

const session = (request: APIRequestContext, value: string) => request.get('/api/v1/auth/session', { headers: { Authorization: `Bearer ${value}` } });

const row = (page: Page) => page.locator(`[data-testid="token-row"][data-name="${NAME}"]`);

test('an API token made in the browser works with chaosctl and the API at once, and once revoked in the browser both get 401', async ({ page, request }) => {
  // 1. log in on the way to the API tokens page
  await page.goto('/tokens');
  await expect(page).toHaveURL(/\/login/);
  await page.getByLabel('Password').fill(env('CHAOSGW_ADMIN_PASSWORD'));
  await page.getByRole('button', { name: 'Log in' }).click();
  await expect(page.getByRole('heading', { name: 'API tokens', level: 1 })).toBeVisible();

  // 2. New token: the scope read, never expires
  await page.getByTestId('new-token').click();
  const form = page.getByRole('dialog', { name: 'New token' });
  await form.getByLabel('Name').fill(NAME);
  await form.getByTestId('token-scope-read').check();
  await form.getByRole('group', { name: 'Expires' }).getByRole('button', { name: 'Never', exact: true }).click();
  await expect(form.getByTestId('token-expiry-preview')).toHaveText('Never expires; revoke it when it is no longer needed.');
  await form.getByRole('button', { name: 'Create token' }).click();

  // 3. the value, once, with the export line for chaosctl
  const result = page.getByRole('dialog', { name: `Token ${NAME}` });
  const value = (await result.getByTestId('token-value').textContent())?.trim() ?? '';
  expect(value).toMatch(/^cgw_\S+$/);
  const exportLine = (await result.getByTestId('token-env').textContent())?.trim() ?? '';
  expect(exportLine).toContain(`CHAOSGW_TOKEN='${value}'`);

  // 4. the real chaosctl with exactly that line
  const before = chaosctlWith(exportLine);
  expect(before.status, `chaosctl before the revoke:\n${before.stdout}\n${before.stderr}`).toBe(0);
  expect(before.stdout).toMatch(/^ID\s+KIND\s+OWNER\s+EXPIRES/);

  // 5. the API knows the token by its name and scope
  const s = await session(request, value);
  expect(s.status()).toBe(200);
  expect(await s.json()).toMatchObject({ kind: 'token', scope: 'read', token: { name: NAME } });

  // 6. Done: the value is gone from the page, the row is listed without it
  await result.getByRole('button', { name: 'Done' }).click();
  await expect(result).toBeHidden();
  await expect(row(page)).toBeVisible();
  await expect(row(page).getByTestId('token-scope')).toHaveText('read');
  expect(await page.content()).not.toContain(value);

  // 7. Revoke in the UI
  await row(page).getByRole('button', { name: `Revoke ${NAME}` }).click();
  const confirm = page.getByRole('dialog', { name: 'Revoke token' });
  await expect(confirm.getByTestId('token-revoke-what')).toContainText(NAME);
  await confirm.getByTestId('token-revoke-confirm').click();
  await expect(confirm).toBeHidden();
  await expect(row(page)).toHaveCount(0);

  // 8. its next request gets 401, from chaosctl and from the API
  const after = chaosctlWith(exportLine);
  expect(after.status, `chaosctl after the revoke:\n${after.stdout}\n${after.stderr}`).toBe(2);
  expect(after.stderr).toContain('401');
  expect((await session(request, value)).status()).toBe(401);
});
