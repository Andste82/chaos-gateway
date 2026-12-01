<script setup lang="ts">
// Revoke an API token (issue #169), after a question that names it with the first characters of its id (names may
// repeat, also within a minute, and only the id tells such tokens apart; the button, the question and the toasts all
// say it), its scope and when it was made, and says what follows: the gateway checks a token on every request, so
// every new request with it gets 401 at once, while an event stream it holds open is checked again only at its next
// keepalive (15 s, `events.go`). What the token started is not touched: its faults (overlays owned by the token) and
// runs keep going, and as the token's own `POST /reset` now gets 401, only the admin removes them. A
// token that is gone already (revoked elsewhere) is not an error: the list is read again and a note says so. Any
// other failure is shown and the list is read again too, so the row stays exactly when the gateway still has it.
// When the row goes, the keyboard focus goes to Revoke of the row that takes its place (the next one, else the one
// before), or to New token of the empty list: the confirmation hands it back to this row's Revoke, which the refresh
// then unmounts, and without this it falls to <body> (plan §2.17, lib/focus.ts).
import { useQueryClient } from '@tanstack/vue-query';
import { computed, ref } from 'vue';
import { ApiError, errorMessage } from '../../api/fetcher';
import { deleteToken } from '../../api/generated/hooks/auth/auth';
import type { ApiToken } from '../../api/generated/model';
import { focusAfterUpdate } from '../../lib/focus';
import { formatStamp, shortId } from '../../lib/tokens';
import { useApiPanelStore } from '../../stores/apiPanel';
import { useConnectionStore } from '../../stores/connection';
import { useToastStore } from '../../stores/toasts';
import ModalDialog from '../ui/ModalDialog.vue';

const props = defineProps<{ token: ApiToken; expired?: boolean }>();

const connection = useConnectionStore();
const queryClient = useQueryClient();
const toasts = useToastStore();
const apiPanel = useApiPanelStore();

const busy = ref(false);
const confirmOpen = ref(false);
const revokeButton = ref<HTMLButtonElement>();
/** The name and the short id: names may repeat, the id tells them apart. */
const label = computed(() => `${props.token.name} (id ${shortId(props.token.id)})`);

async function refresh() {
  await queryClient.invalidateQueries({ queryKey: ['auth', 'tokens'] });
}

/** Where the focus goes once this row is gone: Revoke of the next row, else of the one before, else New token. */
function focusTargetAfterRemoval(): string {
  const row = revokeButton.value?.closest('[data-testid="token-row"]');
  const isRow = (el: Element | null | undefined): el is HTMLElement => el instanceof HTMLElement && el.dataset.testid === 'token-row';
  const next = isRow(row?.nextElementSibling) ? row.nextElementSibling : isRow(row?.previousElementSibling) ? row.previousElementSibling : undefined;
  return next ? `[data-testid="token-row"][data-token="${next.dataset.token}"] [data-testid="token-revoke"]` : '[data-testid="new-token-empty"]';
}

async function revoke() {
  if (busy.value) return;
  busy.value = true;
  const id = props.token.id;
  const focusTarget = focusTargetAfterRemoval();
  let removed = false;
  try {
    await deleteToken(id);
    removed = true;
    apiPanel.record('Revoke token', [{ method: 'DELETE', path: `/auth/tokens/${id}` }]);
    toasts.push('success', `${label.value} revoked`);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) {
      removed = true;
      toasts.push('info', `${label.value} was revoked already`);
    } else toasts.push('error', `${label.value} could not be revoked`, errorMessage(e));
  } finally {
    confirmOpen.value = false;
    busy.value = false;
  }
  await refresh();
  // after the refresh rendered the list without this row (focusAfterUpdate waits for that render)
  if (removed) focusAfterUpdate(focusTarget);
}
</script>

<template>
  <div class="flex items-center gap-3">
    <button ref="revokeButton" type="button" class="btn btn-sm" :disabled="busy || connection.offline" :aria-label="`Revoke ${label}`" data-testid="token-revoke" @click="confirmOpen = true">
      Revoke
    </button>

    <ModalDialog v-model:open="confirmOpen" title="Revoke token" width="460px">
      <p class="m-0 text-sm" data-testid="token-revoke-what">
        Revoke <span class="mono">{{ token.name }}</span> (id <span class="mono">{{ shortId(token.id) }}</span>, scope {{ token.scope }}, created
        {{ formatStamp(token.created_at) }})? Every new request of a script or CI job that uses it gets 401 at once, and an event stream it has open ends within 15
        seconds. What it started keeps going and it can no longer reset it itself: remove its faults on the Faults page, abort its runs and stop its captures. This
        cannot be undone: a new token has a new value.
        <template v-if="expired"> It has expired already; revoking removes it from the list.</template>
      </p>
      <div class="dialog-actions">
        <button type="button" class="btn" :disabled="busy" @click="confirmOpen = false">Cancel</button>
        <button type="button" class="btn !border-block-border !bg-block-tint !text-block-text" :disabled="busy || connection.offline" data-testid="token-revoke-confirm" @click="revoke">
          {{ busy ? 'Revoking…' : 'Revoke' }}
        </button>
      </div>
    </ModalDialog>
  </div>
</template>
