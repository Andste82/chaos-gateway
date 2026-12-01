// The one-time display over https (issue #169), the way a gateway is normally reached: on its own self-signed
// certificate the export line pins the fingerprint of GET /system/certificate, without which chaosctl refuses the
// gateway; on an installed certificate it pins nothing, and over http the certificate is not asked for. The pure
// lines are pinned in src/lib/tokens.test.ts; this checks that the component asks for the certificate and puts its
// answer into them. TestTheChaosctlLineOfTheTokenDialogPinsTheSelfSignedCertificateOverHTTPS runs such a line with
// the real chaosctl against the API over TLS.
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query';
import { flushPromises, mount } from '@vue/test-utils';
import { createPinia, setActivePinia } from 'pinia';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import TokenResult from './TokenResult.vue';

const VALUE = 'cgw_unitTestValue0123456789abcdefghijkl';
const FP = 'ab'.repeat(32);

let certificate: Record<string, unknown>;
let asked: string[];

beforeEach(() => {
  setActivePinia(createPinia());
  asked = [];
  certificate = { source: 'own', self_signed: true, fingerprint_sha256: FP };
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      asked.push(url);
      if (url.startsWith('/api/v1/system/certificate'))
        return new Response(JSON.stringify(certificate), { status: 200, headers: { 'Content-Type': 'application/json', Date: new Date().toUTCString() } });
      return new Response(JSON.stringify({ code: 'not_found', status: 404 }), { status: 404, headers: { 'Content-Type': 'application/json' } });
    }),
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
});

async function mountResult(origin: string) {
  const w = mount(TokenResult, {
    props: { value: VALUE, name: 'ci-nightly', scope: 'overlays', origin },
    global: { plugins: [createPinia(), [VueQueryPlugin, { queryClient: new QueryClient({ defaultOptions: { queries: { retry: false } } }) }]] },
  });
  await flushPromises();
  return w;
}

const text = (w: Awaited<ReturnType<typeof mountResult>>, id: string) => w.find(`[data-testid="${id}"]`).text();

it("over https on the gateway's own self-signed certificate the export line pins its fingerprint, and the hint is about curl", async () => {
  const w = await mountResult('https://gw.lab:8443');
  expect(asked).toEqual(['/api/v1/system/certificate']);
  expect(text(w, 'token-env')).toBe(`export CHAOSGW_URL='https://gw.lab:8443' CHAOSGW_TOKEN='${VALUE}' CHAOSGW_FINGERPRINT='${FP}'`);
  expect(text(w, 'token-hint-tls')).toContain('curl needs --cacert');
  expect(w.find('[data-testid="token-hint-http"]').exists()).toBe(false);
  w.unmount();
});

it('over https on an installed certificate nothing is pinned, and the hint says how chaosctl can trust it', async () => {
  certificate = { source: 'installed', self_signed: false, fingerprint_sha256: FP };
  const w = await mountResult('https://gw.lab:8443');
  expect(asked).toEqual(['/api/v1/system/certificate']);
  expect(text(w, 'token-env')).toBe(`export CHAOSGW_URL='https://gw.lab:8443' CHAOSGW_TOKEN='${VALUE}'`);
  expect(text(w, 'token-hint-tls')).toContain('--ca-cert FILE or CHAOSGW_FINGERPRINT');
  w.unmount();
});

it('over http the certificate is not asked for and nothing is pinned', async () => {
  const w = await mountResult('http://gateway.lan');
  expect(asked).toEqual([]);
  expect(text(w, 'token-env')).toBe(`export CHAOSGW_URL='http://gateway.lan' CHAOSGW_TOKEN='${VALUE}'`);
  expect(w.find('[data-testid="token-hint-http"]').exists()).toBe(true);
  w.unmount();
});
