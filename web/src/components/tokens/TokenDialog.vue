<script setup lang="ts">
// New token (issue #169; docs/api-guide.md "Tokens and scopes"): a name, a scope with what it allows and, for overlays
// and full, what that means, and an expiry (30 days, 90 days, a year, never, or a custom number of days or hours). The
// gateway answers with the token's value once and keeps only its hash, so the dialog then shows it (TokenResult) until
// it is closed by a deliberate Done, Escape or the X; a click outside does not close it.
//
// The value is kept in as few places as possible and dropped on every way out. It is never in a vue-query mutation or
// query (`createToken` is called directly, the list is only invalidated), never in a store, the URL, the storages, the
// API panel (only the request is recorded), a toast or the console. Here it is one shallowRef, `secret`, read by no
// computed (a computed would keep its last value after the close); every string made from it lives in the child
// TokenResult, which Reka unmounts with the dialog's content. `secret` and `created` are cleared when the dialog
// closes or opens, when it is unmounted (a logout, an ended session, leaving the page) and on `pagehide`/`pageshow`.
//
// While the gateway creates the token the dialog cannot be closed, and the page is not left (TokensView's route guard,
// through the `busy` event): a token created but never shown is lost. An answer that comes after the dialog is gone is
// dropped, and a toast names the token, never its value, so it can be revoked. The fetch has no timeout of its own, so
// a request on a connection that went dead without a reset would hold the dialog and the page until the browser gives
// up (minutes): once the create has waited OFFLINE_GRACE_MS and the app finds the gateway unreachable
// (connection.offline) the request is aborted, the lock goes, and the dialog says, as for a lost answer, that the token
// may exist without its value. Not at once: the app is offline from the first failed request of any kind (a background
// poll that met a network error, a proxy's 502 or 504) until the next answer, and aborting the create on that one stray
// failure would throw away a value the gateway has made and is about to send, its only copy.
import { useQueryClient } from '@tanstack/vue-query';
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, useId, watch } from 'vue';
import { ApiError, UnreachableError, errorMessage } from '../../api/fetcher';
import { createToken } from '../../api/generated/hooks/auth/auth';
import type { ApiToken, TokenScope } from '../../api/generated/model';
import { useNow } from '../../composables/useNow';
import {
  EXPIRY_PRESETS,
  OFFLINE_GRACE_MS,
  SCOPE_TEXT,
  emptyTokenForm,
  expiryPreview,
  formToTokenRequest,
  tokenErrors,
  tokenFieldOf,
  type TokenField,
  type TokenForm,
} from '../../lib/tokens';
import { useApiPanelStore } from '../../stores/apiPanel';
import { useConnectionStore } from '../../stores/connection';
import { useSessionStore } from '../../stores/session';
import { useToastStore } from '../../stores/toasts';
import DraftApi from '../scenarios/DraftApi.vue';
import ModalDialog from '../ui/ModalDialog.vue';
import SegmentedControl from '../ui/SegmentedControl.vue';
import TokenResult from './TokenResult.vue';

const open = defineModel<boolean>('open', { required: true });
const emit = defineEmits<{ busy: [busy: boolean] }>();

const connection = useConnectionStore();
const session = useSessionStore();
const queryClient = useQueryClient();
const toasts = useToastStore();
const apiPanel = useApiPanelStore();
const now = useNow(10_000);
const uid = useId();

const form = ref<TokenForm>(emptyTokenForm());
const serverErrors = ref<Partial<Record<TokenField, string>>>({});
const error = ref('');
const busy = ref(false);
/** The value of the token just made: the only reference the dialog keeps, read by no computed. */
const secret = shallowRef<string>();
/** The token just made without its value, built field by field from the answer (which carries `token`). */
const created = shallowRef<ApiToken>();
/** False once the dialog is unmounted: an answer that comes after is dropped. */
let alive = true;
/** The form as the gateway refused it (JSON); an edit takes the messages away. */
let refusedForm = '';
/** Aborts the create in flight; set while one runs. */
let inFlight: AbortController | undefined;
/** When the create in flight was sent (Date.now()). */
let sentAt = 0;
/** The pending check that gives up the create in flight once it has waited OFFLINE_GRACE_MS while offline. */
let giveUpTimer: ReturnType<typeof setTimeout> | undefined;

function setBusy(b: boolean) {
  busy.value = b;
  if (alive) emit('busy', b);
}

/** Forgets the token just made: its value, its metadata and the draft of the API panel. */
function forget() {
  secret.value = undefined;
  created.value = undefined;
}

function reset() {
  forget();
  form.value = emptyTokenForm();
  serverErrors.value = {};
  error.value = '';
  refusedForm = '';
  touched.value = new Set();
  tried.value = false;
}

// sync: the value goes in the same tick the dialog closes, not after Vue's next flush
watch(
  open,
  (o) => {
    reset();
    if (!o) apiPanel.draft = undefined;
  },
  { flush: 'sync' },
);

const clientErrors = computed(() => tokenErrors(form.value));
// the form's own checks speak for a field once it was typed into, and for all of them once Create was pressed: a
// new dialog does not open full of errors, nor does choosing Custom (as the profile and network forms)
const touched = ref(new Set<TokenField>());
const tried = ref(false);
function touch(f: TokenField) {
  if (!touched.value.has(f)) touched.value = new Set([...touched.value, f]);
}
const shownClientErrors = computed(() =>
  tried.value ? clientErrors.value : Object.fromEntries(Object.entries(clientErrors.value).filter(([f]) => touched.value.has(f as TokenField))),
);
const errors = computed<Partial<Record<TokenField, string>>>(() => ({ ...serverErrors.value, ...shownClientErrors.value }));
const valid = computed(() => Object.keys(clientErrors.value).length === 0);
const request = computed(() => formToTokenRequest(form.value));
const preview = computed(() => expiryPreview(form.value, now.value));
const blocked = computed(() => connection.offline);
// A create in flight on a gateway the app finds unreachable is given up, so that neither the dialog nor the page stays
// locked; but only once the create itself has waited OFFLINE_GRACE_MS, and only if the app is still offline then (see
// the top): one failed poll during a create that is about to be answered must not cost the value.
function clearGiveUp() {
  if (giveUpTimer !== undefined) clearTimeout(giveUpTimer);
  giveUpTimer = undefined;
}
function giveUpIfOffline() {
  clearGiveUp();
  const ctl = inFlight;
  if (!ctl || !blocked.value) return;
  const left = sentAt + OFFLINE_GRACE_MS - Date.now();
  if (left <= 0) ctl.abort();
  else giveUpTimer = setTimeout(giveUpIfOffline, left);
}
watch(blocked, (b) => {
  if (b) giveUpIfOffline();
  else clearGiveUp();
});

// the API panel shows the request while the form is shown: name, scope and expiry, none of them secret
watch(
  [open, request, created],
  () => {
    if (open.value && !created.value) apiPanel.draft = { title: 'New token', calls: [{ method: 'POST', path: '/auth/tokens', body: request.value }] };
    else if (created.value) apiPanel.draft = undefined;
  },
  { deep: true, immediate: true },
);

watch(
  form,
  (f) => {
    if (refusedForm && JSON.stringify(f) !== refusedForm) {
      serverErrors.value = {};
      error.value = '';
      refusedForm = '';
    }
  },
  { deep: true },
);

function showRefusal(list: { path?: string; message?: string }[]) {
  const out: Partial<Record<TokenField, string>> = {};
  const rest: string[] = [];
  for (const x of list) {
    const f = tokenFieldOf(x.path);
    if (f) out[f] = x.message ?? 'not valid';
    else rest.push(x.message ?? '');
  }
  serverErrors.value = out;
  refusedForm = JSON.stringify(form.value);
  error.value = rest.filter(Boolean).length ? rest.filter(Boolean).join(' ') : 'The gateway refused the token; see the marked fields.';
}

async function submit() {
  if (busy.value || blocked.value || created.value) return;
  tried.value = true;
  if (!valid.value) return;
  setBusy(true);
  error.value = '';
  const req = request.value;
  const ctl = new AbortController();
  inFlight = ctl;
  sentAt = Date.now();
  try {
    const answer = await createToken(req, { signal: ctl.signal });
    if (!alive || !open.value) {
      // the dialog is gone (the page was left, the session ended, the page was hidden): the value was never shown
      if (session.status === 'authenticated') toasts.push('fault', `Token ${req.name} was created, but its value was not shown`, 'Revoke it on the API tokens page.');
      return;
    }
    apiPanel.record('New token', [{ method: 'POST', path: '/auth/tokens', body: req }]);
    created.value = {
      id: answer.id,
      name: answer.name,
      scope: answer.scope,
      created_at: answer.created_at,
      ...(answer.last_used_at ? { last_used_at: answer.last_used_at } : {}),
      ...(answer.expires_at ? { expires_at: answer.expires_at } : {}),
    };
    secret.value = answer.token;
  } catch (e) {
    if (!alive) return;
    if (e instanceof ApiError && e.status === 422 && e.problem?.errors?.length) showRefusal(e.problem.errors);
    else if (e instanceof UnreachableError || ctl.signal.aborted)
      error.value = `${errorMessage(new UnreachableError())}. If the gateway created it, it is in the list without its value: revoke it and make a new one.`;
    else error.value = errorMessage(e);
  } finally {
    inFlight = undefined;
    clearGiveUp();
    setBusy(false);
    // the list comes from the gateway, without any value; a failed create may have made the token all the same
    void queryClient.invalidateQueries({ queryKey: ['auth', 'tokens'] });
  }
}

// A page that is hidden (closed, reloaded, put into the back-forward cache) drops the value and closes the dialog;
// TokenResult blanks its text at once. A page restored from that cache drops it again.
function onPageHide() {
  forget();
  open.value = false;
}
function onPageShow(e: PageTransitionEvent) {
  if (!e.persisted) return;
  forget();
  open.value = false;
}
onMounted(() => {
  window.addEventListener('pagehide', onPageHide);
  window.addEventListener('pageshow', onPageShow);
});
onBeforeUnmount(() => {
  alive = false;
  // not aborted: an answer that still comes names the token in a toast, so it can be revoked
  clearGiveUp();
  forget();
  window.removeEventListener('pagehide', onPageHide);
  window.removeEventListener('pageshow', onPageShow);
  if (open.value) apiPanel.draft = undefined;
});

const title = computed(() => (created.value ? `Token ${created.value.name}` : 'New token'));
const scopes: TokenScope[] = ['read', 'overlays', 'full'];
const fieldId = (f: string) => `${uid}-${f}`;
const errId = (f: string) => `${uid}-${f}-error`;
const origin = location.origin;
</script>

<template>
  <ModalDialog v-model:open="open" :title="title" width="600px" :busy="busy" :stay-on-outside-click="!!created">
    <template v-if="created">
      <TokenResult v-if="secret" :value="secret" :name="created.name" :scope="created.scope" :origin="origin" />
      <div class="dialog-actions">
        <button type="button" class="btn btn-primary" data-testid="token-done" @click="open = false">Done</button>
      </div>
    </template>
    <form v-else class="flex flex-col gap-4" novalidate data-testid="token-dialog" @submit.prevent="submit">
      <div>
        <label class="label" :for="fieldId('name')">Name</label>
        <input
          :id="fieldId('name')"
          v-model="form.name"
          class="input"
          @input="touch('name')"
          autocomplete="off"
          spellcheck="false"
          placeholder="e.g. ci-nightly or grafana"
          :aria-invalid="!!errors.name"
          :aria-describedby="errors.name ? errId('name') : `${fieldId('name')}-hint`"
          data-testid="token-name-input"
        />
        <p v-if="errors.name" :id="errId('name')" class="field-error">{{ errors.name }}</p>
        <p v-else :id="`${fieldId('name')}-hint`" class="mt-1.5 mb-0 text-xs text-text-3">Where it is used; names may repeat.</p>
      </div>

      <fieldset class="m-0 flex flex-col gap-2 border-0 p-0" :aria-describedby="errors.scope ? errId('scope') : undefined" data-testid="token-scope">
        <legend class="label">Scope</legend>
        <label v-for="s in scopes" :key="s" class="flex cursor-pointer items-start gap-2.5 text-sm">
          <input v-model="form.scope" type="radio" class="mt-1" :name="fieldId('scope')" :value="s" :data-testid="`token-scope-${s}`" />
          <span>
            <span class="mono font-semibold">{{ s }}</span>
            <span class="block text-[13px] text-text-2">{{ SCOPE_TEXT[s].line }}</span>
          </span>
        </label>
        <p v-if="errors.scope" :id="errId('scope')" class="field-error">{{ errors.scope }}</p>
        <p
          v-if="SCOPE_TEXT[form.scope]?.warning"
          class="m-0 rounded-md border px-3 py-2 text-[13px]"
          :class="form.scope === 'full' ? 'border-fault-border bg-fault-tint text-fault-text' : 'border-border-strong bg-surface-2 text-text-2'"
          role="note"
          data-testid="token-scope-warning"
        >
          {{ SCOPE_TEXT[form.scope].warning }}
        </p>
      </fieldset>

      <div>
        <span class="label">Expires</span>
        <SegmentedControl v-model="form.expiry" label="Expires" :options="EXPIRY_PRESETS.map((p) => ({ value: p.value, label: p.label }))" :described-by="errors.expiry ? errId('expiry') : undefined" />
        <p v-if="errors.expiry" :id="errId('expiry')" class="field-error">{{ errors.expiry }}</p>
        <div v-if="form.expiry === 'custom'" class="mt-3">
          <label class="label" :for="fieldId('custom')">Expires in</label>
          <input
            :id="fieldId('custom')"
            v-model="form.custom"
            class="input mono"
            @input="touch('custom')"
            autocomplete="off"
            spellcheck="false"
            placeholder="14d"
            :aria-invalid="!!errors.custom"
            :aria-describedby="errors.custom ? errId('custom') : `${fieldId('custom')}-hint`"
            data-testid="token-custom-input"
          />
          <p v-if="errors.custom" :id="errId('custom')" class="field-error" data-testid="token-custom-error">{{ errors.custom }}</p>
          <p v-else :id="`${fieldId('custom')}-hint`" class="mt-1.5 mb-0 text-xs text-text-3">Like 14d or 12h.</p>
        </div>
        <p v-if="preview" class="mt-2 mb-0 text-[13px] text-text-2" data-testid="token-expiry-preview">{{ preview }}</p>
      </div>

      <DraftApi what="New token" />

      <p v-if="error" class="field-error m-0" role="alert" data-testid="token-error">{{ error }}</p>
      <p v-if="blocked" class="m-0 text-[13px] text-fault-text">The gateway does not answer.</p>

      <div class="dialog-actions">
        <button type="button" class="btn" :disabled="busy" @click="open = false">Cancel</button>
        <button type="submit" class="btn btn-primary" :disabled="(tried && !valid) || busy || blocked" data-testid="token-create">{{ busy ? 'Creating…' : 'Create token' }}</button>
      </div>
    </form>
  </ModalDialog>
</template>
