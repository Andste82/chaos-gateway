<script setup lang="ts">
// One API token in the list (issue #169): its name with the first characters of its id (names may repeat, the id
// tells them apart), its scope, when it was made, when it was last used ("never" when not since the gateway started)
// and when it expires, an expired one marked as such against the gateway's clock, and Revoke. Never its value: the
// gateway keeps only its hash and lists it without one.
import { computed } from 'vue';
import type { ApiToken } from '../../api/generated/model';
import { formatAgo } from '../../lib/format';
import { expiryState, formatStamp, shortId } from '../../lib/tokens';
import TokenActions from './TokenActions.vue';

const props = defineProps<{ token: ApiToken; now: Date; cols: string }>();

const expiry = computed(() => expiryState(props.token, props.now));
</script>

<template>
  <div role="row" class="data-row grid items-center gap-3 px-4 py-2.5 text-sm" :class="cols" data-testid="token-row" :data-token="token.id" :data-name="token.name">
    <span role="cell" class="flex min-w-0 flex-col items-start gap-0.5">
      <span class="mono max-w-full min-w-0 truncate" :title="token.name" data-testid="token-name">{{ token.name }}</span>
      <span class="mono text-xs text-text-3" :title="`id ${token.id}`">{{ shortId(token.id) }}</span>
    </span>
    <span role="cell">
      <span
        class="mono rounded border px-1.5 text-xs"
        :class="token.scope === 'full' ? 'border-fault-border bg-fault-tint text-fault-text' : 'border-border text-text-2'"
        data-testid="token-scope"
        >{{ token.scope }}</span
      >
    </span>
    <span role="cell" class="text-[13px] text-text-2" data-testid="token-created">
      <span class="mono">{{ formatStamp(token.created_at) }}</span>
      <span class="block text-xs text-text-3">{{ formatAgo(token.created_at, now) }}</span>
    </span>
    <span role="cell" class="text-[13px]" :class="token.last_used_at ? 'text-text-2' : 'text-text-3'" data-testid="token-last-used">{{ formatAgo(token.last_used_at, now) }}</span>
    <span role="cell" class="flex min-w-0 flex-col items-start gap-0.5 text-[13px]" data-testid="token-expires">
      <span
        v-if="expiry.kind === 'expired'"
        class="rounded border border-block-border bg-block-tint px-1.5 text-xs text-block-text"
        title="The gateway refuses this token; revoke it to remove it from the list"
        data-testid="token-expired"
        >Expired</span
      >
      <span v-else :class="expiry.kind === 'never' ? 'text-text-3' : 'text-text-2'">{{ expiry.text }}</span>
      <span v-if="expiry.date" class="mono block text-xs text-text-3">{{ expiry.date }}</span>
    </span>
    <span role="cell" class="flex justify-end"><TokenActions :token="token" :expired="expiry.kind === 'expired'" /></span>
  </div>
</template>
