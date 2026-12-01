<script setup lang="ts">
// A labelled text field (plan §2.17 "Validation"): its problem stands under it and is tied to it
// (aria-invalid, aria-describedby), otherwise a warning that does not stop the change (in the fault
// colour), otherwise its hint. `rows` makes it a text area.
import { computed, useId } from 'vue';

const props = defineProps<{ label: string; error?: string; warning?: string; hint?: string; placeholder?: string; mono?: boolean; rows?: number; disabled?: boolean }>();
const model = defineModel<string>({ required: true });
const uid = useId();
const described = computed(() => (props.error ? `${uid}-error` : props.warning ? `${uid}-warning` : props.hint ? `${uid}-hint` : undefined));
</script>

<template>
  <div>
    <label class="label" :for="uid">{{ label }}</label>
    <textarea
      v-if="rows"
      :id="uid"
      v-model="model"
      class="input !h-auto py-2"
      :class="mono ? 'mono' : ''"
      :rows="rows"
      :placeholder="placeholder"
      :disabled="disabled"
      :aria-invalid="!!error"
      :aria-describedby="described"
    />
    <input
      v-else
      :id="uid"
      v-model="model"
      class="input"
      :class="mono ? 'mono' : ''"
      :placeholder="placeholder"
      :disabled="disabled"
      :aria-invalid="!!error"
      :aria-describedby="described"
    />
    <p v-if="error" :id="`${uid}-error`" class="field-error">{{ error }}</p>
    <p v-else-if="warning" :id="`${uid}-warning`" class="mt-1.5 mb-0 text-xs text-fault-text" data-testid="field-warning">{{ warning }}</p>
    <p v-else-if="hint" :id="`${uid}-hint`" class="mt-1.5 mb-0 text-xs text-text-3">{{ hint }}</p>
  </div>
</template>
