import { describe, expect, it } from 'vitest';
import type { LanNetwork, WireGuardNetwork } from '../api/generated/model';
import { CompleteSetupBody } from '../api/generated/zod/system/system';
import { networkChanges } from './networkChanges';
import {
  advancedFields,
  emptyNetworkForm,
  formFromNetwork,
  hostPortKey,
  networkFieldOf,
  networkFormErrors,
  networkFormWarnings,
  networkFromForm,
  peerOf,
  proposeAddress,
  proposeListenPort,
  searchDomainHint,
  type NetworkContext,
} from './networkForm';
import { networkMembers, type DnsMember } from './dnsName';

// The network form (P3-M14-01): its checks under the fields, the network it builds (which the spec
// accepts), the form of a network to edit it, and the gateway's messages by field.

const ctx: NetworkContext = {
  others: [
    { name: 'IoT', address: '10.10.0.1/24', kind: 'lan', ports: ['eth1'] },
    { name: 'lab-hub', address: '10.99.0.1/24', kind: 'hub', listenPort: 51820, ports: [] },
  ],
  reserved: ['eth0'],
};
const hosts = [
  { name: 'eth3', mac: '52:54:00:00:00:04' },
  { name: 'eth4', mac: '52:54:00:00:00:05' },
];

/** The configuration with the network, as the setup body validates it against the spec. */
function acceptedBySpec(id: string, network: unknown) {
  const configuration = { schema_version: 1, uplink: { interface: { name: 'eth0' } }, management: { interface: { name: 'eth0' } }, networks: { [id]: network } };
  return CompleteSetupBody.safeParse({ admin_password: 'correct horse battery', configuration }).error;
}

describe('the network form (P3-M14-01)', () => {
  it('a test network with several ports, DHCP and DNS: no problem, and the network the spec accepts', () => {
    const f = {
      ...emptyNetworkForm('lan', '10.30.0.1/24'),
      name: 'cams',
      ports: ['eth3', 'eth4'],
      pools: '10.30.0.100-10.30.0.149, 10.30.0.200 - 10.30.0.219',
      leaseTime: '30m',
      dhcpDns: '1.1.1.1, 9.9.9.9',
      customOptions: '66 tftp.lab',
      redirectDns: true,
      staticEntries: 'broker.lab 10.30.0.5, 10.30.0.6',
      routes: '10.40.0.0/24 via 10.30.0.254',
    };
    expect(networkFormErrors(f, ctx)).toEqual({});
    const n = networkFromForm(f, undefined, hosts as never);
    expect(n).toEqual({
      type: 'lan',
      name: 'cams',
      address: '10.30.0.1/24',
      interfaces: [
        { name: 'eth3', mac: '52:54:00:00:00:04' },
        { name: 'eth4', mac: '52:54:00:00:00:05' },
      ],
      dhcp: {
        lease_time: '30m',
        pools: [
          { start: '10.30.0.100', end: '10.30.0.149' },
          { start: '10.30.0.200', end: '10.30.0.219' },
        ],
        options: { dns_servers: ['1.1.1.1', '9.9.9.9'], custom: [{ code: 66, value: 'tftp.lab' }] },
      },
      dns: { redirect_hardcoded: true, static_entries: [{ name: 'broker.lab', addresses: ['10.30.0.5', '10.30.0.6'] }] },
      routes: [{ destination: '10.40.0.0/24', via: '10.30.0.254' }],
    });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', n)).toBeUndefined();
    // the defaults stay out: name, address, one port and DHCP on as an empty block (without it the gateway has no DHCP there, P5-AUDIT-10)
    expect(networkFromForm({ ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'cams', ports: ['eth5'] })).toEqual({
      type: 'lan',
      name: 'cams',
      address: '10.30.0.1/24',
      interfaces: [{ name: 'eth5' }],
      dhcp: {},
    });
  });

  it('the time service is on unless it is switched off; only the off switch and the redirect are written (M34)', () => {
    const plain = emptyNetworkForm('lan', '10.30.0.1/24');
    expect(plain.timeService).toBe(true);
    expect(plain.redirectNtp).toBe(false);
    const f = { ...plain, name: 'cams', ports: ['eth5'] };
    // the defaults stay out
    expect((networkFromForm(f) as LanNetwork).ntp).toBeUndefined();
    const off = networkFromForm({ ...f, timeService: false }) as LanNetwork;
    expect(off.ntp).toEqual({ enabled: false });
    const redirect = networkFromForm({ ...f, redirectNtp: true }) as LanNetwork;
    expect(redirect.ntp).toEqual({ redirect_hardcoded: true });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', redirect)).toBeUndefined();
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', off)).toBeUndefined();
    // a network with the settings opens with them, and comes back as it was
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth3' }], dhcp: {}, ntp: { enabled: false, redirect_hardcoded: true } };
    const g = formFromNetwork(lan);
    expect(g.timeService).toBe(false);
    expect(g.redirectNtp).toBe(true);
    expect(networkFromForm(g, lan)).toEqual(lan);
    // switching them back removes the block, but an explicit setting of the same value stays as it was written
    expect((networkFromForm({ ...g, timeService: true, redirectNtp: false }, lan) as LanNetwork).ntp).toBeUndefined();
    const written: LanNetwork = { ...lan, ntp: { enabled: true, redirect_hardcoded: false } };
    expect(networkFromForm(formFromNetwork(written), written)).toEqual(written);
  });

  it('names the NTP settings in the preview of a change, and nothing for an unchanged network', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth3' }], dhcp: {} };
    const change = (ntp: LanNetwork['ntp']) => networkChanges(lan, { ...lan, ntp });
    expect(change({ redirect_hardcoded: true })).toEqual([{ field: 'NTP', from: '—', to: 'redirect' }]);
    expect(change({ enabled: false })).toEqual([{ field: 'NTP', from: '—', to: 'off' }]);
    expect(change({ enabled: false, redirect_hardcoded: true })).toEqual([{ field: 'NTP', from: '—', to: 'off, redirect' }]);
    // the defaults written out show no NTP row: only the general line stands for the edit
    expect(change({ enabled: true, redirect_hardcoded: false })).toEqual([{ field: 'settings', from: 'as before', to: 'changed' }]);
    // and back
    expect(networkChanges({ ...lan, ntp: { enabled: false } }, lan)).toEqual([{ field: 'NTP', from: 'off', to: '—' }]);
  });

  it('the probe interval of device presence: empty is the default, 0s asks no device, otherwise 10s to 1h (issue #164)', () => {
    const f = { ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'cams', ports: ['eth5'] };
    expect(f.probeInterval).toBe('');
    expect((networkFromForm(f) as LanNetwork).presence).toBeUndefined();
    const set = networkFromForm({ ...f, probeInterval: '2m' }) as LanNetwork;
    expect(set.presence).toEqual({ probe_interval: '2m' });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', set)).toBeUndefined();
    expect(formFromNetwork(set).probeInterval).toBe('2m');
    expect(networkFromForm(formFromNetwork(set), set)).toEqual(set);
    for (const ok of ['0s', '10s', '45s', '1h']) expect(networkFormErrors({ ...f, probeInterval: ok }, ctx).probeInterval).toBeUndefined();
    for (const bad of ['5s', '61m', 'soon', '-10s']) expect(networkFormErrors({ ...f, probeInterval: bad }, ctx).probeInterval).toMatch(/10s to 1h/);
    expect(advancedFields('lan')).toContain('probeInterval');
    expect(networkFieldOf('presence/probe_interval')).toBe('probeInterval');
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth3' }], dhcp: {} };
    expect(networkChanges(lan, { ...lan, presence: { probe_interval: '2m' } })).toEqual([{ field: 'Device presence', from: '—', to: 'probe after 2m' }]);
    expect(networkChanges(lan, { ...lan, presence: { probe_interval: '0s' } })).toEqual([{ field: 'Device presence', from: '—', to: 'no probes' }]);
  });

  it('says under each field what is wrong', () => {
    const f = {
      ...emptyNetworkForm('lan', '10.10.0.9/24'),
      name: 'IoT',
      ports: [],
      pools: '10.10.0.200-10.10.0.100',
      leaseTime: 'soon',
      router: 'x',
      staticEntries: 'broker.lab',
      routes: '10.40.0.0/24 via 10.99.0.1',
    };
    const e = networkFormErrors(f, ctx);
    expect(e.name).toBe('A network is already called IoT.');
    expect(e.address).toBe('10.10.0.0/24 overlaps IoT (10.10.0.0/24).');
    expect(e.ports).toMatch(/at least one port/);
    expect(e.leaseTime).toMatch(/A duration/);
    expect(e.router).toMatch(/An IPv4 address/);
    expect(e.staticEntries).toMatch(/one entry per line/);
    expect(networkFormErrors({ ...f, address: '10.30.0.0/24' }, ctx).address).toMatch(/network or broadcast address/);
    expect(networkFormErrors({ ...f, address: '10.30.0.1/31' }, ctx).address).toMatch(/at most 30/);
    const ok = { ...f, name: 'cams', address: '10.30.0.1/24', ports: ['eth1'] };
    expect(networkFormErrors(ok, ctx).ports).toBe('eth1 is already a port of IoT.');
    expect(networkFormErrors({ ...ok, ports: ['eth0'] }, ctx).ports).toMatch(/eth0 is the uplink or the management interface/);
    expect(networkFormErrors({ ...ok, ports: ['eth3'] }, ctx).pools).toBe('The end 10.10.0.100 is before the start 10.10.0.200.');
    expect(networkFormErrors({ ...ok, ports: ['eth3'], pools: '10.30.0.1-10.30.0.20' }, ctx).pools).toBe('10.30.0.1-10.30.0.20 contains the gateway address 10.30.0.1.');
    expect(networkFormErrors({ ...ok, ports: ['eth3'], pools: '10.31.0.1-10.31.0.20' }, ctx).pools).toMatch(/must lie inside 10.30.0.0\/24/);
    expect(networkFormErrors({ ...ok, ports: ['eth3'], pools: '', routes: '10.40.0.0/24 via 10.99.0.1' }, ctx).routes).toBe('The router 10.99.0.1 must be a host of 10.30.0.0/24 other than the gateway.');
  });

  it('makes the checks of the gateway the browser can make: reserved ranges and option codes, host bits, the shortest lease', () => {
    const f = { ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'cams', ports: ['eth3'] };
    expect(networkFormErrors(f, ctx)).toEqual({});
    expect(networkFormErrors({ ...f, address: '127.1.0.1/24' }, ctx).address).toBe('127.1.0.0/24 overlaps the reserved range 127.0.0.0/8.');
    expect(networkFormErrors({ ...f, address: '169.254.10.1/24' }, ctx).address).toMatch(/reserved range 169.254.0.0\/16/);
    expect(networkFormErrors({ ...f, customOptions: '66 tftp.lab\n6 10.0.0.53' }, ctx).customOptions).toMatch(/^Option 6 is set by the gateway/);
    expect(networkFormErrors({ ...f, leaseTime: '0s' }, ctx).leaseTime).toMatch(/at least 1s/);
    expect(networkFormErrors({ ...f, leaseTime: '500ms' }, ctx).leaseTime).toMatch(/at least 1s/);
    expect(networkFormErrors({ ...f, leaseTime: '1s' }, ctx).leaseTime).toBeUndefined();
    expect(networkFormErrors({ ...f, routes: '10.40.0.1/24 via 10.30.0.254' }, ctx).routes).toBe('10.40.0.1/24 has host bits set; the network is 10.40.0.0/24.');
    expect(networkFormErrors({ ...f, routes: '224.1.0.0/16 via 10.30.0.254' }, ctx).routes).toMatch(/reserved range 224.0.0.0\/4/);
    const link = { ...emptyNetworkForm('link', '10.255.0.2/31', '51831'), name: 'site-c' };
    expect(networkFormErrors({ ...link, routes: '10.61.0.0/24, 10.62.0.9/24' }, ctx).routes).toBe('10.62.0.9/24 has host bits set; the network is 10.62.0.0/24.');
  });

  it('DHCP off: the hidden pools that no longer fit a changed subnet go, those that fit stay', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth1' }], dhcp: { pools: [{ start: '10.10.0.100', end: '10.10.0.199' }], options: { domain: 'lab' } } };
    const off = { ...formFromNetwork(lan), dhcpEnabled: false };
    expect((networkFromForm(off, lan) as LanNetwork).dhcp).toEqual({ ...lan.dhcp, enabled: false });
    const moved = networkFromForm({ ...off, address: '10.11.0.1/24' }, lan) as LanNetwork;
    expect(moved.dhcp).toEqual({ enabled: false, options: { domain: 'lab' } });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000003', moved)).toBeUndefined();
    // the hidden fields are not checked while DHCP is off
    expect(networkFormErrors({ ...off, name: 'cams', ports: ['eth3'], address: '10.11.0.1/24' }, ctx)).toEqual({});
  });

  it('a WireGuard hub and a link: role, port, MTU, endpoint, the peer of a link', () => {
    const hub = { ...emptyNetworkForm('hub', '10.98.0.1/24', '51830'), name: 'admin', role: 'management' as const, mtu: '1380', endpoint: 'gw.example.org:51830' };
    expect(networkFormErrors(hub, ctx)).toEqual({});
    expect(networkFromForm(hub)).toEqual({ type: 'wireguard', kind: 'hub', name: 'admin', role: 'management', address: '10.98.0.1/24', listen_port: 51830, mtu: 1380, endpoint: 'gw.example.org:51830' });
    expect(networkFormErrors({ ...hub, listenPort: '51820' }, ctx).listenPort).toBe('UDP port 51820 is already used by lab-hub.');
    expect(networkFormErrors({ ...hub, mtu: '9000', endpoint: 'nope' }, ctx)).toMatchObject({ mtu: expect.stringMatching(/1280 to 1500/), endpoint: expect.stringMatching(/Host and port/) });

    const link = { ...emptyNetworkForm('link', '10.255.0.2/31', '51831'), name: 'site-c', peerEndpoint: '203.0.113.50:51821', routes: '10.61.0.0/24, 10.62.0.0/24' };
    expect(link.peerAddress).toBe('10.255.0.3');
    expect(networkFormErrors(link, ctx)).toEqual({});
    const n = networkFromForm(link);
    expect(n).toEqual({
      type: 'wireguard',
      kind: 'link',
      name: 'site-c',
      address: '10.255.0.2/31',
      listen_port: 51831,
      peer: { address: '10.255.0.3', endpoint: '203.0.113.50:51821', key: { mode: 'generated' } },
      routes: ['10.61.0.0/24', '10.62.0.0/24'],
    });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000002', n)).toBeUndefined();
    expect(networkFormErrors({ ...link, address: '10.255.0.2/30' }, ctx).address).toMatch(/needs a \/31/);
    expect(networkFormErrors({ ...link, peerAddress: '10.255.0.9' }, ctx).peerAddress).toMatch(/transfer network 10.255.0.2\/31/);
    expect(networkFormErrors({ ...link, peerKeyMode: 'provided', peerPublicKey: 'short' }, ctx).peerPublicKey).toMatch(/public key/);
    expect(peerOf('10.255.0.1/31')).toBe('10.255.0.0');
  });

  it('opens a network again as its form, and keeps what the form does not edit', () => {
    const lan: LanNetwork = {
      type: 'lan',
      name: 'IoT',
      address: '10.10.0.1/24',
      interfaces: [{ mac: '52:54:00:00:00:02' }, { name: 'eth3' }],
      dhcp: { enabled: true, pools: [{ start: '10.10.0.100', end: '10.10.0.199' }], options: { domain: 'lab', ntp_servers: ['10.10.0.1'] } },
      dns: { block_dot: true },
    };
    const f = formFromNetwork(lan);
    expect(f.ports).toEqual(['52:54:00:00:00:02', 'eth3']);
    expect(f.pools).toBe('10.10.0.100-10.10.0.199');
    expect(networkFromForm(f, lan)).toEqual(lan);
    // another port: the one the network had keeps its MAC-only reference
    expect((networkFromForm({ ...f, ports: [...f.ports, 'eth4'] }, lan, hosts as never) as LanNetwork).interfaces).toEqual([{ mac: '52:54:00:00:00:02' }, { name: 'eth3' }, { name: 'eth4', mac: '52:54:00:00:00:05' }]);
    // DHCP off keeps the pools for when it is switched on again
    expect((networkFromForm({ ...f, dhcpEnabled: false }, lan) as LanNetwork).dhcp).toEqual({ ...lan.dhcp, enabled: false });

    const hub: WireGuardNetwork = { type: 'wireguard', kind: 'hub', name: 'lab-hub', address: '10.99.0.1/24', listen_port: 51820, clients: { c: { name: 'rA', address: '10.99.0.2' } } };
    expect(networkFromForm({ ...formFromNetwork(hub), listenPort: '51825' }, hub)).toEqual({ ...hub, listen_port: 51825 });
    const link: WireGuardNetwork = { type: 'wireguard', kind: 'link', name: 'site-b', address: '10.255.0.0/31', listen_port: 51821, peer: { address: '10.255.0.1', key: { mode: 'generated', generation: 3, preshared_key: true } } };
    expect(networkFromForm(formFromNetwork(link), link)).toEqual(link);
    expect(networkChanges(link, networkFromForm({ ...formFromNetwork(link), peerEndpoint: '203.0.113.40:51821' }, link))).toEqual([
      { field: 'peer', from: '10.255.0.1', to: '10.255.0.1 at 203.0.113.40:51821' },
    ]);
    // each setting of the peer is named, also next to another change
    expect(networkChanges(link, networkFromForm({ ...formFromNetwork(link), mtu: '1380', peerKeepalive: '15s', peerPresharedKey: false, peerEnabled: false }, link))).toEqual([
      { field: 'MTU', from: '1420', to: '1380' },
      { field: 'peer keepalive', from: '—', to: '15s' },
      { field: 'preshared key', from: 'yes', to: 'no' },
      { field: 'peer enabled', from: 'yes', to: 'no' },
    ]);
  });

  it('the port picker holds a port the configuration names by MAC only under its MAC, and every other port by name', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ mac: '52:54:00:00:00:04' }] };
    const f = formFromNetwork(lan);
    expect(hostPortKey(hosts[0]!, f.ports)).toBe('52:54:00:00:00:04');
    expect(hostPortKey(hosts[1]!, f.ports)).toBe('eth4');
    expect(hostPortKey(hosts[0]!, ['eth3'])).toBe('eth3');
    // unticked, it is ticked again by its MAC
    expect(hostPortKey(hosts[0]!, [], f.ports)).toBe('52:54:00:00:00:04');
    // unticked by that key, the port is gone; ticked again, it is one reference, not two
    expect((networkFromForm({ ...f, ports: [] }, lan, hosts as never) as LanNetwork).interfaces).toEqual([]);
    expect((networkFromForm({ ...f, ports: [hostPortKey(hosts[0]!, f.ports)] }, lan, hosts as never) as LanNetwork).interfaces).toEqual([{ mac: '52:54:00:00:00:04' }]);
  });

  it('knows which fields stand under Advanced, so a check of a hidden field opens it', () => {
    const lan = formFromNetwork({ type: 'lan', name: 'cams', address: '10.30.0.1/24', interfaces: [{ name: 'eth3' }], routes: [{ destination: '10.40.0.0/24', via: '10.30.0.254' }] });
    expect(networkFormErrors(lan, ctx)).toEqual({});
    const e = networkFormErrors({ ...lan, address: '10.31.0.1/24' }, ctx);
    expect(Object.keys(e)).toEqual(['routes']);
    expect(advancedFields('lan')).toContain('routes');
    expect(advancedFields('link')).not.toContain('routes');
    expect(advancedFields('link')).toContain('peerPublicKey');
    // a WireGuard network's static DNS entries stand under Advanced too (#166), its domain does not
    expect(advancedFields('hub')).toEqual(['description', 'endpoint', 'mtu', 'staticEntries']);
    expect(advancedFields('link')).toContain('staticEntries');
    for (const k of ['lan', 'hub', 'link'] as const) expect(advancedFields(k)).not.toContain('dnsDomain');
  });

  it("puts the gateway's messages under the field they are about", () => {
    expect(networkFieldOf('address')).toBe('address');
    expect(networkFieldOf('interfaces/1/name')).toBe('ports');
    expect(networkFieldOf('dhcp/pools/0/end')).toBe('pools');
    expect(networkFieldOf('dhcp/options/dns_servers/0')).toBe('dhcpDns');
    expect(networkFieldOf('dns/static_entries/0/name')).toBe('staticEntries');
    expect(networkFieldOf('dns/domain')).toBe('dnsDomain');
    expect(networkFieldOf('dhcp/options/domain')).toBe('domain');
    expect(networkFieldOf('listen_port')).toBe('listenPort');
    expect(networkFieldOf('peer/key/public_key')).toBe('peerPublicKey');
    expect(networkFieldOf('peer')).toBe('peerAddress');
    expect(networkFieldOf('clients/x/address')).toBeUndefined();
    expect(networkFieldOf('network')).toBeUndefined();
  });

  it('proposes a free subnet and a free listen port', () => {
    expect(proposeAddress('lan', ['10.10.0.1/24', '10.30.0.1/24'])).toBe('10.31.0.1/24');
    expect(proposeAddress('hub', ['10.99.0.1/24'])).toBe('10.90.0.1/24');
    expect(proposeAddress('link', ['10.255.0.0/31'])).toBe('10.255.0.2/31');
    expect(proposeListenPort([51820, 51821])).toBe('51822');
  });
});

describe('the dhcp block of a LAN (P5-AUDIT-10)', () => {
  it('is written whenever DHCP is on, empty with the defaults, because the gateway reads a LAN without it as DHCP off', () => {
    const f = { ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'lab2' };
    expect((networkFromForm(f) as LanNetwork).dhcp).toEqual({});
    expect((networkFromForm({ ...f, dhcpEnabled: false }) as LanNetwork).dhcp).toEqual({ enabled: false });
  });

  it('reads a LAN without the block as DHCP off, and one with an empty block as on', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth1' }] };
    expect(formFromNetwork(lan).dhcpEnabled).toBe(false);
    expect(formFromNetwork({ ...lan, dhcp: {} }).dhcpEnabled).toBe(true);
    expect(formFromNetwork({ ...lan, dhcp: { enabled: false } }).dhcpEnabled).toBe(false);
  });
});

describe('the DNS domain of a network (#166)', () => {
  const lanForm = { ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'cams', ports: ['eth3'] };
  const others: NetworkContext = { ...ctx, others: [{ ...ctx.others[0]!, domain: 'iot.internal' }, ctx.others[1]!] };

  it('is written only when set, lower case, for a local network; the defaults stay out', () => {
    expect(lanForm.dnsDomain).toBe('');
    expect((networkFromForm(lanForm) as LanNetwork).dns).toBeUndefined();
    const set = networkFromForm({ ...lanForm, dnsDomain: ' Lab.Internal. ' }) as LanNetwork;
    expect(set.dns).toEqual({ domain: 'lab.internal' });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', set)).toBeUndefined();
    expect(formFromNetwork(set).dnsDomain).toBe('lab.internal');
    expect(networkFromForm(formFromNetwork(set), set)).toEqual(set);
    // cleared, the block goes; the other DNS settings stay
    const withRedirect: LanNetwork = { ...set, dns: { domain: 'lab.internal', redirect_hardcoded: true } };
    expect((networkFromForm({ ...formFromNetwork(withRedirect), dnsDomain: '' }, withRedirect) as LanNetwork).dns).toEqual({ redirect_hardcoded: true });
    expect((networkFromForm({ ...formFromNetwork(set), dnsDomain: '' }, set) as LanNetwork).dns).toBeUndefined();
    // option 15 is not touched by the domain: empty, it follows the domain on the gateway
    expect((networkFromForm({ ...lanForm, dnsDomain: 'lab.internal' }) as LanNetwork).dhcp).toEqual({});
  });

  it('says what an empty option 15 sends: the DNS domain, or nothing in a network without one', () => {
    expect(searchDomainHint({ noSearchDomain: false, dnsDomain: 'Lab.Internal.' })).toBe('Empty: the DNS domain, lab.internal.');
    expect(searchDomainHint({ noSearchDomain: false, dnsDomain: '' })).toBe('Empty: none, the network has no DNS domain.');
    expect(searchDomainHint({ noSearchDomain: true, dnsDomain: 'lab.internal' })).toBe('DHCP sends no search domain.');
  });

  it('keeps an explicit empty option 15 (no search domain) apart from an absent one (the DNS domain)', () => {
    const none: LanNetwork = {
      type: 'lan',
      name: 'cams',
      address: '10.30.0.1/24',
      interfaces: [{ name: 'eth3' }],
      dhcp: { options: { domain: '' } },
      dns: { domain: 'lab.internal' },
    };
    const f = formFromNetwork(none);
    expect(f.noSearchDomain).toBe(true);
    expect(f.domain).toBe('');
    // an edit of something else keeps it: dropping the key would make option 15 the DNS domain
    const edited = networkFromForm({ ...f, description: 'cameras' }, none) as LanNetwork;
    expect(edited.dhcp?.options).toEqual({ domain: '' });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000001', edited)).toBeUndefined();
    expect(networkFormErrors(f, ctx)).toEqual({});
    expect(networkFormWarnings(f)).toEqual({});
    // without the switch, an empty field leaves option 15 to the DNS domain
    expect((networkFromForm({ ...f, noSearchDomain: false }, none) as LanNetwork).dhcp?.options).toBeUndefined();
    const absent = formFromNetwork({ ...none, dhcp: {} });
    expect(absent.noSearchDomain).toBe(false);
    // ticked, the switch sends none, whatever the field holds
    expect((networkFromForm({ ...absent, noSearchDomain: true, domain: 'corp.example' }) as LanNetwork).dhcp?.options).toEqual({ domain: '' });
  });

  it('a WireGuard hub and a link have a domain and static entries of their own, which go back and forth', () => {
    const hubForm = { ...emptyNetworkForm('hub', '10.98.0.1/24', '51830'), name: 'vpn', dnsDomain: 'vpn.internal', staticEntries: 'broker.vpn.internal 10.98.0.5\nmock.example 10.98.0.6, 10.98.0.7' };
    expect(networkFormErrors(hubForm, ctx)).toEqual({});
    const hub = networkFromForm(hubForm) as WireGuardNetwork;
    expect(hub.dns).toEqual({
      domain: 'vpn.internal',
      static_entries: [
        { name: 'broker.vpn.internal', addresses: ['10.98.0.5'] },
        { name: 'mock.example', addresses: ['10.98.0.6', '10.98.0.7'] },
      ],
    });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000002', hub)).toBeUndefined();
    const again = formFromNetwork(hub);
    expect(again.dnsDomain).toBe('vpn.internal');
    expect(again.staticEntries).toBe('broker.vpn.internal 10.98.0.5\nmock.example 10.98.0.6, 10.98.0.7');
    expect(networkFromForm(again, hub)).toEqual(hub);
    // the clients of a hub stay, the DNS block goes when both are emptied
    const withClients: WireGuardNetwork = { ...hub, clients: { c: { name: 'rA', address: '10.98.0.2' } } };
    const { dns: _dns, ...plain } = withClients;
    expect(networkFromForm({ ...formFromNetwork(withClients), dnsDomain: '', staticEntries: '' }, withClients)).toEqual(plain);
    // a link too
    const link = networkFromForm({ ...emptyNetworkForm('link', '10.255.0.2/31', '51831'), name: 'site-c', dnsDomain: 'site-c.internal' }) as WireGuardNetwork;
    expect(link.dns).toEqual({ domain: 'site-c.internal' });
    expect(acceptedBySpec('e1000000-0000-4000-8000-000000000003', link)).toBeUndefined();
    // the static entries of a WireGuard network are checked as a local network's
    expect(networkFormErrors({ ...hubForm, staticEntries: 'broker.vpn.internal' }, ctx).staticEntries).toMatch(/one entry per line/);
    expect(networkFormErrors({ ...hubForm, staticEntries: 'a 10.98.0.5\nA 10.98.0.6' }, ctx).staticEntries).toBe('Each name once.');
  });

  it('refuses a domain that is no domain, too long, reserved, the domain of another network or nested in one', () => {
    const err = (dnsDomain: string) => networkFormErrors({ ...lanForm, dnsDomain }, others).dnsDomain;
    expect(err('')).toBeUndefined();
    expect(err('lab.internal')).toBeUndefined();
    expect(err('Lab.Internal')).toBeUndefined();
    for (const bad of ['lab internal', 'lab..internal', '-lab.internal', 'lab_1.internal', `${'a'.repeat(63)}.${'b'.repeat(63)}.${'c'.repeat(63)}.internal`])
      expect(err(bad), bad).toBe('Labels of letters, digits and dashes separated by dots, such as lab.internal (at most 189 characters); empty for none.');
    expect(err('lab.local')).toBe("lab.local cannot be a network's domain: local is the domain of multicast DNS (RFC 6762): its names never reach a DNS server.");
    expect(err('x.onion')).toMatch(/^x.onion cannot be a network's domain: onion/);
    expect(err('10.10')).toMatch(/the last label 10 is all digits/);
    expect(err('iot.internal')).toBe('iot.internal is already the domain of IoT; a domain belongs to one network.');
    expect(err('cams.iot.internal')).toBe('cams.iot.internal lies under iot.internal, the domain of IoT: two zones would answer the same names.');
    // a hub's domain is checked the same way
    expect(networkFormErrors({ ...emptyNetworkForm('hub', '10.98.0.1/24', '51830'), name: 'vpn', dnsDomain: 'internal' }, others).dnsDomain).toMatch(/the domain of IoT, lies under internal/);
    // gw.<domain> is the gateway's own name: no static entry takes it
    expect(networkFormErrors({ ...lanForm, dnsDomain: 'lab.internal', staticEntries: 'GW.lab.internal 10.30.0.9' }, others).staticEntries).toBe(
      "GW.lab.internal is the gateway's own name in this network; a static entry cannot take it.",
    );
    expect(networkFormErrors({ ...lanForm, staticEntries: 'gw.lab.internal 10.30.0.9' }, others).staticEntries).toBeUndefined();
  });

  it('warns of a top-level domain, a domain outside the private namespaces and a search domain of DHCP that differs, without refusing them', () => {
    const warn = (over: Partial<typeof lanForm>) => networkFormWarnings({ ...lanForm, ...over });
    expect(warn({})).toEqual({});
    expect(warn({ dnsDomain: 'lab.internal' })).toEqual({});
    expect(warn({ dnsDomain: 'lab.testbed' }).dnsDomain).toBe(
      'lab.testbed is not under .internal, .test or home.arpa: the gateway answers every name under it itself, so names under it no longer go upstream.',
    );
    expect(warn({ dnsDomain: 'lab' }).dnsDomain).toMatch(/^The gateway answers every name under .lab itself/);
    expect(networkFormErrors({ ...lanForm, dnsDomain: 'lab.testbed' }, ctx)).toEqual({});
    expect(warn({ dnsDomain: 'lab.internal', domain: 'corp.example' }).domain).toBe(
      "DHCP hands out the search domain corp.example, but the DNS domain is lab.internal: the devices' short names are looked up under corp.example, where the gateway has no names.",
    );
    expect(warn({ dnsDomain: 'lab.internal', domain: 'LAB.internal' })).toEqual({});
    expect(warn({ dnsDomain: 'lab.internal', domain: 'corp.example', dhcpEnabled: false })).toEqual({});
    expect(networkFormWarnings({ ...emptyNetworkForm('hub', '10.98.0.1/24', '51830'), dnsDomain: 'vpn' }).dnsDomain).toMatch(/under .vpn itself/);
  });

  it('names the domain and the static entries of a WireGuard network in the preview of a change', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [{ name: 'eth3' }], dhcp: {} };
    expect(networkChanges(lan, { ...lan, dns: { domain: 'iot.internal' } })).toEqual([{ field: 'DNS domain', from: '—', to: 'iot.internal' }]);
    expect(networkChanges({ ...lan, dns: { domain: 'iot.internal', redirect_hardcoded: true } }, { ...lan, dns: { domain: 'iot.test', redirect_hardcoded: true } })).toEqual([
      { field: 'DNS domain', from: 'iot.internal', to: 'iot.test' },
    ]);
    const hub: WireGuardNetwork = { type: 'wireguard', kind: 'hub', name: 'lab-hub', address: '10.99.0.1/24', listen_port: 51820 };
    expect(networkChanges(hub, { ...hub, dns: { domain: 'vpn.internal', static_entries: [{ name: 'broker.vpn.internal', addresses: ['10.99.0.5'] }] } })).toEqual([
      { field: 'DNS domain', from: '—', to: 'vpn.internal' },
      { field: 'DNS', from: '—', to: 'broker.vpn.internal 10.99.0.5' },
    ]);
  });
});

describe('the names a DNS domain gives and the static entries in the zones of every network (#166)', () => {
  const lanForm = { ...emptyNetworkForm('lan', '10.30.0.1/24'), name: 'cams', ports: ['eth3'] };
  const member = (id: string, name: string, extra: Partial<DnsMember> = {}): DnsMember => ({ id, name, label: name.toLowerCase().replace(/_/g, '-'), derived: true, client: false, ...extra });

  it("refuses a domain that would give a device of the network the gateway's name, or two of its members one name", () => {
    const err = (members: DnsMember[], dnsDomain = 'cams.internal') => networkFormErrors({ ...lanForm, dnsDomain }, { ...ctx, members }).dnsDomain;
    expect(err([member('a', 'Cam_1'), member('b', 'Door')])).toBeUndefined();
    expect(err([member('a', 'GW')])).toBe("With cams.internal, the device GW would be gw.cams.internal, the gateway's own name: give the device a DNS name first.");
    expect(err([member('a', 'Cam_1'), member('b', 'cam-1')])).toBe('With cams.internal, the device Cam_1 and the device cam-1 would both be cam-1.cams.internal: give the device a DNS name first.');
    expect(err([member('a', 'Door', { label: 'cam-1', derived: false }), member('b', 'Cam_1')])).toMatch(/the device Door and the device Cam_1 would both be cam-1.cams.internal: give the device a DNS name first/);
    expect(err([member('a', 'Cam_1'), member('b', 'Other', { label: 'cam-1', derived: false })])).toMatch(/give the device another DNS name first/);
    expect(err([member('a', 'rA', { client: true }), member('b', 'RA', { client: true })])).toBe(
      'With cams.internal, the WireGuard client rA and the WireGuard client RA would both be ra.cams.internal: rename the WireGuard client first.',
    );
    // a member without a label is named nowhere; without a domain nothing is named
    expect(err([member('a', '__', { label: '' }), member('b', '--', { label: '' })])).toBeUndefined();
    expect(err([member('a', 'GW')], '')).toBeUndefined();
  });

  it('collects the members of a network in UUID order: its configured devices with their DNS names, and the clients of the hub', () => {
    const devices = {
      'b-dev': { name: 'Cam_1', network: 'n1' },
      'a-dev': { name: 'Door', network: 'n1', dns_name: 'tuer' },
      'c-dev': { name: 'Elsewhere', network: 'n2' },
      'd-dev': { name: 'Roaming' },
    };
    expect(networkMembers('n1', devices, { 'c-cli': { name: 'rA' } })).toEqual([
      { id: 'a-dev', name: 'Door', label: 'tuer', derived: false, client: false },
      { id: 'b-dev', name: 'Cam_1', label: 'cam-1', derived: true, client: false },
      { id: 'c-cli', name: 'rA', label: 'ra', derived: true, client: true },
    ]);
    expect(networkMembers('n3', devices, {})).toEqual([]);
  });

  it("refuses a static entry that is the gateway's name or another network's entry in that network's zone", () => {
    const others: NetworkContext = {
      ...ctx,
      others: [
        { ...ctx.others[0]!, domain: 'iot.internal', staticNames: ['broker.iot.internal', 'mock.example', '*.wild.iot.internal'] },
        { ...ctx.others[1]!, staticNames: ['shared.example'] },
      ],
    };
    const err = (staticEntries: string, dnsDomain = '') => networkFormErrors({ ...lanForm, dnsDomain, staticEntries }, others).staticEntries;
    expect(err('GW.iot.internal 10.30.0.9')).toBe("GW.iot.internal is the gateway's own name in IoT; a static entry cannot take it.");
    expect(err('Broker.iot.internal 10.30.0.5')).toBe('Broker.iot.internal is a static entry of IoT too; a name of the zone iot.internal has one entry.');
    // in the form's own zone the same
    expect(err('gw.cams.internal 10.30.0.9', 'cams.internal')).toBe("gw.cams.internal is the gateway's own name in this network; a static entry cannot take it.");
    // outside every zone, each network has its own entries; a wildcard is no name of a zone
    expect(err('mock.example 10.30.0.6\nshared.example 10.30.0.7')).toBeUndefined();
    expect(err('*.wild.iot.internal 10.30.0.8\nother.iot.internal 10.30.0.5')).toBeUndefined();
  });

  it("refuses a domain that makes another network's static entry the gateway's name or one name of two networks", () => {
    const with_ = (a: string[], b: string[]): NetworkContext => ({ ...ctx, others: [{ ...ctx.others[0]!, staticNames: a }, { ...ctx.others[1]!, staticNames: b }] });
    const err = (c: NetworkContext) => networkFormErrors({ ...lanForm, dnsDomain: 'cams.internal' }, c).dnsDomain;
    expect(err(with_(['broker.cams.internal'], ['mock.cams.internal']))).toBeUndefined();
    expect(err(with_(['GW.cams.internal'], []))).toBe("IoT has the static entry gw.cams.internal, which cams.internal makes the gateway's own name in this network: remove the entry first.");
    expect(err(with_(['broker.cams.internal'], ['Broker.cams.internal']))).toBe(
      'IoT and lab-hub both have the static entry broker.cams.internal; a name of the zone cams.internal has one entry: remove one first.',
    );
    // outside the domain they do not meet
    expect(err(with_(['broker.example'], ['broker.example']))).toBeUndefined();
  });
});
