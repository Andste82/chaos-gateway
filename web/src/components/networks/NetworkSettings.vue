<script setup lang="ts">
// The settings of the selected network (plan §2.17 "Networks": subnet, gateway, attachment, DHCP, DNS,
// IPv6 blocked), in the user's words; a WireGuard network shows its tunnel, endpoint and peers instead.
// The DHCP line counts the reservations of the network as the draft has them (#75).
// "Show Linux view" opens what the kernel holds for the network: its bridge or WireGuard interface and
// its subnet in nftables, tc, the routes and WireGuard (plan §2.17 "Technical view").
// Edit opens the network form and Delete takes the network out of the configuration draft (P3-M14-01);
// a network of the draft says so (NEW, CHANGED, DELETED) and Undo takes the edit back. A network the
// gateway refused says why, and Fix opens the form with the messages under their fields. A link of the
// gateway exports its remote side's configuration and, when a routing protocol runs on it, the
// matching BIRD snippet (plan §2.2.1 "Keys and export"). The DNS domain (#166) of either kind is shown with
// the gateway's own name in it.
import { computed, ref, useId, watch } from 'vue';
import type { LanNetwork, NetworkView, WireGuardNetwork } from '../../api/generated/model';
import { useGetUplink } from '../../api/generated/hooks/config/config';
import { useNow } from '../../composables/useNow';
import { networkDomain } from '../../lib/dnsName';
import { formatAgo, formatBytes, formatDuration } from '../../lib/format';
import { effectivePools, hostOf, parseSubnet, subnetText } from '../../lib/networks';
import { reservationRows } from '../../lib/reservations';
import { useDraftStore } from '../../stores/draft';
import DisclosureButton from '../ui/DisclosureButton.vue';
import StatusDot from '../ui/StatusDot.vue';
import LinkExportDialog from './LinkExportDialog.vue';
import LinuxExcerpt from './LinuxExcerpt.vue';

const props = defineProps<{ network: NetworkView; mark?: 'NEW' | 'CHANGED' | 'DELETED' }>();
const emit = defineEmits<{ edit: [] }>();
const now = useNow(1000);
const draft = useDraftStore();

const name = computed(() => (props.network.config as { name: string }).name);
/** What the gateway refused of this network in the last preview. */
const refused = computed(() => Object.values(draft.serverErrors[props.network.id] ?? {}));
function remove() {
  draft.setNetwork(props.network.id, null);
}
function undo() {
  if (props.mark === 'NEW') draft.setNetwork(props.network.id, null);
  else draft.restoreNetwork(props.network.id);
}

const lan = computed(() => (props.network.config.type === 'lan' ? (props.network.config as LanNetwork) : undefined));
const wg = computed(() => (props.network.config.type === 'wireguard' ? (props.network.config as WireGuardNetwork) : undefined));
// the endpoint clients use when none is set: the uplink's address, as the exported client configuration says
const uplink = useGetUplink();
const uplinkHost = computed(() => uplink.data.value?.status.address?.split('/')[0]);
const title = computed(() => `${(props.network.config as { name: string }).name} ${lan.value ? 'network' : wg.value?.kind === 'hub' ? 'WireGuard hub' : 'WireGuard link'}`);

const linux = ref(false);
const linuxId = `${useId()}-linux`;
watch(
  () => props.network.id,
  () => (linux.value = false),
);
const terms = computed(() => {
  const c = props.network.config as { address: string; client_networks?: string[] };
  const t = [props.network.status.interface ?? '', subnetText(c.address), hostOf(c.address)];
  if (wg.value?.kind === 'link') t.push(...(wg.value.routes ?? []));
  for (const cl of Object.values(wg.value?.clients ?? {})) t.push(...(cl.client_networks ?? []));
  return t.filter(Boolean);
});

const pools = computed(() => effectivePools(lan.value?.address, lan.value?.dhcp?.pools));
/** The gateway's own address lies in the default range, the second half of the subnet: the default pools leave it out (#110); a subnet smaller than a /29 has no default pool. */
const gatewayInDefault = computed(() => {
  const s = parseSubnet(lan.value?.address);
  return !!s && s.len <= 29 && s.address >= s.network + (s.broadcast - s.network + 1) / 2 && s.address < s.broadcast;
});
const dhcpOn = computed(() => lan.value?.dhcp?.enabled !== false);
/** The devices with a fixed IP in the network, as the draft has them. */
const reserved = computed(() => (lan.value ? reservationRows(props.network.id, draft.baseConfig?.devices, draft.devices).filter((r) => r.mark !== 'DELETED').length : 0));
const dns = computed(() => {
  const d = lan.value?.dns;
  const parts = ['Chaos Gateway proxy'];
  if (d?.redirect_hardcoded) parts.push('hardcoded resolvers redirected');
  if (d?.block_dot) parts.push('DoT blocked');
  if (d?.static_entries?.length) parts.push(`${d.static_entries.length} static ${d.static_entries.length === 1 ? 'entry' : 'entries'}`);
  return parts.join(' · ');
});
/** The network's DNS domain (#166), "" without one. */
const domain = computed(() => networkDomain(props.network.config));
/** The static DNS entries of a WireGuard network. */
const wgStatic = computed(() => wg.value?.dns?.static_entries?.length ?? 0);
/** Device presence (issue #164): when a quiet device gets an ARP request. */
const presence = computed(() => {
  const d = lan.value?.presence?.probe_interval ?? '45s';
  return /^0+(\.0+)?[a-z]+$/.test(d) ? 'no ARP requests · offline 60 s after the last sign of life' : `ARP request after ${d} without a sign of life`;
});
// the ports as the draft has them, each with what the gateway knows of it (a port the draft adds has no status yet)
const ports = computed(() =>
  (lan.value?.interfaces ?? []).map((i) => {
    const p = props.network.status.ports?.find((x) => (i.name !== undefined && x.name === i.name) || (i.mac !== undefined && x.mac === i.mac));
    return `${i.name ?? p?.name ?? i.mac ?? '?'}${p?.present === false ? ' (missing)' : p?.link_up === false ? ' (link down)' : p?.link_up ? ' (link up)' : ''}`;
  }),
);
const peer = computed(() => props.network.status.link_peer);

// the export is of the active configuration: a link of the draft has none yet
const exportable = computed(() => wg.value?.kind === 'link' && props.mark !== 'NEW');
/** A routing protocol of the active configuration runs on this link (by id or name), so BIRD has a snippet for it. */
const birdOnLink = computed(() =>
  Object.values(draft.baseRouting.protocols ?? {}).some((p) => p.link === props.network.id || p.link === name.value),
);
const exporting = ref<'conf' | 'bird'>();
const exportOpen = computed({
  get: () => !!exporting.value,
  set: (v) => {
    if (!v) exporting.value = undefined;
  },
});
</script>

<template>
  <section class="card flex min-w-0 flex-col gap-3" aria-labelledby="network-settings-title" data-testid="network-settings">
    <div class="flex items-center justify-between gap-3">
      <h2 id="network-settings-title" class="card-title" :class="mark === 'DELETED' ? 'line-through opacity-60' : ''">{{ title }}</h2>
      <span class="flex-1" />
      <span
        v-if="mark"
        class="rounded border px-1.5 text-xs"
        :class="mark === 'DELETED' ? 'border-block-border text-block-text' : 'border-accent-strong text-accent-text'"
        data-testid="network-settings-mark"
        >{{ mark }}</span
      >
      <StatusDot
        :tone="network.status.state === 'ok' ? 'normal' : network.status.state === 'degraded' ? 'block' : 'unknown'"
        :label="network.status.state === 'ok' ? 'Applied' : network.status.state === 'degraded' ? 'Degraded: a port is missing' : 'Not applied yet'"
      />
    </div>
    <div class="flex flex-wrap gap-1.5" data-testid="network-actions">
      <template v-if="mark === 'DELETED'">
        <button type="button" class="btn btn-sm" :aria-label="`Undo the deletion of ${name}`" @click="undo">Undo</button>
      </template>
      <template v-else>
        <button type="button" class="btn btn-sm" :aria-label="`${refused.length ? 'Fix' : 'Edit'} ${name}`" @click="emit('edit')">{{ refused.length ? 'Fix' : 'Edit' }}</button>
        <button type="button" class="btn btn-sm" :aria-label="`Delete ${name}`" @click="remove">Delete</button>
        <button v-if="mark" type="button" class="btn btn-sm" :aria-label="`Undo the changes of ${name}`" @click="undo">Undo</button>
      </template>
    </div>
    <p v-if="mark === 'DELETED'" class="m-0 text-[13px] text-fault-text" data-testid="network-pending">
      Deleted when the changes are applied. What still refers to it (devices, rules, faults, the access matrix, routing) is listed by the preview.
    </p>
    <p v-else-if="mark" class="m-0 text-[13px] text-text-2" data-testid="network-pending">
      {{ mark === 'NEW' ? 'Added' : 'Changed' }} in the draft: the settings below take effect when the changes are applied.
    </p>
    <p v-if="refused.length" class="m-0 text-[13px] text-block-text" role="alert" data-testid="network-refused">The gateway refused it: {{ refused.join(' ') }}</p>
    <dl v-if="lan" class="m-0 grid grid-cols-[130px_minmax(0,1fr)] gap-x-3 gap-y-2.5 text-sm">
      <dt class="text-text-2">Subnet</dt>
      <dd class="mono m-0 text-[13px]">{{ subnetText(lan.address) }}</dd>
      <dt class="text-text-2">Gateway</dt>
      <dd class="mono m-0 text-[13px]">{{ hostOf(lan.address) }}</dd>
      <dt class="text-text-2">Attachment</dt>
      <dd class="m-0">{{ ports.length === 1 ? 'physical interface' : 'physical interfaces' }} <span class="mono text-[13px]">{{ ports.join(', ') }}</span></dd>
      <dt class="text-text-2">DHCP</dt>
      <dd class="m-0" data-testid="dhcp-settings">
        <template v-if="dhcpOn">
          on · lease time {{ formatDuration(lan.dhcp?.lease_time ?? '1h') }}
          <span v-if="network.status.dhcp?.leases_active !== undefined"> · {{ network.status.dhcp.leases_active }} active</span>
          <span v-if="reserved"> · {{ reserved }} reserved</span>
        </template>
        <template v-else>off: devices have static addresses, or another server answers</template>
      </dd>
      <template v-if="dhcpOn">
        <dt class="text-text-2">DHCP pool</dt>
        <dd class="mono m-0 text-[13px]" data-testid="dhcp-pool">
          <span v-for="(p, i) in pools.pools" :key="i" class="block">{{ p.start }} – {{ p.end }}</span>
          <span v-if="pools.isDefault" class="font-sans text-xs text-text-3">the default: the second half of the subnet<template v-if="gatewayInDefault">, without the gateway's address</template></span>
          <span v-if="network.status.dhcp?.pool_free !== undefined" class="block font-sans text-xs text-text-3">{{ network.status.dhcp.pool_free }} addresses free</span>
        </dd>
        <dt class="text-text-2">Router · DNS</dt>
        <dd class="mono m-0 text-[13px]">
          {{ lan.dhcp?.options?.router ?? hostOf(lan.address) }} · {{ (lan.dhcp?.options?.dns_servers ?? [hostOf(lan.address)]).join(', ') }}
        </dd>
      </template>
      <dt class="text-text-2">DNS</dt>
      <dd class="m-0">{{ dns }}</dd>
      <dt class="text-text-2">DNS domain</dt>
      <dd class="m-0" data-testid="dns-domain">
        <template v-if="domain"
          ><span class="mono text-[13px]">{{ domain }}</span> ·
          <span class="text-text-2">the gateway is <span class="mono text-[13px]">gw.{{ domain }}</span>, each device <span class="mono text-[13px]">&lt;name&gt;.{{ domain }}</span></span></template
        >
        <span v-else class="text-text-2">none: the gateway names no device here</span>
      </dd>
      <dt class="text-text-2">Device presence</dt>
      <dd class="m-0">{{ presence }}</dd>
      <dt class="text-text-2">Uplink</dt>
      <dd class="m-0">{{ lan.nat === false ? 'routed without masquerade' : 'masquerade' }}</dd>
      <template v-if="lan.routes?.length">
        <dt class="text-text-2">Routes</dt>
        <dd class="mono m-0 text-[13px]">
          <span v-for="r in lan.routes" :key="r.destination" class="block">{{ r.destination }} via {{ r.via }}</span>
        </dd>
      </template>
      <dt class="text-text-2">IPv6</dt>
      <dd class="m-0">blocked (no RA, no forwarding)</dd>
    </dl>

    <dl v-else-if="wg" class="m-0 grid grid-cols-[130px_minmax(0,1fr)] gap-x-3 gap-y-2.5 text-sm">
      <dt class="text-text-2">Kind</dt>
      <dd class="m-0">{{ wg.kind === 'hub' ? 'hub: many clients' : 'link: one remote site' }} · role {{ wg.role ?? 'test' }}</dd>
      <dt class="text-text-2">Tunnel subnet</dt>
      <dd class="mono m-0 text-[13px]">{{ subnetText(wg.address) }}</dd>
      <dt class="text-text-2">Gateway</dt>
      <dd class="mono m-0 text-[13px]">{{ hostOf(wg.address) }}</dd>
      <dt class="text-text-2">Endpoint</dt>
      <dd class="m-0 text-[13px]" data-testid="wg-endpoint">
        <span v-if="wg.endpoint" class="mono">{{ wg.endpoint }}</span>
        <template v-else-if="uplinkHost"
          ><span class="mono">{{ uplinkHost }}:{{ wg.listen_port }}</span> <span class="text-text-2">(the uplink address)</span></template
        >
        <span v-else class="text-text-2">the uplink address, port <span class="mono">{{ wg.listen_port }}</span></span>
      </dd>
      <dt class="text-text-2">MTU</dt>
      <dd class="mono m-0 text-[13px]">{{ wg.mtu ?? 1420 }}</dd>
      <dt class="text-text-2">DNS domain</dt>
      <dd class="m-0" data-testid="dns-domain">
        <template v-if="domain"
          ><span class="mono text-[13px]">{{ domain }}</span> ·
          <span class="text-text-2"
            >the gateway is <span class="mono text-[13px]">gw.{{ domain }}</span>, each {{ wg.kind === 'hub' ? 'client' : 'device' }}
            <span class="mono text-[13px]">&lt;name&gt;.{{ domain }}</span></span
          ></template
        >
        <span v-else class="text-text-2">none</span>
        <span v-if="wgStatic" class="text-text-2"> · {{ wgStatic }} static {{ wgStatic === 1 ? 'entry' : 'entries' }}</span>
      </dd>
      <dt class="text-text-2">Uplink</dt>
      <dd class="m-0">{{ wg.nat === false ? 'routed without masquerade' : 'masquerade' }}</dd>
      <template v-if="network.status.public_key">
        <dt class="text-text-2">Public key</dt>
        <dd class="mono m-0 text-xs break-all">{{ network.status.public_key }}</dd>
      </template>
      <template v-if="wg.kind === 'hub'">
        <dt class="text-text-2">Clients</dt>
        <dd class="m-0">{{ network.status.peers_online ?? 0 }} of {{ network.status.peers_total ?? Object.keys(wg.clients ?? {}).length }} online</dd>
      </template>
      <template v-else>
        <dt class="text-text-2">Remote side</dt>
        <dd class="m-0" data-testid="link-peer">
          <span class="mono text-[13px]">{{ wg.peer?.address }}</span>
          <template v-if="wg.peer?.endpoint"> at <span class="mono text-[13px]">{{ wg.peer.endpoint }}</span> (the gateway connects)</template>
          <span class="mt-1 block">
            <StatusDot :tone="peer?.online ? 'normal' : 'offline'" :label="peer?.online ? 'Online' : 'Offline'" />
            <span class="text-[13px] text-text-2">
              · handshake {{ peer?.last_handshake ? formatAgo(peer.last_handshake, now) : 'never' }}
              <!-- the gateway's rx is what the remote side sent: the arrows are the remote side's, as for a tunnel fault (plan §2.2.1) -->
              <template v-if="peer?.rx_bytes !== undefined">
                · <span data-testid="link-traffic">↓ {{ formatBytes(peer.tx_bytes) }} ↑ {{ formatBytes(peer.rx_bytes) }}</span> as the remote side sees it</template
              >
            </span>
          </span>
        </dd>
        <dt class="text-text-2">Routes</dt>
        <dd class="mono m-0 text-[13px]">
          <span v-for="r in wg.routes ?? []" :key="r" class="block">{{ r }} (static)</span>
          <span v-for="r in peer?.learned_routes ?? []" :key="r" class="block">{{ r }} (learned)</span>
          <RouterLink class="font-sans text-[13px]" to="/networks/routing">Routing sessions →</RouterLink>
        </dd>
        <template v-if="exportable">
          <dt class="text-text-2">Export</dt>
          <dd class="m-0 flex flex-wrap gap-1.5" data-testid="link-export-actions">
            <button type="button" class="btn btn-sm" @click="exporting = 'conf'">Remote configuration</button>
            <button v-if="birdOnLink" type="button" class="btn btn-sm" @click="exporting = 'bird'">BIRD snippet</button>
          </dd>
        </template>
      </template>
    </dl>

    <DisclosureButton v-model:open="linux" :controls="linuxId">
      {{ linux ? 'Hide Linux view' : 'Show Linux view (compiled)' }}
    </DisclosureButton>
    <LinuxExcerpt v-if="linux" :id="linuxId" :terms="terms" />
    <LinkExportDialog v-if="exportable" v-model:open="exportOpen" :network="network" :format="exporting ?? 'conf'" />
  </section>
</template>
