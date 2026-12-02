import { expect, test, type Page } from '@playwright/test';
import { ESP32, MockGateway, manyDevices, manyTokens, withForwards, withNetworks, withProbes, withRules, withScenarios } from './mock';

// Issue #165: a page has one vertical scrollbar, the one of <main>. No view scrolls a part of the
// page on its own, and the document itself does not scroll (an absolutely positioned element of a
// page used to be laid out in the document and made it scroll too) — on a desktop window and a
// phone-sized one, with a long list, a banner and the bar of unapplied changes.

/** The elements that scroll (data-testid or tag) or cut off their content, "document" when the document scrolls. */
function scrollers(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const doc = document.scrollingElement!;
    if (doc.scrollHeight > doc.clientHeight || doc.scrollWidth > doc.clientWidth) out.push('document');
    for (const el of document.querySelectorAll<HTMLElement>('body *')) {
      if (el.closest('nav') || el.closest('[role="dialog"]')) continue;
      const s = getComputedStyle(el);
      const name = el.dataset.testid ?? el.tagName.toLowerCase();
      if (['auto', 'scroll'].includes(s.overflowY) && el.scrollHeight > el.clientHeight + 1) out.push(name);
      // nothing is cut off at the bottom where no scrollbar reaches it
      if (['hidden', 'clip'].includes(s.overflowY) && el.clientHeight > 50 && el.scrollHeight > el.clientHeight + 1) out.push(`clipped ${name}`);
    }
    return out;
  });
}

async function expectOneScrollbar(page: Page, where: string) {
  // the page has rendered (lazy view, queries) before it is measured
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
  await expect(page.getByText(/^Loading/)).toHaveCount(0);
  // and again a moment later, when what loads after the first data (charts, other queries) is there
  for (const wait of [0, 500]) {
    await page.waitForTimeout(wait);
    const found = await scrollers(page);
    expect(
      found.filter((s) => s !== 'page'),
      `${where}: ${found.join(', ')}`,
    ).toEqual([]);
  }
}

const nav = ['Overview', 'Devices', 'Flows', 'Networks', 'Access rules', 'Faults', 'Profiles', 'Scenarios', 'Captures', 'Interception', 'Diagnostics', 'API tokens'];
const direct = [`/devices/${ESP32}`, '/networks/routing', '/linux'];

for (const [width, height] of [
  [1280, 800],
  [390, 844],
]) {
  test(`one vertical scrollbar on every page at ${width}×${height} (issue #165)`, async ({ page }) => {
    const gw = withProbes(withForwards(withScenarios(withNetworks(withRules(MockGateway.sample())))));
    gw.devices = [...gw.devices, ...manyDevices(80)];
    // the API tokens page with a long list (#169)
    gw.tokens = [...gw.tokens, ...manyTokens(60)];
    gw.state = { ...gw.state, safe_mode: true, safe_mode_reason: 'revision 42 failed to apply' };
    await page.setViewportSize({ width, height });
    await gw.install(page);

    for (const path of direct) {
      await page.goto(path);
      await expect(page.getByTestId('banner-safe-mode')).toBeVisible();
      await expectOneScrollbar(page, path);
    }

    // a change in the draft, kept while the app navigates
    await page.goto('/rules');
    const ruleSwitch = page.getByRole('switch', { name: 'Enable rule no-dot' });
    await ruleSwitch.click();
    await expect(ruleSwitch).toHaveAttribute('aria-checked', 'false');
    await expect(page.getByTestId('unapplied-bar')).toBeVisible();
    for (const label of nav) {
      await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: label, exact: true }).click();
      await expect(page.getByTestId('unapplied-bar')).toBeVisible();
      await expectOneScrollbar(page, label);
    }

    // the long device list scrolls with the page, its head stays at the top edge of the page, and a
    // control of a row that gets the focus scrolls into view below the head, not under it
    await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Devices', exact: true }).click();
    await expect(page.getByTestId('device-row')).toHaveCount(gw.devices.length);
    const main = page.getByTestId('page');
    await main.evaluate((el) => el.scrollTo(0, el.scrollHeight));
    await expect(page.getByTestId('device-row').last()).toBeInViewport();
    const head = page.getByRole('row').filter({ has: page.getByRole('columnheader', { name: 'Name' }) });
    const top = (await main.boundingBox())!.y;
    await expect.poll(async () => (await head.boundingBox())!.y).toBeCloseTo(top, 0);
    // as the keyboard does it (Shift+Tab up the list): scrolled only as far as needed, so to the top
    const link = page.getByTestId('device-name').nth(10);
    await link.evaluate((el) => el.scrollIntoView({ block: 'nearest' }));
    const headBottom = (await head.boundingBox())!.y + (await head.boundingBox())!.height;
    await expect.poll(async () => (await link.boundingBox())!.y).toBeGreaterThanOrEqual(headBottom);

    // issue #172: on a laptop window the list fits the page, with its actions in view; MAC and Traffic wait for a
    // wider window (they are on the device's page). On a phone the list scrolls sideways as a whole: its actions are
    // not pinned, which would cover every row of a page narrower than they are
    await main.evaluate((el) => el.scrollTo(0, 0));
    const esp = page.getByTestId('device-row').filter({ hasText: 'ESP32-42' });
    if (width >= 1280) {
      expect(await main.evaluate((el) => el.scrollWidth - el.clientWidth), 'sideways scroll of the page').toBeLessThanOrEqual(1);
      await expect(page.getByRole('columnheader', { name: 'MAC' })).toBeHidden();
      await expect(esp.getByRole('button', { name: 'Edit ESP32-42', exact: true })).toBeInViewport({ ratio: 1 });
      await expect(esp.getByRole('button', { name: 'Remove ESP32-42 from the configuration' })).toBeInViewport({ ratio: 1 });
    } else {
      // the page above the list is tall on a phone: the row is scrolled to, and nothing pinned covers its name
      await esp.getByTestId('device-name').scrollIntoViewIfNeeded();
      await expect(esp.getByTestId('device-name')).toBeInViewport();
      expect(await esp.getByRole('cell').last().evaluate((el) => getComputedStyle(el).position), 'actions on a phone').toBe('static');
    }

    // the offline banner too takes height from the page, not from the window
    gw.unreachable = true;
    await page.evaluate(() => (window as unknown as { __sse: { fail: () => void } }).__sse.fail());
    await expect(page.getByTestId('banner-offline')).toBeVisible();
    await expectOneScrollbar(page, 'Devices offline');
  });
}

// issue #172: MAC and Traffic are listed from a window of 1480 px, where all eight columns fit, and left out below it
test('the device list shows MAC and Traffic from a window of 1480 px on, and fits the page on both sides of it (issue #172)', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  const main = page.getByTestId('page');
  for (const [width, shown] of [
    [1479, false],
    [1480, true],
  ] as const) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto('/devices');
    await expect(page.getByTestId('device-row').first()).toBeVisible();
    for (const name of ['MAC', 'Traffic ↑ / ↓']) {
      await expect(page.getByRole('columnheader', { name }), `${name} at ${width}`).toBeVisible({ visible: shown });
    }
    expect(await main.evaluate((el) => el.scrollWidth - el.clientWidth), `sideways scroll at ${width}`).toBeLessThanOrEqual(1);
  }
});

// issue #172: where even the six columns do not fit (a narrow desktop window), the page scrolls sideways and the
// actions stay at its right edge, beside the other columns and not over them
test('on a narrow window the actions of the device list stay at the right edge of the page, beside the name (issue #172)', async ({ page }) => {
  const gw = MockGateway.sample();
  await gw.install(page);
  await page.setViewportSize({ width: 800, height: 900 });
  await page.goto('/devices');
  const main = page.getByTestId('page');
  const esp = page.getByTestId('device-row').filter({ hasText: 'ESP32-42' });
  const edit = esp.getByRole('button', { name: 'Edit ESP32-42', exact: true });
  const remove = esp.getByRole('button', { name: 'Remove ESP32-42 from the configuration' });
  expect(await main.evaluate((el) => el.scrollWidth - el.clientWidth), 'the list is wider than the page').toBeGreaterThan(0);
  for (const left of [0, 10_000]) {
    await main.evaluate((el, x) => el.scrollTo(x, 0), left);
    const box = (await main.boundingBox())!;
    for (const button of [edit, remove]) {
      const b = (await button.boundingBox())!;
      expect(b.x + b.width, `right edge of a button, scrolled to ${left}`).toBeLessThanOrEqual(box.x + box.width);
    }
  }
  await main.evaluate((el) => el.scrollTo(0, 0));
  const name = (await esp.getByTestId('device-name').boundingBox())!;
  const actions = (await esp.getByRole('cell').last().boundingBox())!;
  expect(name.x + name.width, 'the name is not under the actions').toBeLessThanOrEqual(actions.x);
});
