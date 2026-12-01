<script lang="ts">
// A client with "export once" loses its private key on the gateway with its first export, so the text
// of that export is the only copy. It must not be lost to a dialog closed before the answer came: while
// such an export is in flight, a new opening for the same client waits for it instead of exporting again
// (which would only get the placeholder), and an answer no opening showed is kept for the next one.
// Both live outside the component, so a dialog unmounted meanwhile loses nothing either.
const inFlight = new Map<string, Promise<string>>();
const unseen = new Map<string, string>();
const shown = new WeakSet<Promise<string>>();
</script>

<script setup lang="ts">
// The configuration of a WireGuard client (plan §2.2.1 "Keys and export", M14 "QR dialog and config
// download"): the dialog downloads the wg-quick configuration once (`GET …/clients/{id}/export`, audited
// by the gateway) and shows it as a QR code for phones and tablets, as a .conf file to save and as text to
// copy into the clipboard (#167, for the WireGuard app on a desktop or a remote shell). All three come
// from that one text, so the code, the file and the copied text are the same, and a client with "export
// once" is exported once only: copying never exports again. The configuration holds the client's private
// key: the dialog says so. A copy that failed (no clipboard and no fallback) opens the text and selects
// it for Ctrl+C, and points to the download.
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue';
import { errorMessage } from '../../api/fetcher';
import { exportWireGuardClient } from '../../api/generated/hooks/wireguard/wireguard';
import type { WireGuardClientView } from '../../api/generated/model';
import { copyRawSelection, selectContents } from '../../lib/clipboard';
import { downloadText } from '../../lib/download';
import { qrMatrix, qrPath } from '../../lib/qr';
import { useApiPanelStore } from '../../stores/apiPanel';
import CopyButton from '../ui/CopyButton.vue';
import DisclosureButton from '../ui/DisclosureButton.vue';
import ModalDialog from '../ui/ModalDialog.vue';

const props = defineProps<{
  network: string;
  client: WireGuardClientView | undefined;
  /** Where the focus goes when the dialog closes, for an opening no control made (ModalDialog's returnFocus). */
  returnFocus?: string;
}>();
const open = defineModel<boolean>('open', { required: true });
const apiPanel = useApiPanelStore();

const conf = ref<string>();
const error = ref('');
const loading = ref(false);
const showText = ref(false);
const copyError = ref(false);
const textEl = ref<HTMLElement>();
const textId = `${useId()}-text`;

// Each opening counts: an export that answers after the dialog was closed, or reopened for another
// client, belongs to an opening that is over and is dropped, so the dialog never shows another
// client's code or file under this client's name (an export-once text is kept, see above).
let opening = 0;
// An unmounted dialog shows nothing, though its `open` stays as it was (the parent, ClientsCard, is torn down with
// it: another hub, another page, while the configuration that opened by itself is still exporting): its opening is
// over, so an export-once answer that comes after goes to `unseen` for the next opening, not into a dead dialog.
onBeforeUnmount(() => {
  opening++;
});

function show(c: WireGuardClientView, text: string) {
  conf.value = text;
  apiPanel.record(`Configuration of ${c.config.name}`, [
    { method: 'GET', path: `/networks/${props.network}/clients/${c.id}/export?format=conf`, note: 'the wg-quick configuration (secret; png and svg give the QR code)' },
  ]);
}

watch(open, async (o) => {
  const mine = ++opening;
  conf.value = undefined;
  error.value = '';
  showText.value = false;
  copyError.value = false;
  loading.value = false;
  const c = props.client;
  if (!o || !c) return;
  const key = `${props.network}/${c.id}`;
  const kept = unseen.get(key);
  if (kept !== undefined) {
    unseen.delete(key);
    show(c, kept);
    return;
  }
  loading.value = true;
  const current = () => mine === opening && open.value && props.client?.id === c.id;
  const once = !!c.config.key?.export_once;
  let p = inFlight.get(key);
  if (!p) {
    p = exportWireGuardClient(props.network, c.id, { format: 'conf' }).then((body) => (typeof body === 'string' ? body : body.text()));
    if (once) {
      inFlight.set(key, p);
      const done = () => inFlight.delete(key);
      p.then(done, done);
    }
  }
  try {
    const text = await p;
    if (!current()) {
      if (once && !shown.has(p) && !text.includes('<PRIVATE_KEY>')) unseen.set(key, text);
      return;
    }
    shown.add(p);
    unseen.delete(key);
    show(c, text);
  } catch (e) {
    if (current()) error.value = errorMessage(e);
  } finally {
    if (mine === opening) loading.value = false;
  }
});

const qr = computed(() => {
  if (!conf.value) return undefined;
  try {
    const m = qrMatrix(conf.value);
    return { size: m.size + 8, path: qrPath(m, 4) };
  } catch {
    return undefined;
  }
});
const placeholder = computed(() => !!conf.value?.includes('<PRIVATE_KEY>'));
const fileName = computed(() => `${props.client?.config.name ?? 'client'}.conf`);

function download() {
  if (conf.value) downloadText(conf.value, fileName.value);
}

async function copyFailed() {
  copyError.value = true;
  showText.value = true;
  await nextTick();
  if (textEl.value) selectContents(textEl.value);
}
</script>

<template>
  <ModalDialog
    v-model:open="open"
    :title="`Configuration of ${client?.config.name ?? ''}`"
    description="Scan the code with the WireGuard app, or save the file for wg-quick."
    width="560px"
    :return-focus="returnFocus"
  >
    <div class="flex flex-col gap-4" data-testid="client-config">
      <p v-if="loading" class="m-0 text-sm text-text-2" role="status">Exporting the configuration…</p>
      <p v-if="error" class="field-error m-0" role="alert">The gateway did not export it: {{ error }}</p>
      <template v-if="conf">
        <p v-if="copyError" class="field-error m-0" role="alert" data-testid="client-copy-failed">
          Copying failed: the text below is selected, copy it with Ctrl+C, or use Download {{ fileName }}.
        </p>
        <div class="rounded-md border border-fault-border bg-fault-tint px-3 py-2 text-[13px] text-fault-text" role="note">
          <template v-if="placeholder">
            The gateway holds no private key for this client: the configuration has the placeholder &lt;PRIVATE_KEY&gt;, to be replaced by the
            key the client keeps.
          </template>
          <template v-else>
            This configuration contains the client's private key: whoever has the code, the file or the copied text can join the tunnel as {{ client?.config.name }}.
            <template v-if="client?.config.key?.export_once"> The gateway deletes the key after this export: save the file now.</template>
          </template>
        </div>
        <div class="flex justify-center">
          <svg
            v-if="qr"
            :viewBox="`0 0 ${qr.size} ${qr.size}`"
            width="300"
            height="300"
            role="img"
            :aria-label="`QR code of the configuration of ${client?.config.name}`"
            shape-rendering="crispEdges"
            data-testid="client-qr"
          >
            <rect :width="qr.size" :height="qr.size" fill="#ffffff" />
            <path :d="qr.path" fill="#000000" />
          </svg>
          <p v-else class="m-0 text-sm text-block-text">The configuration is too long for a QR code; save the file instead.</p>
        </div>
        <DisclosureButton v-model:open="showText" :controls="textId">
          {{ showText ? 'Hide the configuration text' : 'Show the configuration text' }}
        </DisclosureButton>
        <pre v-if="showText" :id="textId" ref="textEl" class="mono m-0 overflow-auto rounded-lg border border-border bg-bg p-3 text-xs leading-relaxed text-[#d9dee5]" data-testid="client-conf-text" @copy="copyRawSelection">{{ conf }}</pre>
      </template>
    </div>
    <template #footer>
      <button type="button" class="btn" @click="open = false">Close</button>
      <CopyButton :text="conf" :disabled="!conf" @copied="copyError = false" @failed="copyFailed" />
      <button type="button" class="btn btn-primary" :disabled="!conf" @click="download">Download {{ fileName }}</button>
    </template>
  </ModalDialog>
</template>
