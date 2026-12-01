<script setup lang="ts">
// The layout of a logged-in page (plan §2.17): navigation, the page, and the states every screen
// must handle above it — safe mode (red, full width), offline (live data greyed out with the time
// it was last updated) and commit-confirm (orange countdown with Confirm and Roll back now). The
// event stream lives as long as the shell.
//
// One scroll container (issue #165): the shell fills the visible height of the window (dvh, so a
// mobile browser's address bar does not add a scroll of the document; vh where dvh is not known)
// and only <main> scrolls the page. The shell and <main> are positioned, so an absolutely
// positioned element of a page (the sr-only texts of tables, chart overlays) is laid out in them
// and scrolls with the page, instead of in the document, which it would make scroll as well.
import { useQueryClient } from '@tanstack/vue-query';
import { computed, onMounted, onUnmounted, ref, watch } from 'vue';
import { errorMessage } from '../../api/fetcher';
import { confirmRevision, rollbackRevision } from '../../api/generated/hooks/revisions/revisions';
import { startEventStream } from '../../composables/eventStream';
import { useGatewayState } from '../../composables/gateway';
import { formatClock } from '../../lib/format';
import { useAddedClientsStore } from '../../stores/addedClients';
import { useConnectionStore } from '../../stores/connection';
import { useToastStore } from '../../stores/toasts';
import DraftChanges from '../apply/DraftChanges.vue';
import AppBanner from '../ui/AppBanner.vue';
import CountdownBanner from '../ui/CountdownBanner.vue';
import SidebarNav from './SidebarNav.vue';

const queryClient = useQueryClient();
const connection = useConnectionStore();
const toasts = useToastStore();
const state = useGatewayState();
const addedClients = useAddedClientsStore();

let stop: (() => void) | undefined;
onMounted(() => (stop = startEventStream(queryClient)));
onUnmounted(() => stop?.());

// a revision that waited for confirmation and is rolled back takes the clients it added along: their
// configuration does not open (#167; the event stream says so too, this covers the polling of the state).
// Also when a client is armed: the state may show its revision waiting before the apply's answer is in.
watch(
  [() => state.data.value, () => addedClients.awaiting],
  ([s]) => {
    if (s) addedClients.settle(s);
  },
  { immediate: true },
);

const pending = computed(() => state.data.value?.pending_confirm);
const confirming = ref(false);

async function confirm() {
  const rev = pending.value?.revision;
  if (rev === undefined) return;
  confirming.value = true;
  try {
    await confirmRevision(rev);
    toasts.push('success', `Revision ${rev} confirmed`, 'It is the last known good revision now.');
    // the confirmed revision is the active one now: the views of the configuration change with it
    await Promise.all(
      ['state', 'revisions', 'networks', 'devices', 'groups', 'rules', 'faults', 'profiles', 'scenarios', 'uplink', 'routing'].map((k) => queryClient.invalidateQueries({ queryKey: [k] })),
    );
  } catch (e) {
    toasts.push('error', `Revision ${rev} could not be confirmed`, errorMessage(e));
  } finally {
    confirming.value = false;
  }
}

const rollingBack = ref(false);

/** "Roll back now" (plan §2.17 "Commit-confirm"): the rollback the deadline would run, at once. */
async function rollBack() {
  const rev = pending.value?.revision;
  if (rev === undefined) return;
  rollingBack.value = true;
  try {
    await rollbackRevision(rev);
    // the event's toast says which revision is active again
    await queryClient.invalidateQueries({ queryKey: ['state'] });
  } catch (e) {
    toasts.push('error', `Revision ${rev} could not be rolled back`, errorMessage(e));
  } finally {
    rollingBack.value = false;
  }
}

function expired() {
  // the gateway rolls back at the deadline; the event says so, the state shows the result
  void queryClient.invalidateQueries({ queryKey: ['state'] });
}
</script>

<template>
  <div class="relative flex h-screen overflow-hidden bg-bg supports-[height:100dvh]:h-dvh">
    <SidebarNav />
    <div class="flex min-w-0 flex-1 flex-col">
      <AppBanner v-if="state.data.value?.safe_mode" kind="safe-mode" title="Safe mode: forwarding is disabled.">
        {{ state.data.value.safe_mode_reason || 'The configuration could not be applied at start.' }}
        Only management access works.
        <a href="https://github.com/Andste82/chaos-gateway/blob/main/docs/recovery.md#safe-mode" target="_blank" rel="noopener"
          >How to recover</a
        >
      </AppBanner>
      <AppBanner v-if="connection.offline" kind="offline" title="The gateway does not answer.">
        Live data is not updated.
        <span data-testid="last-updated">Last updated {{ connection.lastUpdated ? formatClock(connection.lastUpdated) : 'never' }}.</span>
      </AppBanner>
      <CountdownBanner
        v-if="pending?.deadline"
        :deadline="pending.deadline"
        :text="`Revision ${pending.revision} is applied and waits for confirmation; without it the gateway rolls back.`"
        @expired="expired"
      >
        <button type="button" class="btn btn-sm" :disabled="confirming || rollingBack || connection.offline" @click="rollBack">
          {{ rollingBack ? 'Rolling back…' : 'Roll back now' }}
        </button>
        <button type="button" class="btn btn-primary btn-sm" :disabled="confirming || rollingBack || connection.offline" @click="confirm">
          {{ confirming ? 'Confirming…' : 'Confirm' }}
        </button>
      </CountdownBanner>
      <main
        class="relative flex min-h-0 flex-1 flex-col gap-5 overflow-auto px-8 py-6"
        :class="{ stale: connection.offline }"
        data-testid="page"
      >
        <RouterView />
        <DraftChanges />
      </main>
    </div>
  </div>
</template>
