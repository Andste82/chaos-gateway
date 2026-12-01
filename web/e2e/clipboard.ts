import { expect, test, type Page } from '@playwright/test';
import { MockGateway, withNetworks } from './mock';

// The clipboard in the mocked Playwright tests (#167, #169): read and preset the browser's clipboard, open the app
// over plain HTTP where there is no navigator.clipboard, take every way of copying away, and press Ctrl+C on the text
// a failed copy selected. Shared by the WireGuard export dialogs (networks.spec.ts) and the API token display
// (tokens.spec.ts).

/**
 * The clipboard of the browser, read from a page of the app's own origin (127.0.0.1 is a secure context),
 * which needs the clipboard-read permission. The clipboard is the browser's, so this also reads what a page
 * of another origin, one without navigator.clipboard, put there.
 */
export async function readClipboard(page: Page): Promise<string> {
  const origin = new URL(test.info().project.use.baseURL!).origin;
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin });
  const reader = await page.context().newPage();
  await reader.route(`${origin}/clipboard-reader`, (r) => r.fulfill({ contentType: 'text/html', body: '<!doctype html><title>reader</title>' }));
  await reader.goto(`${origin}/clipboard-reader`);
  const text = await reader.evaluate(() => navigator.clipboard.readText());
  await reader.close();
  return text;
}

/** Puts a sentinel into the clipboard, so a copy that did nothing cannot pass for one that copied. */
export async function writeSentinel(page: Page) {
  const origin = new URL(test.info().project.use.baseURL!).origin;
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin });
  const writer = await page.context().newPage();
  await writer.route(`${origin}/clipboard-writer`, (r) => r.fulfill({ contentType: 'text/html', body: '<!doctype html><title>writer</title>' }));
  await writer.goto(`${origin}/clipboard-writer`);
  await writer.evaluate(() => navigator.clipboard.writeText('sentinel: nothing copied yet'));
  await writer.close();
}

/**
 * Opens the app as a gateway on the management network is often opened: over plain HTTP under a name
 * that is no secure context, where the browser offers no navigator.clipboard. Every request to
 * gateway.lan is answered from the preview server (any scheme, in case the browser first tries
 * https:// for the typed http:// URL), the API by the mock, whose route comes later and so goes first.
 */
export async function openOverPlainHttp(page: Page, path: string, gw = withNetworks(MockGateway.sample()), heading = 'Networks') {
  const origin = new URL(test.info().project.use.baseURL!).origin;
  await page.route('*://gateway.lan/**', async (route) => {
    const u = new URL(route.request().url());
    route.fulfill({ response: await route.fetch({ url: `${origin}${u.pathname}${u.search}` }) });
  });
  await gw.install(page);
  await page.goto(`http://gateway.lan${path}`);
  await expect(page.getByRole('heading', { name: heading, exact: true })).toBeVisible({ timeout: 15_000 });
  expect(page.url()).toMatch(/^http:\/\/gateway\.lan\//);
  expect(await page.evaluate(() => ({ secure: window.isSecureContext, clipboard: navigator.clipboard === undefined }))).toEqual({ secure: false, clipboard: true });
  return gw;
}

/**
 * Presses Ctrl+C on the text a failed copy selected, as the dialog asks the user to, and returns what the clipboard
 * then holds. The browser copies a selection as it renders it, which drops the newline that ends the last line of a
 * <pre>; the dialog's copy handler must keep it, so the clipboard is compared, not the selection.
 */
export async function ctrlC(page: Page): Promise<string> {
  await writeSentinel(page);
  await page.bringToFront();
  await page.keyboard.press('ControlOrMeta+C');
  return readClipboard(page);
}

/** Takes the clipboard API away and makes execCommand('copy') fail: a browser that cannot copy at all. */
export async function cannotCopy(page: Page) {
  await page.addInitScript(() => {
    Object.defineProperty(Navigator.prototype, 'clipboard', { configurable: true, get: () => undefined });
    document.execCommand = () => false;
  });
}
