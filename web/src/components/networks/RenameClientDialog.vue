<script setup lang="ts">
// Rename a WireGuard client of the gateway (#167, plan §2.2.1). A client is referred to by its id, and its keys are
// stored under it: a new name changes what the list shows, the file name and the comment line of its export and its
// DNS name in the hub's domain (#166), never its keys or its tunnel, so the device keeps its configuration. The name
// is the only field: every other one the UI sets changes a configuration file (the client's own, or another
// client's routes). The name is checked as for a new client, against the configuration the draft would make: a
// name another device, client or probe has (a name the same draft gives up is free), the gateway's own gw and a DNS
// label another member of the hub's domain has. The rename goes into the configuration draft like the other client
// actions (marked CHANGED, Undo takes it back), against the client as it was when the dialog opened (`editFrom`).
// A rename the gateway refused opens again with its message under the name, until the name is changed.
import { computed, ref, useId, watch } from 'vue';
import type { NetworkView, WireGuardClient, WireGuardNetwork } from '../../api/generated/model';
import { useDevices, useGatewayState } from '../../composables/gateway';
import { domainLabels, draftDevices } from '../../lib/deviceForm';
import { networkDomain } from '../../lib/dnsName';
import { baseConfigNames, clientDnsChange, clientNameError, takenClientNames } from '../../lib/networks';
import { useApiPanelStore } from '../../stores/apiPanel';
import { useDraftStore } from '../../stores/draft';
import ModalDialog from '../ui/ModalDialog.vue';

const props = defineProps<{
  hub: NetworkView;
  /** The client's id. */
  id?: string;
  /** The client as the draft has it when the dialog opens. */
  client?: WireGuardClient;
}>();
const open = defineModel<boolean>('open', { required: true });
const emit = defineEmits<{ rename: [client: WireGuardClient] }>();

const draft = useDraftStore();
const state = useGatewayState();
const devices = useDevices();
const apiPanel = useApiPanelStore();
const uid = useId();

const wg = computed(() => props.hub.config as WireGuardNetwork);
const name = ref('');
const tried = ref(false);
/** What the gateway refused of the client, by the pointer below it, and the name it refused. */
const refused = ref<Record<string, string>>({});
const refusedName = ref('');

watch(open, (o) => {
  if (!o) return;
  name.value = props.client?.name ?? '';
  refused.value = (props.id && draft.serverErrors[props.id]) || {};
  refusedName.value = name.value;
  tried.value = Object.keys(refused.value).length > 0;
});

/** The name the gateway has now: the DNS name of the client is derived from it until the rename is applied. */
const appliedName = computed(() => (props.id ? draft.baseClient(props.hub.id, props.id)?.name : undefined) ?? props.client?.name ?? '');
const domain = computed(() => networkDomain(draft.effectiveNetworks[props.hub.id] ?? props.hub.config));
const withoutSelf = (hub: string) => Object.fromEntries(Object.entries(draft.effectiveClients(hub)).filter(([id]) => id !== props.id));
const takenNames = computed(() =>
  takenClientNames({
    deviceViews: devices.data.value ?? [],
    devices: draftDevices(draft.baseConfig?.devices, draft.devices),
    probes: draft.effectiveProbes,
    hubs: Object.entries(draft.effectiveNetworks)
      .filter(([, n]) => n.type === 'wireguard')
      .map(([id]) => id),
    clientsOf: (hub) => draft.effectiveClients(hub),
    self: props.id,
    base: baseConfigNames(draft.baseConfig),
  }),
);
const dnsLabels = computed(() => domainLabels(domain.value, draft.effectiveNetworks, draftDevices(draft.baseConfig?.devices, draft.devices), withoutSelf));
const nameError = computed(() => clientNameError(name.value, { takenNames: takenNames.value, domain: domain.value, dnsLabels: dnsLabels.value }));
/** The gateway's message about the name, while the name is the one it refused. */
const serverNameError = computed(() => (name.value.trim() === refusedName.value.trim() ? refused.value.name : undefined));
/** The gateway's messages about the client that are not about its name: they do not block another name. */
const general = computed(() =>
  Object.entries(refused.value)
    .filter(([pointer]) => pointer !== 'name')
    .map(([, m]) => m),
);
const error = computed(() => (tried.value ? (serverNameError.value ?? nameError.value) : serverNameError.value));
const valid = computed(() => !nameError.value && !serverNameError.value);

/** What the new name does to the client's DNS name (#166), once it is a good name other than the applied one. */
const dnsHint = computed(() => {
  const n = name.value.trim();
  if (nameError.value || n === appliedName.value) return undefined;
  const c = clientDnsChange(appliedName.value, n, domain.value);
  if (!c) return undefined;
  if (!c.to) return `The name gives no DNS label: the client has no name in ${domain.value}.`;
  if (c.same) return `The DNS name stays ${c.to}.`;
  if (!c.from) return `The client gets the DNS name ${c.to}.`;
  return `The DNS name changes from ${c.from} to ${c.to}.`;
});
const management = computed(() => wg.value.role === 'management');

/** What the dialog would put into the configuration, for the `</> API` panel. */
watch(
  [open, name],
  ([o]) => {
    apiPanel.draft =
      o && props.id
        ? {
            title: 'Rename WireGuard client',
            calls: [
              {
                method: 'POST',
                path: '/revisions',
                headers: { 'Content-Type': 'application/merge-patch+json', 'If-Match': `"${draft.base ?? state.data.value?.active_revision}"` },
                body: { networks: { [props.hub.id]: { clients: { [props.id]: { name: name.value.trim() } } } } },
                note: 'the candidate; then …/preview and …/apply',
              },
            ],
          }
        : undefined;
  },
);

function submit() {
  tried.value = true;
  if (!props.client || !valid.value) return;
  // the client as it was with the new name: every other field, also those the UI does not show, stays
  emit('rename', { ...props.client, name: name.value.trim() });
  open.value = false;
}
</script>

<template>
  <ModalDialog
    v-model:open="open"
    :title="`Rename ${client?.name ?? 'the client'}`"
    description="The name the client list, the configuration file and the DNS name of the client use. Its keys and its tunnel stay."
    width="520px"
  >
    <form class="flex flex-col gap-3" novalidate data-testid="rename-client" @submit.prevent="submit">
      <div>
        <label class="label" :for="`${uid}-name`">Name</label>
        <input
          :id="`${uid}-name`"
          v-model="name"
          class="input"
          autocomplete="off"
          :aria-invalid="!!error"
          :aria-describedby="error ? `${uid}-name-error` : dnsHint ? `${uid}-name-hint` : undefined"
        />
        <p v-if="error" :id="`${uid}-name-error`" class="field-error">{{ error }}</p>
        <p v-else-if="dnsHint" :id="`${uid}-name-hint`" class="mt-1.5 mb-0 text-xs text-text-3" data-testid="rename-dns-hint">{{ dnsHint }}</p>
      </div>
      <p class="m-0 text-[13px] text-text-2" data-testid="rename-note">
        The tunnel and the client's configuration stay as they are: the device needs no new export.<template v-if="domain">
          Rules and faults that match the old DNS name as a host name no longer match it.</template
        >
      </p>
      <p v-if="management" class="m-0 text-[13px] text-fault-text">{{ wg.name }} is a management network: the apply waits for your confirmation.</p>
      <p v-if="general.length" class="field-error" role="alert" data-testid="rename-refused">The gateway refused the client: {{ general.join(' ') }}</p>
      <p class="m-0 text-[13px] text-text-2">The new name goes into the unapplied changes; nothing changes before the preview and the apply.</p>
      <div class="dialog-actions">
        <button type="button" class="btn" @click="open = false">Cancel</button>
        <button type="submit" class="btn btn-primary" :disabled="tried && !valid">Rename</button>
      </div>
    </form>
  </ModalDialog>
</template>
