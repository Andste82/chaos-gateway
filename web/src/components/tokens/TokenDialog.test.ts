// New token and its one-time display (issue #169). The value of a token is shown once: after the dialog closes, is
// unmounted or the page is hidden, no reference to it may be left, neither in the DOM nor in a store, a cache, the API
// panel or the dialog's own component tree. What the browser shows is tested in e2e/tokens.spec.ts; this proves the
// places a browser test cannot look into, and the timing cases (a late answer, pagehide).
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query';
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { createPinia, setActivePinia, type Pinia } from 'pinia';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { computed, defineComponent, h, isRef, nextTick, shallowRef, toRaw, type ComponentInternalInstance, type VNode } from 'vue';
import { setCsrfToken } from '../../api/fetcher';
import { useTokens } from '../../composables/gateway';
import { OFFLINE_GRACE_MS } from '../../lib/tokens';
import { useApiPanelStore } from '../../stores/apiPanel';
import { useConnectionStore } from '../../stores/connection';
import { useSessionStore } from '../../stores/session';
import { useToastStore } from '../../stores/toasts';
import TokenDialog from './TokenDialog.vue';
import TokenResult from './TokenResult.vue';

const VALUE = 'cgw_unitTestValue0123456789abcdefghijkl';
const ID = '70000000-0000-4000-8000-000000000001';

let pinia: Pinia;
let queryClient: QueryClient;
/** The POST /auth/tokens bodies, and how the next one is answered. */
let posted: unknown[];
let answer: (init?: RequestInit) => Promise<Response>;

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', Date: new Date().toUTCString() } });
const createdAnswer = () => Promise.resolve(json(201, { id: ID, name: 'ci-nightly', scope: 'overlays', created_at: new Date().toISOString(), token: VALUE }));

beforeEach(() => {
  pinia = createPinia();
  setActivePinia(pinia);
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  posted = [];
  answer = createdAnswer;
  const session = useSessionStore();
  session.status = 'authenticated';
  setCsrfToken('csrf-1');
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = (init?.method ?? 'GET').toUpperCase();
      if (url.startsWith('/api/v1/auth/tokens') && method === 'POST') {
        posted.push(JSON.parse(String(init?.body)));
        return answer(init);
      }
      // the list never holds a value
      if (url.startsWith('/api/v1/auth/tokens')) return json(200, { items: [{ id: ID, name: 'ci-nightly', scope: 'overlays', created_at: new Date().toISOString() }] });
      return json(404, { code: 'not_found', status: 404 });
    }),
  );
});

afterEach(() => {
  list?.unmount();
  list = undefined;
  vi.unstubAllGlobals();
  setCsrfToken(undefined);
  document.body.innerHTML = '';
});

/** The token list of the page, as TokensView reads it next to the dialog. */
let list: VueWrapper | undefined;

/**
 * The dialog as TokensView has it: mounted while closed, its `open` bound with v-model, with the page's token list
 * in the same query cache, so that the cache check of tracesOf sees a value written into the list (an optimistic
 * append with `setQueryData(key, (old) => [...old, answer])` writes nothing into a cache without that query).
 */
function mountDialog(): VueWrapper {
  list ??= mount(
    defineComponent({
      setup() {
        useTokens();
        return () => null;
      },
    }),
    { global: { plugins: [pinia, [VueQueryPlugin, { queryClient }]] } },
  );
  const w: VueWrapper = mount(TokenDialog, {
    props: { open: false, 'onUpdate:open': (o: boolean) => void w.setProps({ open: o }) },
    attachTo: document.body,
    global: { plugins: [pinia, [VueQueryPlugin, { queryClient }]] },
  });
  return w;
}

/** A pagehide or pageshow event; `persisted` is true for a page that goes into, or comes from, the back-forward cache. */
function pageTransition(type: 'pagehide' | 'pageshow', persisted: boolean): Event {
  const e = new Event(type);
  Object.defineProperty(e, 'persisted', { value: persisted });
  return e;
}

async function openAndCreate(w: VueWrapper, name = 'ci-nightly') {
  await w.setProps({ open: true });
  await flushPromises();
  const input = document.querySelector<HTMLInputElement>('[data-testid="token-name-input"]')!;
  input.value = name;
  input.dispatchEvent(new Event('input'));
  await nextTick();
  document.querySelector<HTMLFormElement>('[data-testid="token-dialog"]')!.requestSubmit();
  await flushPromises();
}

/**
 * Holds the next create until `release` is called, as a browser holds a request: an abort of its signal rejects it
 * with an AbortError at once, and an answer released after that is not taken.
 */
function holdCreate(): { release: () => void; aborted: () => boolean } {
  let release!: () => void;
  let signal: AbortSignal | undefined;
  answer = (init) =>
    new Promise<Response>((resolve, reject) => {
      signal = init?.signal ?? undefined;
      signal?.addEventListener('abort', () => reject(new DOMException('The operation was aborted.', 'AbortError')));
      release = () => void createdAnswer().then(resolve);
    });
  return { release: () => release(), aborted: () => signal?.aborted ?? false };
}

/** The dialog's `open`, as its v-model holds it. */
const isOpen = (w: VueWrapper) => (w.props() as { open: boolean }).open;

const value = () => document.querySelector('[data-testid="token-value"]')?.textContent;

/**
 * Every string reachable from the dialog's component tree: its setup state, props and exposed values, and its render
 * tree (the vnodes and the components in them, TokenResult among them while it is mounted). Refs are unwrapped and
 * reactive objects read raw; DOM nodes are left out (the DOM is checked on its own), and so are the parents and the
 * app context, which hold the whole app.
 *
 * A computed is read by its cached value, never by `.value`: a computed over the value that nothing renders any more
 * keeps its last string, and reading `.value` would recompute it from the cleared state, find nothing and even
 * overwrite the stale string. For the same reason the setup state is the raw object setup returned (dev builds keep
 * it as `devtoolsRawSetupState`), not `setupState`, whose proxy unwraps each ref through `.value`.
 */
function stringsOf(instance: ComponentInternalInstance): string[] {
  const out: string[] = [];
  const seen = new WeakSet<object>();
  const walk = (v: unknown, depth: number): void => {
    if (depth > 60) return;
    if (typeof v === 'string') {
      out.push(v);
      return;
    }
    if (typeof v !== 'object' || v === null) return;
    if (isRef(v)) {
      const r = v as unknown as { fn?: unknown; _value?: unknown };
      return walk(typeof r.fn === 'function' ? r._value : v.value, depth + 1);
    }
    const raw = toRaw(v) as object;
    if (seen.has(raw) || raw instanceof Node || raw === window) return;
    seen.add(raw);
    if (isInstance(raw)) {
      walk(rawSetupOf(raw), depth + 1);
      walk(raw.props, depth + 1);
      walk(raw.exposed, depth + 1);
      walk(raw.subTree, depth + 1);
      return;
    }
    if (isVNode(raw)) {
      walk(raw.props, depth + 1);
      walk(raw.children, depth + 1);
      walk(raw.component, depth + 1);
      return;
    }
    if (raw instanceof Map) for (const [k, x] of raw) (walk(k, depth + 1), walk(x, depth + 1));
    else if (raw instanceof Set) for (const x of raw) walk(x, depth + 1);
    else
      for (const k of Object.keys(raw)) {
        let x: unknown;
        try {
          x = (raw as Record<string, unknown>)[k];
        } catch {
          continue;
        }
        walk(x, depth + 1);
      }
  };
  walk(instance, 0);
  return out;
}
/**
 * The strings an unmounted dialog still holds in its own state. Its last render tree is left out: Vue keeps the
 * vnodes of an unmounted instance as they were, but nothing but this test holds the instance any more, so they go
 * with it; what must be empty is the state the instance would keep if something did hold it.
 */
function stateStrings(instance: ComponentInternalInstance): string[] {
  return stringsOf({
    subTree: null,
    setupState: {},
    uid: -1,
    devtoolsRawSetupState: rawSetupOf(instance as Instance),
    props: instance.props,
    exposed: instance.exposed,
  } as unknown as ComponentInternalInstance);
}
/** A component instance with its setup state, which Vue's public type leaves out. */
type Instance = ComponentInternalInstance & { setupState: Record<string, unknown>; devtoolsRawSetupState?: Record<string, unknown> };
const isInstance = (o: object): o is Instance => 'subTree' in o && 'setupState' in o && 'uid' in o;
/**
 * What setup returned, its refs not unwrapped. A component whose setup returns a render function (Reka's) or that has
 * no setup has an empty setup state and no raw one; one that returns its bindings (every `<script setup>`, TokenDialog
 * and TokenResult among them) has a raw one in a development build, which the first test checks.
 */
function rawSetupOf(i: Instance): Record<string, unknown> {
  return i.devtoolsRawSetupState ?? i.setupState;
}
const isVNode = (o: object): o is VNode => (o as { __v_isVNode?: boolean }).__v_isVNode === true;

/** Where the value could still be: the DOM, every store, both caches of vue-query, the dialog's component tree. */
function tracesOf(w: VueWrapper): string[] {
  const where: string[] = [];
  if (document.body.innerHTML.includes(VALUE) || document.body.innerHTML.includes('cgw_')) where.push('DOM');
  if (JSON.stringify(pinia.state.value).includes('cgw_')) where.push('Pinia');
  if (JSON.stringify(queryClient.getQueryCache().getAll().map((q) => q.state.data) ?? null).includes('cgw_')) where.push('query cache');
  if (JSON.stringify(queryClient.getMutationCache().getAll().map((m) => m.state) ?? null).includes('cgw_')) where.push('mutation cache');
  if (stringsOf(w.vm.$).some((s) => s.includes('cgw_'))) where.push('component tree');
  return where;
}

it('the created value is shown once and is gone after Done, from the DOM, the stores, the caches and the dialog\'s own state', async () => {
  const w = mountDialog();
  await openAndCreate(w);
  expect(posted).toEqual([{ name: 'ci-nightly', scope: 'overlays', expires_in: '2160h' }]);
  expect(value()).toBe(VALUE);
  expect(document.querySelector('[data-testid="token-env"]')?.textContent).toContain(`CHAOSGW_TOKEN='${VALUE}'`);
  // the walk reads the setup state the dialog and its result returned, refs not unwrapped (see stringsOf)
  expect((w.vm.$ as Instance).devtoolsRawSetupState).toHaveProperty('secret');
  expect((w.findComponent(TokenResult).vm.$ as Instance).devtoolsRawSetupState).toHaveProperty('snippets');
  // the walk finds the value while it is shown, so its silence after the close means something
  expect(tracesOf(w)).toEqual(expect.arrayContaining(['DOM', 'component tree']));
  // the page's list is in the cache, refreshed after the create, so a value written into it would be found there
  await flushPromises();
  expect(queryClient.getQueryData(['auth', 'tokens', 'all'])).toEqual([expect.objectContaining({ id: ID, name: 'ci-nightly' })]);
  const apiPanel = useApiPanelStore();
  expect(apiPanel.draft).toBeUndefined();

  document.querySelector<HTMLButtonElement>('[data-testid="token-done"]')!.click();
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  // the dialog stays mounted (its opener gets the focus back), the result is not
  expect(w.findComponent(TokenResult).exists()).toBe(false);
  expect(tracesOf(w)).toEqual([]);
  expect(apiPanel.draft).toBeUndefined();
  expect(apiPanel.last).toEqual({ title: 'New token', calls: [{ method: 'POST', path: '/auth/tokens', body: { name: 'ci-nightly', scope: 'overlays', expires_in: '2160h' } }] });
  w.unmount();
});

it('reopening shows an empty form, and unmounting while the value is shown drops it', async () => {
  const w = mountDialog();
  await openAndCreate(w, 'first');
  expect(value()).toBe(VALUE);
  await w.setProps({ open: false });
  await flushPromises();
  await w.setProps({ open: true });
  await flushPromises();
  expect(value()).toBeUndefined();
  expect(document.querySelector<HTMLInputElement>('[data-testid="token-name-input"]')!.value).toBe('');
  expect(document.querySelector<HTMLInputElement>('[data-testid="token-scope-overlays"]')!.checked).toBe(true);
  expect(useApiPanelStore().draft?.title).toBe('New token');

  await w.setProps({ open: false });
  await flushPromises();
  await openAndCreate(w);
  expect(value()).toBe(VALUE);
  const instance = w.vm.$;
  w.unmount();
  await flushPromises();
  expect(document.body.innerHTML).not.toContain('cgw_');
  expect(stateStrings(instance).some((s) => s.includes('cgw_'))).toBe(false);
  expect(useApiPanelStore().draft).toBeUndefined();
});

it('the dialog cannot be closed while the token is being created', async () => {
  let release!: () => void;
  answer = () => new Promise<Response>((r) => (release = () => void createdAnswer().then(r)));
  const w = mountDialog();
  await openAndCreate(w);
  expect(w.emitted('busy')?.at(-1)).toEqual([true]);
  expect(document.querySelector('[data-testid="token-create"]')!.textContent).toContain('Creating…');
  expect(document.querySelector<HTMLButtonElement>('[aria-label="Close"]')!.disabled).toBe(true);
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await flushPromises();
  expect(isOpen(w)).toBe(true);

  release();
  await flushPromises();
  expect(w.emitted('busy')?.at(-1)).toEqual([false]);
  expect(value()).toBe(VALUE);
  w.unmount();
});

it('in the result phase a click outside does not close the dialog, the X and Escape do', async () => {
  const w = mountDialog();
  await openAndCreate(w);
  // a pointer down outside the content, as Reka's DismissableLayer sees it
  await new Promise((r) => setTimeout(r, 10));
  document.body.dispatchEvent(new (window.PointerEvent ?? MouseEvent)('pointerdown', { bubbles: true, cancelable: true }));
  document.body.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
  await flushPromises();
  expect(isOpen(w)).toBe(true);
  expect(value()).toBe(VALUE);

  document.querySelector<HTMLButtonElement>('[aria-label="Close"]')!.click();
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  expect(tracesOf(w)).toEqual([]);

  await w.setProps({ open: false });
  await openAndCreate(w);
  expect(value()).toBe(VALUE);
  document.activeElement?.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  expect(tracesOf(w)).toEqual([]);
  w.unmount();
});

it('an answer that comes after the dialog is gone is dropped and a toast names the token, never its value', async () => {
  let release!: () => void;
  answer = () => new Promise<Response>((r) => (release = () => void createdAnswer().then(r)));
  const w = mountDialog();
  await openAndCreate(w, 'late-one');
  const instance = w.vm.$;
  // the page was left while the gateway created it (an ended session, the setup rolled back)
  w.unmount();
  release();
  await flushPromises();
  const toasts = useToastStore();
  expect(toasts.toasts.map((t) => t.title)).toEqual(['Token late-one was created, but its value was not shown']);
  expect(toasts.toasts[0]!.detail).toBe('Revoke it on the API tokens page.');
  expect(JSON.stringify(pinia.state.value)).not.toContain('cgw_');
  expect(document.body.innerHTML).not.toContain('cgw_');
  expect(stateStrings(instance).some((s) => s.includes('cgw_'))).toBe(false);

  // after a logout nobody is told: the next login is another session
  useSessionStore().status = 'anonymous';
  const w2 = mountDialog();
  await openAndCreate(w2, 'later');
  w2.unmount();
  release();
  await flushPromises();
  expect(toasts.toasts).toHaveLength(1);
});

it('an answer that comes while the dialog is closed but still mounted (pagehide into the back-forward cache) is dropped and a toast names the token, never its value', async () => {
  const held = holdCreate();
  const w = mountDialog();
  await openAndCreate(w, 'hidden-one');
  expect(w.emitted('busy')?.at(-1)).toEqual([true]);
  // the page goes into the back-forward cache while the gateway creates the token: the dialog closes, stays mounted
  window.dispatchEvent(pageTransition('pagehide', true));
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  expect(w.vm.$.isUnmounted).toBe(false);

  held.release();
  await flushPromises();
  expect(held.aborted()).toBe(false);
  // nothing of the value in the closed dialog's state, ready to show on the next open, nor in the API panel's last action
  expect(tracesOf(w)).toEqual([]);
  expect(useApiPanelStore().last).toBeUndefined();
  const toasts = useToastStore();
  expect(toasts.toasts.map((t) => t.title)).toEqual(['Token hidden-one was created, but its value was not shown']);
  expect(toasts.toasts[0]!.detail).toBe('Revoke it on the API tokens page.');
  expect(w.emitted('busy')?.at(-1)).toEqual([false]);

  // the next open shows an empty form, not the late value
  await w.setProps({ open: true });
  await flushPromises();
  expect(value()).toBeUndefined();
  expect(document.querySelector<HTMLInputElement>('[data-testid="token-name-input"]')!.value).toBe('');
  w.unmount();
});

it('one failed request elsewhere while the gateway creates the token does not give the create up: its answer shows the value', async () => {
  const held = holdCreate();
  const w = mountDialog();
  await openAndCreate(w);
  // a background poll met a network error or a proxy's 504: the app is offline until the next answer
  const connection = useConnectionStore();
  connection.unreachable();
  await flushPromises();
  expect(connection.offline).toBe(true);
  expect(held.aborted()).toBe(false);
  expect(document.querySelector('[data-testid="token-create"]')!.textContent).toContain('Creating…');

  held.release();
  await flushPromises();
  expect(held.aborted()).toBe(false);
  expect(value()).toBe(VALUE);
  expect(document.querySelector('[data-testid="token-error"]')).toBeNull();
  w.unmount();
});

it('a create still unanswered while the app is offline is given up once it has waited the grace time, and the dialog says the token may exist', async () => {
  const held = holdCreate();
  const w = mountDialog();
  await openAndCreate(w);
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] });
  try {
    useConnectionStore().unreachable();
    await flushPromises();
    vi.advanceTimersByTime(OFFLINE_GRACE_MS - 200);
    await flushPromises();
    expect(held.aborted()).toBe(false);
    expect(w.emitted('busy')?.at(-1)).toEqual([true]);

    vi.advanceTimersByTime(400);
    await flushPromises();
    expect(held.aborted()).toBe(true);
    expect(w.emitted('busy')?.at(-1)).toEqual([false]);
    expect(document.querySelector('[data-testid="token-error"]')!.textContent).toContain(
      'If the gateway created it, it is in the list without its value: revoke it and make a new one.',
    );
  } finally {
    vi.useRealTimers();
  }
  // an answer the gateway still sends is not taken
  held.release();
  await flushPromises();
  expect(value()).toBeUndefined();
  expect(tracesOf(w)).toEqual([]);
  w.unmount();
});

it('a create that has waited longer than the grace time is given up as soon as the app finds the gateway unreachable', async () => {
  const held = holdCreate();
  const w = mountDialog();
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] });
  try {
    await openAndCreate(w);
    vi.advanceTimersByTime(OFFLINE_GRACE_MS + 1_000);
    await flushPromises();
    expect(held.aborted()).toBe(false);
    useConnectionStore().unreachable();
    await flushPromises();
    expect(held.aborted()).toBe(true);
    expect(document.querySelector('[data-testid="token-error"]')!.textContent).toContain('revoke it and make a new one');
  } finally {
    vi.useRealTimers();
  }
  w.unmount();
});

it('a 422 puts each message under its field, and an edit takes it away', async () => {
  answer = () =>
    Promise.resolve(
      json(422, {
        code: 'validation_failed',
        status: 422,
        detail: 'the request body is not valid',
        errors: [
          { path: '/name', code: 'max_length', message: 'at most 64 characters' },
          { path: '/expires_in', code: 'pattern', message: 'a positive Go duration such as 720h' },
        ],
      }),
    );
  const w = mountDialog();
  await openAndCreate(w);
  const name = document.querySelector<HTMLInputElement>('[data-testid="token-name-input"]')!;
  expect(name.getAttribute('aria-invalid')).toBe('true');
  const nameError = document.getElementById(name.getAttribute('aria-describedby')!)!;
  expect(nameError.textContent).toBe('at most 64 characters');
  const expires = document.querySelector('[role="group"][aria-label="Expires"]')!;
  expect(document.getElementById(expires.getAttribute('aria-describedby')!)!.textContent).toBe('a positive Go duration such as 720h');
  expect(document.querySelector('[data-testid="token-error"]')!.textContent).toBe('The gateway refused the token; see the marked fields.');
  expect(value()).toBeUndefined();

  name.value = 'ci';
  name.dispatchEvent(new Event('input'));
  await nextTick();
  expect(name.getAttribute('aria-invalid')).toBe('false');
  expect(expires.getAttribute('aria-describedby')).toBeNull();
  expect(document.querySelector('[data-testid="token-error"]')).toBeNull();
  w.unmount();
});

it('pagehide clears the value and blanks the text at once, and pageshow from the cache clears it again', async () => {
  const w = mountDialog();
  await openAndCreate(w);
  const pre = document.querySelector('[data-testid="token-value"]')!;
  const env = document.querySelector('[data-testid="token-env"]')!;
  window.dispatchEvent(pageTransition('pagehide', true));
  // synchronously, before Vue's next flush: a back-forward cache snapshot is taken now
  expect(pre.textContent).toBe('');
  expect(env.textContent).toBe('');
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  expect(tracesOf(w)).toEqual([]);

  // a page restored from the cache drops a value it shows, whatever kept it
  await openAndCreate(w);
  expect(value()).toBe(VALUE);
  window.dispatchEvent(pageTransition('pageshow', false));
  await flushPromises();
  expect(value()).toBe(VALUE);
  window.dispatchEvent(pageTransition('pageshow', true));
  await flushPromises();
  expect(isOpen(w)).toBe(false);
  expect(tracesOf(w)).toEqual([]);
  w.unmount();
});

it("the component-tree walk sees the stale string of a computed over the value that nothing renders any more", async () => {
  // the slip the walk is there for: a computed made from the value, read only while the value is shown. After the
  // value is cleared the computed is not read again, so it keeps its last string; reading it through `.value` would
  // recompute it to '' and the walk would find nothing.
  const Leaky = defineComponent({
    setup() {
      const secret = shallowRef<string | undefined>(VALUE);
      const line = computed(() => (secret.value ? `export X=${secret.value}` : ''));
      return { secret, line };
    },
    render() {
      return this.secret ? h('pre', this.line) : h('p', 'gone');
    },
  });
  const w = mount(Leaky);
  expect(w.text()).toBe(`export X=${VALUE}`);
  (w.vm as unknown as { secret: string | undefined }).secret = undefined;
  await nextTick();
  expect(w.text()).toBe('gone');
  expect(stringsOf(w.vm.$)).toContain(`export X=${VALUE}`);
  // and the walk itself left the stale string where it was
  expect(stringsOf(w.vm.$)).toContain(`export X=${VALUE}`);
  w.unmount();
});

it('a new dialog does not open full of errors: a field speaks once it was typed into, every field once Create was pressed', async () => {
  const w = mountDialog();
  await w.setProps({ open: true });
  await flushPromises();
  const name = document.querySelector<HTMLInputElement>('[data-testid="token-name-input"]')!;
  const create = document.querySelector<HTMLButtonElement>('[data-testid="token-create"]')!;
  expect(name.getAttribute('aria-invalid')).toBe('false');
  expect(document.getElementById(name.getAttribute('aria-describedby')!)!.textContent).toBe('Where it is used; names may repeat.');
  expect(document.querySelector('.field-error')).toBeNull();
  expect(create.disabled).toBe(false);

  // choosing Custom does not mark its empty field either
  [...document.querySelectorAll<HTMLButtonElement>('[role="group"][aria-label="Expires"] button')].find((b) => b.textContent?.trim() === 'Custom')!.click();
  await nextTick();
  const custom = document.querySelector<HTMLInputElement>('[data-testid="token-custom-input"]')!;
  expect(custom.getAttribute('aria-invalid')).toBe('false');
  expect(document.querySelector('[data-testid="token-custom-error"]')).toBeNull();

  // typed into and emptied again, the name speaks
  name.value = 'x';
  name.dispatchEvent(new Event('input'));
  name.value = '';
  name.dispatchEvent(new Event('input'));
  await nextTick();
  expect(name.getAttribute('aria-invalid')).toBe('true');
  expect(document.getElementById(name.getAttribute('aria-describedby')!)!.textContent).toBe('A name is required');
  expect(custom.getAttribute('aria-invalid')).toBe('false');

  // Create speaks for every field, sends nothing and then waits for a valid form
  name.value = 'ci';
  name.dispatchEvent(new Event('input'));
  await nextTick();
  document.querySelector<HTMLFormElement>('[data-testid="token-dialog"]')!.requestSubmit();
  await flushPromises();
  expect(posted).toEqual([]);
  expect(custom.getAttribute('aria-invalid')).toBe('true');
  expect(document.querySelector('[data-testid="token-custom-error"]')!.textContent).toBe('Like 14d or 12h');
  expect(create.disabled).toBe(true);
  custom.value = '14d';
  custom.dispatchEvent(new Event('input'));
  await nextTick();
  expect(create.disabled).toBe(false);

  // a reopened dialog is quiet again
  await w.setProps({ open: false });
  await w.setProps({ open: true });
  await flushPromises();
  expect(document.querySelector('.field-error')).toBeNull();
  w.unmount();
});
