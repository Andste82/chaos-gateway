<script setup lang="ts">
// The one-time display of an API token just made (issue #169): the value, a line that sets the variables chaosctl
// reads and a curl line that checks the token, each with its copy button, and the hints that fit this page's address.
// The gateway keeps only the token's hash, so this is the only time the value is shown. Everything made from the value
// lives in this component only: TokenDialog stays mounted while it is closed, and Reka unmounts the dialog's slot on
// every way out (Done, Escape, the X, an unmount of the page), so these strings are dropped with it. On `pagehide` the
// text of the three blocks is blanked at once, before Vue's next patch, so a back-forward cache snapshot holds no value.
//
// This replaces the form, and with it the Create token button that had the focus: on its mount the focus goes to Copy
// token, which has the one-time warning as its description, so a keyboard or screen reader user lands on the value's
// copy and hears that it is shown once (without it the focus would fall to the bare dialog and nothing says so).
import { computed, onBeforeUnmount, onMounted, ref, useId } from 'vue';
import { useGetCertificate } from '../../api/generated/hooks/system/system';
import type { TokenScope } from '../../api/generated/model';
import { copyRawSelection, selectContents } from '../../lib/clipboard';
import { tokenHints, tokenSnippets } from '../../lib/tokens';
import CopyButton from '../ui/CopyButton.vue';

const props = defineProps<{ value: string; name: string; scope: TokenScope; origin: string }>();

// Over https the export line pins the gateway's own self-signed certificate (`GET /system/certificate`, scope read),
// without which chaosctl refuses it. The certificate is no secret and may be cached.
const https = new URL(props.origin).protocol === 'https:';
const certificate = useGetCertificate({ query: { enabled: https, staleTime: 60_000, retry: false } });
const fingerprint = computed(() => (https && certificate.data.value?.self_signed ? certificate.data.value.fingerprint_sha256 : undefined));
// a computed, not a one-off in setup: the fingerprint comes with an answer after the mount; it dies with this component
const snippets = computed(() => tokenSnippets(props.value, props.origin, fingerprint.value));
const hints = computed(() => tokenHints(props.origin, !!fingerprint.value));

const copyError = ref(false);
const valueEl = ref<HTMLElement>();
const envEl = ref<HTMLElement>();
const curlEl = ref<HTMLElement>();

function copyFailed(el: HTMLElement | undefined) {
  copyError.value = true;
  if (el) selectContents(el);
}

function blank() {
  for (const el of [valueEl.value, envEl.value, curlEl.value]) if (el) el.textContent = '';
}

const onceId = useId();
const copyToken = ref<InstanceType<typeof CopyButton>>();
onMounted(() => {
  window.addEventListener('pagehide', blank);
  copyToken.value?.focus();
});
onBeforeUnmount(() => window.removeEventListener('pagehide', blank));
</script>

<template>
  <div class="flex flex-col gap-4" data-testid="token-result">
    <p class="m-0 rounded-md border border-fault-border bg-fault-tint px-3 py-2 text-[13px] text-fault-text" role="note" :id="onceId" data-testid="token-once">
      Copy the token now. The gateway keeps only its hash and cannot show it again; closing this dialog removes it from the page.
    </p>
    <p v-if="copyError" class="field-error m-0" role="alert" data-testid="token-copy-failed">Copying failed: the text is selected, copy it with Ctrl+C.</p>

    <div>
      <div class="mb-1.5 flex items-center justify-between gap-3">
        <span class="label !mb-0">Token <span class="mono font-normal text-text-3">· {{ name }}, scope {{ scope }}</span></span>
        <CopyButton
          ref="copyToken"
          :text="value"
          label="Copy token"
          class="btn-sm"
          :aria-describedby="onceId"
          data-testid="token-copy"
          @copied="copyError = false"
          @failed="copyFailed(valueEl)"
        />
      </div>
      <pre
        ref="valueEl"
        class="mono m-0 rounded-md border border-border bg-bg p-3 text-xs leading-relaxed break-all whitespace-pre-wrap select-all text-[#d9dee5]"
        data-testid="token-value"
        @copy="copyRawSelection"
        >{{ value }}</pre
      >
    </div>

    <div>
      <div class="mb-1.5 flex items-center justify-between gap-3">
        <span class="label !mb-0">For chaosctl</span>
        <CopyButton :text="snippets.env" label="Copy for chaosctl" class="btn-sm" data-testid="token-copy-env" @copied="copyError = false" @failed="copyFailed(envEl)" />
      </div>
      <pre
        ref="envEl"
        class="mono m-0 rounded-md border border-border bg-bg p-3 text-xs leading-relaxed break-all whitespace-pre-wrap text-[#d9dee5]"
        data-testid="token-env"
        @copy="copyRawSelection"
        >{{ snippets.env }}</pre
      >
    </div>

    <div>
      <div class="mb-1.5 flex items-center justify-between gap-3">
        <span class="label !mb-0">Check it with curl <span class="font-normal text-text-3">· after the line above</span></span>
        <CopyButton :text="snippets.curl" label="Copy curl" class="btn-sm" data-testid="token-copy-curl" @copied="copyError = false" @failed="copyFailed(curlEl)" />
      </div>
      <pre
        ref="curlEl"
        class="mono m-0 rounded-md border border-border bg-bg p-3 text-xs leading-relaxed break-all whitespace-pre-wrap text-[#d9dee5]"
        data-testid="token-curl"
        @copy="copyRawSelection"
        >{{ snippets.curl }}</pre
      >
    </div>

    <ul class="m-0 flex list-disc flex-col gap-1 pl-5 text-[13px] text-text-2">
      <li v-for="h in hints" :key="h.id" :data-testid="`token-hint-${h.id}`">{{ h.text }}</li>
    </ul>
  </div>
</template>
