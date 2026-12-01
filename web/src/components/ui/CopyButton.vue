<script lang="ts">
/** How long the button reads "Copied" after a copy. */
export const copiedMs = 2000;
</script>

<script setup lang="ts">
// Copy to clipboard (issue #167): a button that copies `text` (lib/clipboard.ts, with its fallback for
// a page opened over plain HTTP). After a copy it reads "Copied" for two seconds, and a polite live
// region beside it says so to screen readers (beside, not inside: the button's name stays its label).
// A copy that failed is emitted as `failed`, so the dialog can say so, select its text for Ctrl+C and
// point to the download. Attributes go to the button, not to the live region.
import { onBeforeUnmount, ref, watch } from 'vue';
import { copyText } from '../../lib/clipboard';

defineOptions({ inheritAttrs: false });
const props = withDefaults(defineProps<{ text?: string; label?: string; disabled?: boolean }>(), { text: undefined, label: 'Copy to clipboard' });
const emit = defineEmits<{ copied: []; failed: [] }>();

const button = ref<HTMLButtonElement>();
const copied = ref(false);
let timer: ReturnType<typeof setTimeout> | undefined;

function stop() {
  if (timer !== undefined) clearTimeout(timer);
  timer = undefined;
  copied.value = false;
}

async function copy() {
  // copyText comes first, with nothing awaited before it: outside a secure context its fallback needs
  // the click's transient user activation, which Firefox and Safari end at the first await.
  const done = props.text === undefined ? Promise.resolve(false) : copyText(props.text, button.value?.closest<HTMLElement>('[role="dialog"]'));
  const ok = await done;
  stop();
  if (!ok) {
    emit('failed');
    return;
  }
  copied.value = true;
  timer = setTimeout(stop, copiedMs);
  emit('copied');
}

// "Copied" belongs to the text that was copied
watch(() => props.text, stop);
onBeforeUnmount(stop);

/** Moves the focus to the button, for a dialog whose content changes to what is to be copied (the new token, #169). */
defineExpose({ focus: () => button.value?.focus() });
</script>

<template>
  <button ref="button" type="button" class="btn" v-bind="$attrs" :disabled="disabled || text === undefined" @click="copy">{{ copied ? 'Copied' : label }}</button>
  <span class="sr-only" role="status" aria-live="polite">{{ copied ? 'Copied to the clipboard' : '' }}</span>
</template>
