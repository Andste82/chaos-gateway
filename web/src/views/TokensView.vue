<script setup lang="ts">
// The API tokens screen (issue #169; docs/api-guide.md "Tokens and scopes"): the bearer tokens of scripts, CI jobs
// and chaosctl, newest first, with their scope, when they were made, their last use and their expiry, never their
// value (the gateway keeps only its hash), and Revoke. Every token operation needs the scope `full`; a session
// without it is told so and asks nothing. The web app itself signs in with the session cookie, never with a token,
// so revoking a token never logs anyone out here, and no row can be "the token this page uses".
import { computed, ref } from 'vue';
import { onBeforeRouteLeave } from 'vue-router';
import PageHeader from '../components/layout/PageHeader.vue';
import TokenDialog from '../components/tokens/TokenDialog.vue';
import TokenRow from '../components/tokens/TokenRow.vue';
import EmptyState from '../components/ui/EmptyState.vue';
import LoadError from '../components/ui/LoadError.vue';
import SectionCard from '../components/ui/SectionCard.vue';
import { useTokens } from '../composables/gateway';
import { useNow } from '../composables/useNow';
import { sortTokens } from '../lib/tokens';
import { useApiScreen } from '../stores/apiPanel';
import { useConnectionStore } from '../stores/connection';
import { useSessionStore } from '../stores/session';

const session = useSessionStore();
const connection = useConnectionStore();
/** The token operations need the scope `full` (the admin's session has it); without it nothing is asked. */
const full = computed(() => session.session?.scope === 'full');
const tokens = useTokens(() => full.value);
// the gateway's clock: a token is expired by the gateway's time, not the browser's
const now = useNow();

const newOpen = ref(false);
/** True while a token is being created: its value exists only in that answer, so the page is not left before it comes. */
const creating = ref(false);
const list = computed(() => sortTokens(tokens.data.value ?? []));
const cols = 'grid-cols-[minmax(160px,1.6fr)_90px_minmax(140px,1fr)_minmax(100px,0.8fr)_minmax(140px,1fr)_minmax(90px,auto)]';
const needsFull = 'Needs the scope full: this session cannot list, create or revoke tokens.';
const guide = 'https://github.com/Andste82/chaos-gateway/blob/main/docs/api-guide.md#tokens-and-scopes';

// Back, Forward and an in-app link wait while a create runs. A session that ended (a 401 redirects to the login,
// a rolled-back setup to the wizard; main.ts ends the session before it navigates) is let through.
onBeforeRouteLeave(() => !(creating.value && session.status === 'authenticated'));

useApiScreen('the API tokens', () => [
  { method: 'GET', path: '/auth/tokens', note: 'all need the scope full' },
  { method: 'POST', path: '/auth/tokens', note: 'the value is in this answer only' },
  { method: 'DELETE', path: '/auth/tokens/{id}' },
]);
</script>

<template>
  <PageHeader title="API tokens">
    <template #actions>
      <button type="button" class="btn btn-primary" :disabled="!full || connection.offline" :title="full ? undefined : needsFull" data-testid="new-token" @click="newOpen = true">
        New token
      </button>
    </template>
  </PageHeader>
  <p class="-mt-3 mb-0 text-[13px] text-text-3">Bearer tokens for scripts, CI jobs and chaosctl · the value is shown once; the gateway keeps only its hash</p>

  <SectionCard title="Tokens">
    <p v-if="!full" class="m-0 text-sm text-text-2" role="note" data-testid="tokens-need-full">{{ needsFull }}</p>
    <p v-else-if="tokens.isLoading.value" class="m-0 text-sm text-text-2" role="status">Loading the API tokens…</p>
    <LoadError v-else-if="tokens.error.value && !tokens.data.value" :error="tokens.error.value" what="The API tokens are not loaded" :retry="tokens.refetch" />
    <EmptyState v-else-if="list.length === 0" text="No API tokens yet. A token lets a script, a CI job or chaosctl use the gateway's API without your password.">
      <div class="flex flex-col items-center gap-2">
        <button type="button" class="btn btn-primary" :disabled="connection.offline" data-testid="new-token-empty" @click="newOpen = true">New token</button>
        <a class="text-[13px]" :href="guide" target="_blank" rel="noopener" data-testid="tokens-guide">How tokens and scopes work</a>
      </div>
    </EmptyState>
    <div v-else class="-mx-5 overflow-x-auto" data-testid="token-list">
      <div role="table" aria-label="API tokens" :aria-rowcount="list.length + 1" class="min-w-[780px]">
        <div role="row" class="data-head grid h-10 items-center gap-3 px-4" :class="cols">
          <span role="columnheader">Name</span>
          <span role="columnheader">Scope</span>
          <span role="columnheader">Created</span>
          <span role="columnheader" title="kept in memory: reads never again after the gateway restarts">Last used</span>
          <span role="columnheader">Expires</span>
          <span role="columnheader"><span class="sr-only">Actions</span></span>
        </div>
        <TokenRow v-for="t in list" :key="t.id" :token="t" :now="now" :cols="cols" />
      </div>
    </div>
  </SectionCard>
  <p class="m-0 text-xs text-text-3" data-testid="tokens-footnote">
    The web app signs in with your session, not with a token: revoking a token never logs you out here. Last use is kept in memory and reads "never" again after the gateway
    restarts.
  </p>

  <TokenDialog v-model:open="newOpen" @busy="creating = $event" />
</template>
