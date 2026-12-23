<script setup lang="ts">
// The Activity screen (issue #180; plan §2.13, §2.17): two tabs. "Audit log" is who changed what, when and through
// which channel (`GET /audit`), newest first, a page of 100 at a time, with the filters of the gateway kept in the
// address, and a download of what they match (`GET /audit/export`, JSON Lines, itself recorded). "Live events" are
// the events of the stream since the web app was opened: the gateway keeps no history of them. The audit log names
// the logins with their addresses and the tokens, so the screen needs the scope `full`; the sidebar shows it only then.
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import PageHeader from '../components/layout/PageHeader.vue';
import EmptyState from '../components/ui/EmptyState.vue';
import LoadError from '../components/ui/LoadError.vue';
import SectionCard from '../components/ui/SectionCard.vue';
import { useAuditLog } from '../composables/gateway';
import { useNow } from '../composables/useNow';
import {
  actionFamilies,
  actionText,
  actionTone,
  activityLink,
  actorLink,
  actorText,
  auditExportUrl,
  auditFiltered,
  auditFiltersOf,
  auditParams,
  auditQueryOf,
  formatStamp,
  noAuditFilters,
  objectKinds,
  objectText,
  sinceChoices,
  type AuditFilters,
} from '../lib/activity';
import { gatewayNow } from '../lib/clock';
import { focusAfterUpdate } from '../lib/focus';
import { formatAgo, formatCount } from '../lib/format';
import { eventLink, objectLink } from '../lib/links';
import { useApiScreen } from '../stores/apiPanel';
import { useEventStore } from '../stores/events';
import { useSessionStore } from '../stores/session';

const route = useRoute();
const router = useRouter();
const session = useSessionStore();
const events = useEventStore();
const now = useNow(10_000);
const full = computed(() => session.session?.scope === 'full');

// ---- the tab, in the address (?tab=live)
const tab = computed<'audit' | 'live'>(() => (route.query.tab === 'live' ? 'live' : 'audit'));
function selectTab(t: 'audit' | 'live') {
  if (t === tab.value) return;
  void router.replace({ query: t === 'live' ? { tab: 'live' } : auditQueryOf(applied.value) });
}

// ---- the filters, in the address; a typed field settles for 300 ms before it is asked for
const filters = ref<AuditFilters>(auditFiltersOf(route.query));
const applied = ref<AuditFilters>({ ...filters.value });
// `since` counts back from the moment the filters were applied, so the key of the list does not change every second
const params = ref(auditParams(applied.value, gatewayNow()));
let settle: ReturnType<typeof setTimeout> | undefined;
watch(
  filters,
  (f) => {
    clearTimeout(settle);
    settle = setTimeout(() => {
      applied.value = { ...f };
      params.value = auditParams(f, gatewayNow());
      if (tab.value === 'audit') void router.replace({ query: auditQueryOf(f) });
    }, 300);
  },
  { deep: true },
);
onBeforeUnmount(() => clearTimeout(settle));
// a link of an entry (its revision, its actor) or Back changes the address: the filters follow it
watch(
  () => route.query,
  (q) => {
    if (tab.value !== 'audit') return;
    const next = auditFiltersOf(q);
    if (JSON.stringify(auditQueryOf(next)) === JSON.stringify(auditQueryOf(applied.value))) return;
    clearTimeout(settle);
    filters.value = next;
    applied.value = { ...next };
    params.value = auditParams(next, gatewayNow());
  },
);
function clearFilters() {
  filters.value = noAuditFilters();
}

// ---- the audit log
const audit = useAuditLog(
  () => params.value,
  () => full.value && tab.value === 'audit',
);
const entries = computed(() => (audit.data.value?.pages ?? []).flatMap((p) => p.items));
function showOlder() {
  void audit.fetchNextPage().then(() => {
    if (!audit.hasNextPage.value) focusAfterUpdate('[data-testid="audit-count"]');
  });
}
const exportUrl = computed(() => auditExportUrl(applied.value, gatewayNow()));
const cols = 'grid-cols-[minmax(150px,auto)_minmax(150px,1fr)_60px_minmax(220px,1.6fr)_minmax(150px,1fr)_minmax(160px,1.4fr)]';
const toneClass = (a: string) => ({ block: 'text-block-text', fault: 'text-fault-text', normal: 'text-text' })[actionTone(a)];

// ---- the live events
const live = computed(() => events.recent);

const needsFull = 'Needs the scope full: the audit log names the logins with their addresses and the API tokens.';
const retention = 'The gateway keeps an entry for as long as the setting settings.retention.audit says (one year by default) and at most 100,000 entries; past that, the oldest half goes, renewals and diagnostics first.';

useApiScreen('the activity', () => [
  { method: 'GET', path: `/audit${Object.keys(params.value).length ? '?' + new URLSearchParams(Object.entries(params.value).map(([k, v]) => [k, String(v)])).toString() : ''}`, note: 'newest first, cursor and limit page; needs the scope full' },
  { method: 'GET', path: '/audit/export', note: 'the same filters, JSON Lines, oldest first; the export is itself recorded' },
  { method: 'GET', path: '/events', note: 'Server-Sent Events: the live events; the gateway keeps no history of them' },
]);
</script>

<template>
  <PageHeader title="Activity" />
  <p class="-mt-3 mb-0 text-[13px] text-text-3">Who changed what, when and how · the events of the gateway since this page was opened</p>

  <div role="tablist" aria-label="Activity" class="flex gap-1.5">
    <button
      v-for="t in [
        { value: 'audit', label: 'Audit log' },
        { value: 'live', label: 'Live events' },
      ] as const"
      :id="`activity-tab-${t.value}`"
      :key="t.value"
      type="button"
      role="tab"
      :aria-selected="tab === t.value"
      :aria-controls="`activity-panel-${t.value}`"
      :tabindex="tab === t.value ? 0 : -1"
      class="h-[34px] cursor-pointer rounded-full border px-3 text-[13px]"
      :class="tab === t.value ? 'border-accent-strong bg-accent-tint text-[#cfe6ff]' : 'border-border-strong bg-surface text-text-2 hover:text-text'"
      :data-testid="`activity-tab-${t.value}`"
      @click="selectTab(t.value)"
      @keydown.right.prevent="selectTab('live')"
      @keydown.left.prevent="selectTab('audit')"
    >
      {{ t.label }}
    </button>
  </div>

  <div v-if="tab === 'audit'" id="activity-panel-audit" role="tabpanel" aria-labelledby="activity-tab-audit">
    <SectionCard title="Audit log">
      <template v-if="full" #actions>
        <!-- a plain link: the gateway answers with Content-Disposition, so the browser saves its file under the gateway's name
             (no download attribute, as for a capture and the test CA) -->
        <a class="btn btn-sm" :href="exportUrl" data-testid="audit-export">Download</a>
      </template>
      <p v-if="!full" class="m-0 text-sm text-text-2" role="note" data-testid="audit-needs-full">{{ needsFull }}</p>
      <template v-else>
        <div class="grid grid-cols-[repeat(auto-fill,minmax(170px,1fr))] items-start gap-3" role="search" aria-label="Filter the audit log">
          <div>
            <label class="label" for="audit-action">Action</label>
            <select id="audit-action" v-model="filters.action" class="input" data-testid="audit-action">
              <option value="">All actions</option>
              <option v-for="f in actionFamilies" :key="f.value" :value="f.value">{{ f.label }}</option>
              <option v-if="filters.action.includes('.')" :value="filters.action">{{ actionText(filters.action) }}</option>
            </select>
          </div>
          <div>
            <label class="label" for="audit-actor-type">Actor</label>
            <select id="audit-actor-type" v-model="filters.actorType" class="input" data-testid="audit-actor-type">
              <option value="">Anyone</option>
              <option value="user">The admin user</option>
              <option value="token">An API token</option>
              <option value="run">A run</option>
              <option value="system">The system</option>
            </select>
          </div>
          <div>
            <label class="label" for="audit-actor">Actor name or id</label>
            <input id="audit-actor" v-model="filters.actor" class="input mono" maxlength="128" autocomplete="off" placeholder="nightly" data-testid="audit-actor" />
          </div>
          <div>
            <label class="label" for="audit-via">Via</label>
            <select id="audit-via" v-model="filters.via" class="input" data-testid="audit-via">
              <option value="">Any</option>
              <option value="ui">Web app</option>
              <option value="api">API</option>
              <option value="cli">chaosctl or host CLI</option>
              <option value="system">System</option>
            </select>
          </div>
          <div>
            <label class="label" for="audit-object-kind">Object</label>
            <select id="audit-object-kind" v-model="filters.objectKind" class="input" data-testid="audit-object-kind">
              <option value="">Any object</option>
              <option v-for="k in objectKinds" :key="k.value" :value="k.value">{{ k.label }}</option>
              <option v-if="filters.objectKind && !objectKinds.some((k) => k.value === filters.objectKind)" :value="filters.objectKind">{{ filters.objectKind }}</option>
            </select>
          </div>
          <div v-if="filters.objectKind">
            <label class="label" for="audit-object-id">Object id</label>
            <input id="audit-object-id" v-model="filters.objectId" class="input mono" maxlength="128" autocomplete="off" data-testid="audit-object-id" />
          </div>
          <div>
            <label class="label" for="audit-since">Time</label>
            <select id="audit-since" v-model="filters.since" class="input" data-testid="audit-since">
              <option value="">Any time</option>
              <option v-for="c in sinceChoices" :key="c.value" :value="c.value">{{ c.label }}</option>
            </select>
          </div>
        </div>
        <p v-if="applied.revision" class="m-0 flex items-center gap-2 text-[13px] text-text-2" data-testid="audit-revision-filter">
          Entries about revision {{ applied.revision }}
          <button type="button" class="btn btn-sm" @click="filters.revision = ''">Show all revisions</button>
        </p>

        <p v-if="audit.isPending.value" class="m-0 text-sm text-text-2" role="status">Loading the audit log…</p>
        <LoadError v-else-if="audit.error.value && !audit.data.value" :error="audit.error.value" what="The audit log is not loaded" :retry="audit.refetch" />
        <EmptyState v-else-if="entries.length === 0 && auditFiltered(applied)" text="No entry matches these filters." data-testid="audit-none-match">
          <button type="button" class="btn" @click="clearFilters">Clear the filters</button>
        </EmptyState>
        <EmptyState v-else-if="entries.length === 0" text="Nothing is recorded yet." data-testid="audit-empty" />
        <template v-else>
          <LoadError v-if="audit.error.value" :error="audit.error.value" what="The audit log is not updating" :retry="audit.refetch" />
          <div class="-mx-5 overflow-x-auto" data-testid="audit-list">
            <div role="table" aria-label="Audit log" :aria-rowcount="entries.length + 1" class="min-w-[1000px]">
              <div role="row" class="data-head grid h-10 items-center gap-3 px-4" :class="cols">
                <span role="columnheader">Time</span>
                <span role="columnheader">Actor</span>
                <span role="columnheader">Via</span>
                <span role="columnheader">Action</span>
                <span role="columnheader">Object</span>
                <span role="columnheader">Detail</span>
              </div>
              <div v-for="e in entries" :key="e.id" role="row" class="grid min-h-11 items-center gap-3 border-t border-border px-4 py-1.5 text-sm" :class="cols" data-testid="audit-entry">
                <span role="cell" class="mono text-xs" :title="e.time">
                  {{ formatStamp(e.time) }}<br /><span class="text-text-3">{{ formatAgo(e.time, now) }}</span>
                </span>
                <span role="cell" class="min-w-0 break-words">
                  <RouterLink v-if="actorLink(e.actor)" :to="actorLink(e.actor)!" class="hover:underline">{{ actorText(e.actor) }}</RouterLink>
                  <template v-else>{{ actorText(e.actor) }}</template>
                </span>
                <span role="cell" class="mono text-xs text-text-2">{{ e.via }}</span>
                <span role="cell" class="min-w-0">
                  <span :class="toneClass(e.action)" data-testid="audit-action-text">{{ actionText(e.action) }}</span>
                  <template v-if="e.revision">
                    ·
                    <RouterLink :to="activityLink({ revision: String(e.revision) })" class="hover:underline" :data-testid="`audit-revision-${e.revision}`">revision {{ e.revision }}</RouterLink>
                  </template>
                  <br /><span class="mono text-xs text-text-3">{{ e.action }}</span>
                </span>
                <span role="cell" class="min-w-0 break-words">
                  <RouterLink v-if="e.object && objectLink(e.object.kind, e.object.id)" :to="objectLink(e.object.kind, e.object.id)!" class="hover:underline">{{ objectText(e) }}</RouterLink>
                  <template v-else>{{ objectText(e) || '—' }}</template>
                </span>
                <span role="cell" class="mono min-w-0 text-xs break-words text-text-2">{{ e.detail || '—' }}</span>
              </div>
            </div>
          </div>
          <div class="flex flex-wrap items-center justify-between gap-3 text-[13px] text-text-3">
            <span data-testid="audit-count" tabindex="-1">{{ formatCount(entries.length) }} entr{{ entries.length === 1 ? 'y' : 'ies' }}{{ audit.hasNextPage.value ? ' so far' : '' }}, newest first</span>
            <button v-if="audit.hasNextPage.value" type="button" class="btn btn-sm" :disabled="audit.isFetchingNextPage.value" data-testid="audit-older" @click="showOlder">
              {{ audit.isFetchingNextPage.value ? 'Loading…' : 'Show older' }}
            </button>
          </div>
        </template>
      </template>
    </SectionCard>
    <p v-if="full" class="mt-3 mb-0 text-xs text-text-3" data-testid="audit-retention">{{ retention }} Times are in this browser's time zone.</p>
  </div>

  <div v-else id="activity-panel-live" role="tabpanel" aria-labelledby="activity-tab-live">
    <SectionCard title="Live events">
      <EmptyState v-if="live.length === 0" text="No event since the web app was opened. Events appear here as the gateway sends them." data-testid="live-empty" />
      <ol v-else class="m-0 list-none p-0" aria-live="polite" data-testid="live-events">
        <li v-for="e in live" :key="e.id" class="grid grid-cols-[150px_200px_1fr] gap-3 border-t border-border py-2 text-sm first:border-t-0" data-testid="live-event">
          <span class="mono text-xs text-text-3" :title="e.time">{{ formatStamp(e.time) }}</span>
          <span class="mono text-xs text-text-2">{{ e.type }}</span>
          <span class="min-w-0 break-words">
            <RouterLink v-if="eventLink(e)" :to="eventLink(e)!" class="hover:underline">{{ e.message || e.type.replace(/_/g, ' ') }}</RouterLink>
            <template v-else>{{ e.message || e.type.replace(/_/g, ' ') }}</template>
          </span>
        </li>
      </ol>
    </SectionCard>
    <p class="mt-3 mb-0 text-xs text-text-3" data-testid="live-note">
      The last 200 events since the web app was opened, newest first. The gateway keeps no history of its events; the events of a run are in its report.
    </p>
  </div>
</template>
