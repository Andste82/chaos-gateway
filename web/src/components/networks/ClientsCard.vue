<script setup lang="ts">
// The clients of a WireGuard hub (plan §2.2.1 "Status per client", M14): name, tunnel address, client
// networks, online state (a handshake younger than 3 min) with the last handshake, the endpoint it is
// seen at and its bytes; a client of the configuration draft is marked NEW until it is applied. Add client
// opens the add-client dialog, Configuration the QR code and the download of a client's configuration.
// A new client the gateway refused says why in its row, and Fix opens it again in the dialog with the
// messages under its fields (plan §2.17 "Validation"); a new client not applied yet can be edited in
// the same dialog or undone on its own. A refused action on a client of the gateway is marked too. A client of the gateway can be renamed
// (#167: the name only; its keys, its tunnel and the device's configuration stay), disabled or
// enabled, get new keys and be deleted (plan §2.2.1; P3-M14-01): each action goes into the
// configuration draft (marked CHANGED or DELETED, Undo takes it back) and through the preview and the
// apply, with commit-confirm where the gateway says the change could lock the admin out (a client of
// a management hub).
// A client the last applies of this tab added opens its configuration here once the gateway lists it
// (#167): after the apply, on a management hub after the confirmation, one client after the other, and
// when the hub's page is opened later if the apply ended elsewhere. That opening is the client's export,
// as when Configuration is pressed; closed, the focus goes to the row's Configuration button.
import { computed, onMounted, ref, watch } from 'vue';
import type { NetworkView, WireGuardClient, WireGuardClientView, WireGuardNetwork } from '../../api/generated/model';
import { firstError, useNetworks, useWireGuardClients } from '../../composables/gateway';
import { useNow } from '../../composables/useNow';
import { formatAgo, formatBytes } from '../../lib/format';
import { keysText, parseIPv4, withEnabled } from '../../lib/networks';
import { anyOverlayOpen } from '../../lib/overlays';
import { useAddedClientsStore } from '../../stores/addedClients';
import { useDraftStore, type EditOrigin } from '../../stores/draft';
import EmptyState from '../ui/EmptyState.vue';
import LoadError from '../ui/LoadError.vue';
import SectionCard from '../ui/SectionCard.vue';
import StatusDot from '../ui/StatusDot.vue';
import AddClientDialog from './AddClientDialog.vue';
import ClientConfigDialog from './ClientConfigDialog.vue';
import RenameClientDialog from './RenameClientDialog.vue';
import RotateKeysDialog from './RotateKeysDialog.vue';
import { refocusAfterSwap } from '../../lib/focus';

const props = defineProps<{ network: NetworkView }>();
const clients = useWireGuardClients(() => props.network.id);
const networks = useNetworks();
const draft = useDraftStore();
const now = useNow(1000);

const wg = computed(() => props.network.config as WireGuardNetwork);

interface Row {
  id: string;
  name: string;
  address: string;
  nets: string[];
  /** The client as the draft has it. */
  client: WireGuardClient;
  enabled: boolean;
  /** The draft gives it new keys. */
  rotated?: boolean;
  /** The name the gateway has, when the draft renames the client. */
  renamedFrom?: string;
  view?: WireGuardClientView;
  mark?: 'NEW' | 'CHANGED' | 'DELETED';
  errors?: Record<string, string>;
}

const rows = computed<Row[]>(() => {
  const out: Row[] = [];
  const server = clients.data.value ?? [];
  const effective = draft.effectiveClients(props.network.id);
  for (const v of server) {
    const edit = draft.clients[v.id];
    // the client as the draft has it (its base revision with the edits); the gateway's view for one the base does not know yet
    const c = effective[v.id] ?? draft.baseClient(props.network.id, v.id) ?? v.config;
    const applied = draft.baseClient(props.network.id, v.id)?.name ?? v.config.name;
    out.push({
      id: v.id,
      name: c.name,
      address: c.address,
      nets: c.client_networks ?? [],
      client: c,
      enabled: c.enabled !== false,
      rotated: !!edit?.client && keysText(edit.client) !== keysText(draft.baseClient(props.network.id, v.id) ?? v.config),
      renamedFrom: edit?.client && edit.client.name !== applied ? applied : undefined,
      view: v,
      mark: edit ? (edit.client === null ? 'DELETED' : 'CHANGED') : undefined,
      // a refused action on a client of the gateway (disable, new keys, delete) is marked as well
      errors: draft.serverErrors[v.id],
    });
  }
  for (const [id, c] of Object.entries(draft.effectiveClients(props.network.id))) {
    if (server.some((v) => v.id === id)) continue;
    out.push({
      id,
      name: c.name,
      address: c.address,
      nets: c.client_networks ?? [],
      client: c,
      enabled: c.enabled !== false,
      mark: id in draft.clients ? 'NEW' : undefined,
      errors: draft.serverErrors[id],
    });
  }
  return out.sort((a, b) => (parseIPv4(a.address) ?? 0) - (parseIPv4(b.address) ?? 0));
});

const adding = ref(false);
/** The client of the draft the dialog fixes; none: the dialog adds a client. */
const fixing = ref<string>();
function add() {
  fixing.value = undefined;
  adding.value = true;
}
function fix(id: string) {
  fixing.value = id;
  adding.value = true;
}
const showing = ref<WireGuardClientView>();
/** The client whose configuration opened by itself (#167): no control opened it, the focus goes to its row's button on close. */
const autoOpened = ref<string>();
const configOpen = computed({
  get: () => !!showing.value,
  set: (v) => {
    if (!v) showing.value = undefined;
  },
});
function showConfig(v: WireGuardClientView) {
  autoOpened.value = undefined;
  showing.value = v;
}

// the client actions: each one an edit of the draft against the client as its base revision has it
function setEnabled(r: Row, enabled: boolean) {
  draft.setClient(props.network.id, r.id, withEnabled(r.client, enabled, draft.baseClient(props.network.id, r.id)));
}
function remove(r: Row) {
  draft.setClient(props.network.id, r.id, null);
}
function undo(r: Row) {
  // a client of the base gets its version back; a new one leaves the draft (the other changes stay)
  draft.setClient(props.network.id, r.id, draft.baseClient(props.network.id, r.id) ?? null);
}
const rotating = ref<Row>();
/** The revision the rotation dialog's client was taken from (a revision applied meanwhile meets the edit in the conflict dialog). */
let rotateOrigin: EditOrigin | undefined;
function startRotate(r: Row) {
  rotateOrigin = draft.editOrigin();
  rotating.value = r;
}
const rotateOpen = computed({
  get: () => !!rotating.value,
  set: (v) => {
    if (!v) rotating.value = undefined;
  },
});
function rotate(c: WireGuardClient) {
  const r = rotating.value;
  if (r) draft.editFrom(rotateOrigin, () => draft.setClient(props.network.id, r.id, c));
}
// the rename (#167): the client as the draft had it when the dialog opened, with the new name; a name back at
// the applied one leaves no change (setClient drops an edit equal to the base)
const renaming = ref<Row>();
let renameOrigin: EditOrigin | undefined;
function startRename(r: Row) {
  renameOrigin = draft.editOrigin();
  renaming.value = r;
}
const renameOpen = computed({
  get: () => !!renaming.value,
  set: (v) => {
    if (!v) renaming.value = undefined;
  },
});
function rename(c: WireGuardClient) {
  const r = renaming.value;
  if (r) draft.editFrom(renameOrigin, () => draft.setClient(props.network.id, r.id, c));
}

// The configuration of a client the last applies added (#167), once the gateway lists it: the view of
// the active revision, never the draft's client, so the export is of what the gateway has. Only while
// no dialog or drawer is open anywhere in the page (a dialog of the card, the drawer, the concurrent-change
// dialog, and the page's own, such as Edit of the network: lib/overlays.ts); the next one opens when this
// one is closed. The store forgets it as it opens, so the 5 s refetch of the list
// never opens it again. Not in the setup: the dialog exports on a change of its `open`, which a value
// set before it is mounted is not.
const added = useAddedClientsStore();
function openAdded() {
  if (showing.value || adding.value || rotating.value || renaming.value || draft.drawerOpen || draft.conflict || anyOverlayOpen()) return;
  const list = clients.data.value;
  if (!list) return;
  const next = added.next(props.network.id, list.map((v) => v.id));
  const view = next && list.find((v) => v.id === next.id);
  if (!next || !view) return;
  added.shown(next.id);
  autoOpened.value = next.id;
  showing.value = view;
}
const returnTo = computed(() => (autoOpened.value ? `[data-config-of="${autoOpened.value}"]` : undefined));
// after the render, so a dialog just closed has seen its `open` go false before the next client's opens it again
watch([() => clients.data.value, () => added.awaiting, showing, adding, rotating, renaming, () => draft.drawerOpen, () => draft.conflict, anyOverlayOpen], openAdded, { flush: 'post' });
onMounted(openAdded);

function handshake(v: WireGuardClientView | undefined): string {
  const at = v?.status.last_handshake;
  return at ? `handshake ${formatAgo(at, now.value)}` : 'no handshake yet';
}
</script>

<template>
  <SectionCard :title="`Clients of ${wg.name}`">
    <template #actions>
      <span class="text-xs text-text-3">online: a handshake in the last 3 min · traffic as the client sees it: ↑ sent, ↓ received</span>
      <button type="button" class="btn btn-primary btn-sm" @click="add">Add client</button>
    </template>
    <p v-if="clients.isLoading.value" class="m-0 text-sm text-text-2">Loading the clients…</p>
    <LoadError v-else-if="firstError(clients)" :error="firstError(clients)" what="The clients are not loaded" :retry="clients.refetch" />
    <EmptyState v-else-if="rows.length === 0" text="No client yet: add one, then scan its QR code or download its configuration.">
      <button type="button" class="btn btn-primary btn-sm" @click="add">Add client</button>
    </EmptyState>
    <table v-else class="w-full border-collapse text-sm" data-testid="clients">
      <thead>
        <tr class="data-head text-left">
          <th class="py-2 font-normal">Name</th>
          <th class="py-2 font-normal">Tunnel address</th>
          <th class="py-2 font-normal">Client networks</th>
          <th class="py-2 font-normal">Status</th>
          <th class="py-2 font-normal">Endpoint</th>
          <th class="py-2 font-normal">Traffic</th>
          <th class="py-2 font-normal"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="r in rows" :key="r.id" class="data-row" :class="r.mark === 'DELETED' ? 'line-through opacity-60' : ''" data-testid="client-row">
          <td class="py-2.5">
            <span class="font-medium">{{ r.name }}</span>
            <span
              v-if="r.mark"
              class="ml-2 rounded border px-1.5 text-xs"
              :class="r.mark === 'DELETED' ? 'border-block-border text-block-text' : 'border-accent-strong text-accent-text'"
              >{{ r.mark }}</span
            >
            <span v-if="r.errors" class="ml-2 rounded border border-block-border px-1.5 text-xs text-block-text">NEEDS FIXING</span>
            <span v-if="!r.enabled" class="ml-2 text-xs text-text-3" data-testid="client-disabled">disabled</span>
            <span v-if="r.renamedFrom" class="mt-1 block text-[13px] text-text-2" data-testid="client-renamed">
              Renamed from {{ r.renamedFrom }} once applied; its tunnel and configuration stay.
            </span>
            <span v-if="r.rotated" class="mt-1 block text-[13px] text-fault-text" data-testid="client-rotated">
              New keys once applied: give the client its new configuration then.
            </span>
            <span v-if="r.errors" class="mt-1 block text-[13px] text-block-text" data-testid="client-refused">The gateway refused it: {{ Object.values(r.errors).join(' ') }}</span>
          </td>
          <td class="mono py-2.5 text-[13px]">{{ r.address }}</td>
          <td class="mono py-2.5 text-[13px]">{{ r.nets.join(', ') || '—' }}</td>
          <td class="py-2.5">
            <template v-if="r.view">
              <StatusDot :tone="r.view.status.online ? 'normal' : 'offline'" :label="r.view.status.online ? 'Online' : 'Offline'" />
              <span class="block text-xs text-text-3">{{ handshake(r.view) }}</span>
            </template>
            <span v-else class="text-[13px] text-text-3">not applied yet</span>
          </td>
          <td class="mono py-2.5 text-[13px]">{{ r.view?.status.endpoint || '—' }}</td>
          <td class="mono py-2.5 text-[13px]">
            <!-- the gateway counts rx/tx from its side: what it received is what the client sent (↑), as the device's traffic and the fault chips have it -->
            <template v-if="r.view?.status.rx_bytes !== undefined"
              ><span data-testid="client-download">↓ {{ formatBytes(r.view.status.tx_bytes) }}</span> <span data-testid="client-upload">↑ {{ formatBytes(r.view.status.rx_bytes) }}</span></template
            >
            <template v-else>—</template>
          </td>
          <td class="py-2.5 text-right">
            <div class="flex flex-wrap justify-end gap-1.5" data-focus-group>
              <button v-if="r.errors && !r.view" type="button" class="btn btn-sm" :aria-label="`Fix ${r.name}`" @click="fix(r.id)">Fix</button>
              <template v-else-if="r.mark === 'NEW'">
                <button type="button" class="btn btn-sm" :aria-label="`Edit ${r.name}`" @click="fix(r.id)">Edit</button>
                <button
                  type="button"
                  class="btn btn-sm"
                  :aria-label="`Undo adding ${r.name}`"
                  @click="
                    refocusAfterSwap($event);
                    undo(r);
                  "
                >
                  Undo
                </button>
              </template>
              <template v-else-if="r.view && r.mark === 'DELETED'">
                <button
                  type="button"
                  class="btn btn-sm"
                  :aria-label="`Undo the deletion of ${r.name}`"
                  data-focus-swap
                  @click="
                    refocusAfterSwap($event);
                    undo(r);
                  "
                >
                  Undo
                </button>
              </template>
              <template v-else-if="r.view">
                <button type="button" class="btn btn-sm" :aria-label="`Configuration and QR code of ${r.name}`" :data-config-of="r.id" @click="showConfig(r.view)">
                  Configuration
                </button>
                <button type="button" class="btn btn-sm" :aria-label="`Rename ${r.name}`" @click="startRename(r)">Rename</button>
                <button type="button" class="btn btn-sm" :aria-label="`${r.enabled ? 'Disable' : 'Enable'} ${r.name}`" @click="setEnabled(r, !r.enabled)">
                  {{ r.enabled ? 'Disable' : 'Enable' }}
                </button>
                <button type="button" class="btn btn-sm" :aria-label="`Rotate the keys of ${r.name}`" @click="startRotate(r)">Rotate keys</button>
                <button
                  type="button"
                  class="btn btn-sm"
                  :aria-label="`Delete ${r.name}`"
                  @click="
                    refocusAfterSwap($event);
                    remove(r);
                  "
                >
                  Delete
                </button>
                <button
                  v-if="r.mark === 'CHANGED'"
                  type="button"
                  class="btn btn-sm"
                  :aria-label="`Undo the changes of ${r.name}`"
                  @click="
                    refocusAfterSwap($event);
                    undo(r);
                  "
                >
                  Undo
                </button>
              </template>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
  </SectionCard>
  <AddClientDialog v-model:open="adding" :fix="fixing" :hub="network" :networks="networks.data.value ?? []" :clients="clients.data.value ?? []" />
  <ClientConfigDialog v-model:open="configOpen" :network="network.id" :client="showing" :return-focus="returnTo" />
  <RotateKeysDialog v-model:open="rotateOpen" :client="rotating?.client" @rotate="rotate" />
  <RenameClientDialog v-model:open="renameOpen" :hub="network" :id="renaming?.id" :client="renaming?.client" @rename="rename" />
</template>
