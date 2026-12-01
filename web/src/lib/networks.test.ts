import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import type { Configuration, NetworkView, WireGuardClient } from '../api/generated/model';
import { CompleteSetupBody } from '../api/generated/zod/system/system';
import {
  cellOf,
  clientDnsChange,
  clientFieldOf,
  clientFormErrors,
  clientNameError,
  clientFromForm,
  reachChoices,
  effectivePools,
  emptyClientForm,
  formFromClient,
  matrixChanges,
  nextFreeAddress,
  reservationPool,
  reservationPoolHint,
  parseSubnet,
  subnetText,
  takenClientNames,
  baseConfigNames,
  toggleCell,
  formatIPv4,
  keysText,
  rotatedKeyError,
  withEnabled,
  withRotatedKeys,
} from './networks';

const IOT = '0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21';
const TEST = '2c9b8e7f-6a54-4e2f-9d1c-8b3a4f6ea1d7';
const HUB = '4e2f9d1c-8b3a-4f6e-a1d7-2c9b8e7f6a54';

const networks: NetworkView[] = [
  { id: IOT, config: { type: 'lan', name: 'IoT', interfaces: [{ name: 'eth1' }], address: '10.10.0.1/24' }, status: { state: 'ok' } },
  { id: TEST, config: { type: 'lan', name: 'Test', interfaces: [{ name: 'eth2' }], address: '10.20.0.1/24' }, status: { state: 'ok' } },
  { id: HUB, config: { type: 'wireguard', kind: 'hub', name: 'lab-hub', address: '10.99.0.1/24', listen_port: 51820 }, status: { state: 'ok' } },
];

describe('IPv4 of the networks', () => {
  it('reads a subnet with its network and broadcast address', () => {
    const s = parseSubnet('10.99.0.1/24')!;
    expect([formatIPv4(s.network), formatIPv4(s.broadcast), s.len]).toEqual(['10.99.0.0', '10.99.0.255', 24]);
    expect(subnetText('10.10.0.1/24')).toBe('10.10.0.0/24');
    expect(parseSubnet('10.99.0.1')).toBeUndefined();
    expect(parseSubnet('10.99.0.300/24')).toBeUndefined();
  });

  it('the default DHCP pool is the second half of the subnet without the broadcast; configured pools replace it', () => {
    expect(effectivePools('10.10.0.1/24', undefined)).toEqual({ pools: [{ start: '10.10.0.128', end: '10.10.0.254' }], isDefault: true });
    // a gateway inside the second half splits it around its address (#110)
    expect(effectivePools('10.10.0.200/24', [])).toEqual({
      pools: [
        { start: '10.10.0.128', end: '10.10.0.199' },
        { start: '10.10.0.201', end: '10.10.0.254' },
      ],
      isDefault: true,
    });
    const own = [{ start: '10.10.0.100', end: '10.10.0.150' }];
    expect(effectivePools('10.10.0.1/24', own)).toEqual({ pools: own, isDefault: false });
  });

  // The table that `TestDefaultPoolForEverySubnetSizeAndGatewayPosition` (internal/kea) runs against
  // kea.DefaultPool: every subnet size from /16 to /32 with the gateway at the start of the subnet, at the end
  // of its first half, at its middle, in the middle of its second half and on its last usable address. The
  // browser names the pools the gateway hands out (#95, #110); the tests run from web/.
  const defaultPools = JSON.parse(readFileSync('../internal/kea/testdata/default_pool.json', 'utf8')) as {
    address: string;
    gateway_at: string;
    pools: { start: string; end: string }[];
  }[];

  it('the table covers every subnet size from /16 to /30', () => {
    const sizes = new Set(defaultPools.map((c) => Number(c.address.split('/')[1])));
    for (let bits = 16; bits <= 30; bits++) expect(sizes.has(bits), `/${bits}`).toBe(true);
  });

  it.each(defaultPools)('the default pools of $address (the gateway at the $gateway_at) are the ones of kea.DefaultPool', (c) => {
    expect(effectivePools(c.address, undefined)).toEqual({ pools: c.pools, isDefault: true });
  });
});

describe('a fixed address inside a DHCP pool (#76: a hint, not an error)', () => {
  const lan = { address: '10.10.0.1/24', dhcp: { pools: [{ start: '10.10.0.100', end: '10.10.0.149' }, { start: '10.10.0.200', end: '10.10.0.209' }] } };

  it('names the pool the address lies in, edges included', () => {
    expect(reservationPool(lan, '10.10.0.100')).toEqual({ pool: { start: '10.10.0.100', end: '10.10.0.149' }, isDefault: false });
    expect(reservationPool(lan, '10.10.0.149')?.pool.start).toBe('10.10.0.100');
    expect(reservationPool(lan, '10.10.0.205')?.pool.start).toBe('10.10.0.200');
    expect(reservationPoolHint(lan, '10.10.0.120')).toBe(
      '10.10.0.120 lies in the DHCP pool 10.10.0.100–10.10.0.149. The gateway allows it, but while another client holds the address the device gets a different one from the pool, until that lease is released; an address outside the pool is safer.',
    );
    // the network's name, when it has one, says whose pool it is
    expect(reservationPoolHint({ ...lan, name: 'IoT' }, ' 10.10.0.120 ')).toMatch(/^10\.10\.0\.120 lies in the DHCP pool 10\.10\.0\.100–10\.10\.0\.149 of IoT\. /);
  });

  it('uses the default pool, the second half of the subnet, when the network names none', () => {
    expect(reservationPool({ address: '10.10.0.1/24', dhcp: {} }, '10.10.0.200')).toEqual({ pool: { start: '10.10.0.128', end: '10.10.0.254' }, isDefault: true });
    expect(reservationPoolHint({ address: '10.10.0.1/24', dhcp: { enabled: true } }, '10.10.0.200')).toContain('the default DHCP pool 10.10.0.128–10.10.0.254');
    expect(reservationPool({ address: '10.10.0.1/24', dhcp: {} }, '10.10.0.42')).toBeUndefined();
    // a gateway inside the second half splits the default pool: the hint names the part the address lies in (#110)
    expect(reservationPoolHint({ address: '10.10.0.200/24', dhcp: {} }, '10.10.0.150')).toContain('the default DHCP pool 10.10.0.128–10.10.0.199');
    expect(reservationPoolHint({ address: '10.10.0.200/24', dhcp: {} }, '10.10.0.220')).toContain('the default DHCP pool 10.10.0.201–10.10.0.254');
  });

  it('has nothing to say outside the pools, without DHCP or for an address that is none', () => {
    expect(reservationPool(lan, '10.10.0.42')).toBeUndefined();
    expect(reservationPool(lan, '10.10.0.150')).toBeUndefined();
    expect(reservationPool({ ...lan, dhcp: { ...lan.dhcp, enabled: false } }, '10.10.0.120')).toBeUndefined();
    expect(reservationPool({ address: '10.10.0.1/24' }, '10.10.0.200')).toBeUndefined();
    expect(reservationPool(lan, '10.10.0.300')).toBeUndefined();
    expect(reservationPoolHint(lan, undefined)).toBeUndefined();
  });
});

describe('the next free tunnel address of a hub (plan M14, computed client-side)', () => {
  it('is the lowest host address that is not the gateway and not taken', () => {
    expect(nextFreeAddress('10.99.0.1/24', [])).toBe('10.99.0.2');
    expect(nextFreeAddress('10.99.0.1/24', ['10.99.0.2', '10.99.0.4'])).toBe('10.99.0.3');
    // the gateway's address need not be the first one
    expect(nextFreeAddress('10.99.0.254/24', [])).toBe('10.99.0.1');
  });

  it('is none when the subnet is full, and a /30 has two hosts', () => {
    expect(nextFreeAddress('10.99.0.1/30', ['10.99.0.2'])).toBeUndefined();
    expect(nextFreeAddress('10.99.0.1/30', [])).toBe('10.99.0.2');
    expect(nextFreeAddress('nonsense', [])).toBeUndefined();
  });
});

describe('the add-client form', () => {
  const ctx = { hubAddress: '10.99.0.1/24', usedAddresses: ['10.99.0.2'], takenNames: ['ra', 'esp32-42'] };

  it('accepts a name and a free address of the hub', () => {
    expect(clientFormErrors({ ...emptyClientForm('10.99.0.3'), name: 'laptop' }, ctx)).toEqual({});
  });

  it('says under each field what is wrong', () => {
    const e = (over: Partial<ReturnType<typeof emptyClientForm>>) => clientFormErrors({ ...emptyClientForm('10.99.0.3'), name: 'laptop', ...over }, ctx);
    expect(e({ name: '' }).name).toMatch(/required/);
    expect(e({ name: '-bad' }).name).toMatch(/starts with a letter or digit/);
    expect(e({ name: 'rA' }).name).toMatch(/already called rA/);
    expect(e({ address: '10.98.0.3' }).address).toMatch(/hub's subnet 10.99.0.0\/24/);
    expect(e({ address: '10.99.0.2' }).address).toMatch(/Another client/);
    expect(e({ address: '10.99.0.1' }).address).toMatch(/gateway's own/);
    expect(e({ address: '10.99.0.255' }).address).toMatch(/broadcast/);
    expect(e({ address: 'x' }).address).toMatch(/IPv4 address/);
    expect(e({ clientNetworks: '10.50.0.0/24, 10.51.0.0' }).clientNetworks).toMatch(/10.51.0.0 is no IPv4 network/);
    expect(e({ clientNetworks: '10.99.0.0/25' }).clientNetworks).toMatch(/hub's own subnet/);
    expect(e({ dns: 'custom', dnsServers: '' }).dnsServers).toMatch(/at least one/);
    expect(e({ dns: 'custom', dnsServers: '1.1.1.1, x' }).dnsServers).toMatch(/IPv4 addresses/);
    expect(e({ keepalive: '25 seconds' }).keepalive).toMatch(/duration/);
    expect(e({ keyMode: 'provided', publicKey: 'short' }).publicKey).toMatch(/public key/);
    expect(e({ keyMode: 'provided', publicKey: 'kso2jlxO7Hjdde1KFPmTsqV7PJV47Pqi3agv3NqKxiY=' }).publicKey).toBeUndefined();
  });

  // #166: a client's name is its DNS name in the hub's domain, derived and never set apart; the gateway refuses a label
  // that a device or another client has there, and gw, and would put the error on whichever of the two comes later by
  // UUID, perhaps on a client the admin did not touch. The dialog says it under the new client's name.
  it("refuses a name whose DNS name in the hub's domain is taken or the gateway's own", () => {
    const dns = { ...ctx, domain: 'vpn.internal', dnsLabels: { 'r-a': 'WireGuard client r.A', cam: 'device Cam' } };
    const e = (name: string, c = dns) => clientFormErrors({ ...emptyClientForm('10.99.0.3'), name }, c).name;
    // r_A is another name than r.A (the names differ ignoring case), but both are r-a in DNS
    expect(e('r_A')).toBe('r-a.vpn.internal is already the DNS name of WireGuard client r.A; choose another name.');
    expect(e('CAM')).toBe('cam.vpn.internal is already the DNS name of device Cam; choose another name, or set a DNS name on device Cam.');
    expect(e('GW')).toBe("gw.vpn.internal is the gateway's own name; choose another name.");
    expect(e('laptop')).toBeUndefined();
    // a label is not an inherited key of a plain object
    expect(e('constructor')).toBeUndefined();
    // without a domain the names are not DNS names
    expect(e('r_A', { ...dns, domain: '' })).toBeUndefined();
    expect(e('gw', { ...dns, domain: '' })).toBeUndefined();
  });

  it('builds the client the configuration stores, which a candidate of the spec accepts', () => {
    const c = clientFromForm({
      ...emptyClientForm('10.99.0.3'),
      name: 'laptop',
      clientNetworks: '10.50.0.0/24 10.51.0.0/24',
      reachable: [`network:${IOT}`, 'uplink'],
      dns: 'custom',
      dnsServers: '1.1.1.1',
      keepalive: '10s',
      presharedKey: true,
      exportOnce: true,
    });
    expect(c).toEqual({
      name: 'laptop',
      address: '10.99.0.3',
      client_networks: ['10.50.0.0/24', '10.51.0.0/24'],
      reachable: [{ network: IOT }, { uplink: true }],
      dns: { mode: 'custom', servers: ['1.1.1.1'] },
      keepalive: '10s',
      key: { mode: 'generated', preshared_key: true, export_once: true },
    });
    // the defaults stay out: a client of name and address only
    expect(clientFromForm({ ...emptyClientForm('10.99.0.3'), name: 'phone' })).toEqual({ name: 'phone', address: '10.99.0.3', key: { mode: 'generated' } });
    const configuration = { schema_version: 1, uplink: { interface: { name: 'eth0' } }, management: { interface: { name: 'eth1' } }, networks: { [HUB]: { ...networks[2]!.config, clients: { 'c1000000-0000-4000-8000-000000000001': c } } } };
    expect(CompleteSetupBody.safeParse({ admin_password: 'correct horse battery', configuration }).error).toBeUndefined();
  });

  it('opens a client of the draft again as the form that made it', () => {
    const forms = [
      { ...emptyClientForm('10.99.0.3'), name: 'phone' },
      {
        ...emptyClientForm('10.99.0.4'),
        name: 'laptop',
        clientNetworks: '10.50.0.0/24, 10.51.0.0/24',
        reachable: [`network:${IOT}`, 'uplink'],
        dns: 'custom' as const,
        dnsServers: '1.1.1.1, 9.9.9.9',
        keepalive: '10s',
        presharedKey: true,
        exportOnce: true,
      },
      { ...emptyClientForm('10.99.0.5'), name: 'own-key', dns: 'none' as const, keyMode: 'provided' as const, publicKey: 'kso2jlxO7Hjdde1KFPmTsqV7PJV47Pqi3agv3NqKxiY=' },
    ];
    for (const f of forms) expect(formFromClient(clientFromForm(f))).toEqual(f);
  });

  it("offers the other clients' networks as what a client may reach, and sends them as client endpoints", () => {
    const RA = '9a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    const RB = '9a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4e';
    const clientsOf = (hub: string): Record<string, WireGuardClient> =>
      hub === HUB
        ? { [RA]: { name: 'rA', address: '10.99.0.2', client_networks: ['10.50.0.0/24'] }, [RB]: { name: 'rB', address: '10.99.0.3' } }
        : {};
    const keys = reachChoices(HUB, networks, clientsOf).map((c) => c.key);
    expect(keys).toEqual(['uplink', ...networks.filter((n) => n.id !== HUB).map((n) => `network:${n.id}`), `client:${RA}`]);
    expect(reachChoices(HUB, networks, clientsOf).at(-1)!.label).toBe('Client networks of rA (10.50.0.0/24)');
    // the client itself is not offered
    expect(reachChoices(HUB, networks, clientsOf, RA).map((c) => c.key)).not.toContain(`client:${RA}`);
    const c = clientFromForm({ ...emptyClientForm('10.99.0.4'), name: 'rC', reachable: [`client:${RA}`] });
    expect(c.reachable).toEqual([{ client: RA }]);
    expect(formFromClient(c).reachable).toEqual([`client:${RA}`]);
  });

  it("puts the gateway's messages under the field they are about", () => {
    expect(clientFieldOf('address')).toBe('address');
    expect(clientFieldOf('client_networks')).toBe('clientNetworks');
    expect(clientFieldOf('key')).toBe('publicKey');
    expect(clientFieldOf('client')).toBeUndefined();
    expect(clientFieldOf('reachable')).toBeUndefined();
  });
});

// #167: the add-client and the rename dialog check a client's name the same way, against the configuration the draft
// would make: what the gateway refuses, nothing it accepts.
describe("a client's name, new or renamed", () => {
  const RA = '9a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
  const RB = 'c1000000-0000-4000-8000-000000000002';
  const RX = 'c1000000-0000-4000-8000-000000000009';
  const ADMIN = '7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d';
  const CAM = 'e1000000-0000-4000-8000-000000000001';
  const PROBE = 'e1000000-0000-4000-8000-0000000000f1';
  const hubs: Record<string, Record<string, WireGuardClient>> = {
    [HUB]: { [RA]: { name: 'rA', address: '10.99.0.2' }, [RB]: { name: 'rB', address: '10.99.0.3' } },
    [ADMIN]: { [RX]: { name: 'admin-laptop', address: '10.98.0.2' } },
  };
  const GONE = 'c1000000-0000-4000-8000-00000000000a';
  const views = [
    { id: CAM, name: 'Cam-1', origin: 'configured' },
    { id: 'd1000000-0000-4000-8000-000000000001', name: 'phone', origin: 'discovered' },
    // the device view of a probe of the base revision: the probe is among the draft's probes, under its draft name
    { id: PROBE, name: 'probe-a', origin: 'probe' },
    // the device views of clients of the base revision: the client itself, and one the draft deleted
    { id: RA, name: 'rA', origin: 'wireguard_client' },
    { id: RB, name: 'rB', origin: 'wireguard_client' },
    { id: RX, name: 'admin-laptop', origin: 'wireguard_client' },
    { id: GONE, name: 'gone', origin: 'wireguard_client' },
  ];
  // the names of the draft's base revision, which the views above show as well
  const base = { [CAM]: 'Cam-1', [PROBE]: 'probe-a', [RA]: 'rA', [RB]: 'rB', [RX]: 'admin-laptop', [GONE]: 'gone' };
  const taken = (over: Partial<Parameters<typeof takenClientNames>[0]> = {}) =>
    takenClientNames({ deviceViews: views, devices: { [CAM]: { name: 'Cam-1' } }, probes: { [PROBE]: { name: 'probe-a' } }, hubs: [HUB, ADMIN], clientsOf: (h) => hubs[h] ?? {}, base, ...over });

  it("clientNameError gives the add dialog's messages: required, pattern, taken ignoring case, the DNS name gw or taken in the hub's domain", () => {
    const ctx = { takenNames: ['rb', 'cam-1'], domain: 'vpn.internal', dnsLabels: { rb: 'WireGuard client rB', cam: 'device Cam' } };
    expect(clientNameError('  ', ctx)).toBe('A name is required.');
    expect(clientNameError('-bad', ctx)).toBe('Letters, digits, dot, dash and underscore; it starts with a letter or digit (at most 63).');
    expect(clientNameError('RB', ctx)).toBe('A device or client is already called RB.');
    expect(clientNameError('rB_', ctx)).toBe('rb.vpn.internal is already the DNS name of WireGuard client rB; choose another name.');
    expect(clientNameError('GW', ctx)).toBe("gw.vpn.internal is the gateway's own name; choose another name.");
    expect(clientNameError(' laptop ', ctx)).toBeUndefined();
    // the add dialog says the same under the name
    expect(clientFormErrors({ ...emptyClientForm('10.99.0.4'), name: 'rB_' }, { ...ctx, hubAddress: '10.99.0.1/24', usedAddresses: [] }).name).toBe(clientNameError('rB_', ctx));
  });

  it("takenClientNames leaves out the client itself and the device views the draft's base has, and counts other hubs' clients, configured, discovered and probe devices", () => {
    expect(taken({ self: RA }).sort()).toEqual(['admin-laptop', 'cam-1', 'phone', 'probe-a', 'rb']);
    // a new client (no self) meets every client of the draft
    expect(taken()).toContain('ra');
    // a device view the base has is not counted: a client the draft deleted ("gone") leaves its name free
    expect(taken()).not.toContain('gone');
  });

  it('a name a newer revision took while the draft stays on an older base is taken: a member it added or a name it gave', () => {
    // another tab applied a revision after the draft's base: its client "laptop" and its device "Printer" are only in
    // the views, its rename of the probe only in the probe's view
    const newer = [
      ...views.filter((v) => v.id !== PROBE),
      { id: 'c1000000-0000-4000-8000-00000000000b', name: 'laptop', origin: 'wireguard_client' },
      { id: 'e1000000-0000-4000-8000-000000000002', name: 'Printer', origin: 'configured' },
      { id: PROBE, name: 'probe-new', origin: 'probe' },
    ];
    const names = taken({ deviceViews: newer, self: RA });
    expect(clientNameError('LAPTOP', { takenNames: names })).toBe('A device or client is already called LAPTOP.');
    expect(clientNameError('printer', { takenNames: names })).toBe('A device or client is already called printer.');
    expect(clientNameError('probe-new', { takenNames: names })).toBe('A device or client is already called probe-new.');
    // the names of the base stay as the draft has them: "gone" (deleted in the draft) is still free
    expect(clientNameError('gone', { takenNames: names })).toBeUndefined();
    // the client's own view never counts, even when a newer revision renamed it
    expect(taken({ deviceViews: [{ id: RA, name: 'rA-new', origin: 'wireguard_client' }], self: RA })).not.toContain('ra-new');
    // without a base (not loaded yet) every view counts but the client's own
    expect(taken({ base: undefined, self: RA })).toEqual(expect.arrayContaining(['gone', 'rb', 'admin-laptop']));
    expect(taken({ base: undefined, devices: {}, probes: {}, hubs: [], self: RA })).not.toContain('ra');
  });

  it("baseConfigNames gives the names of a configuration's devices, probes and WireGuard clients by id", () => {
    expect(baseConfigNames(undefined)).toBeUndefined();
    expect(
      baseConfigNames({
        devices: { [CAM]: { name: 'Cam-1' } },
        probes: { [PROBE]: { name: 'probe-a', network: HUB } },
        networks: { [HUB]: { type: 'wireguard', name: 'lab-hub', clients: { [RA]: { name: 'rA', address: '10.99.0.2' } } } },
      } as unknown as Configuration),
    ).toEqual({ [CAM]: 'Cam-1', [PROBE]: 'probe-a', [RA]: 'rA' });
  });

  it('probes count as the draft has them: one the draft adds is taken, one it deletes or renames leaves its name free', () => {
    // added in the draft, not applied yet: the gateway claims it in the same namespace and would refuse the client
    const added = taken({ probes: { [PROBE]: { name: 'probe-a' }, 'e1000000-0000-4000-8000-0000000000f2': { name: 'probe-b' } }, self: RA });
    expect(clientNameError('PROBE-B', { takenNames: added })).toBe('A device or client is already called PROBE-B.');
    // deleted in the draft: its device view still says probe-a, the gateway would accept the name
    expect(clientNameError('probe-a', { takenNames: taken({ probes: {}, self: RA }) })).toBeUndefined();
    // renamed in the draft: the old name is free, the new one taken
    const renamed = taken({ probes: { [PROBE]: { name: 'probe-z' } }, self: RA });
    expect(clientNameError('probe-a', { takenNames: renamed })).toBeUndefined();
    expect(clientNameError('probe-z', { takenNames: renamed })).toBe('A device or client is already called probe-z.');
  });

  it('a name another client gives up in the same draft is free', () => {
    // rA → rC, then rB → rA: rA is free for rB
    const renamed: typeof hubs = { ...hubs, [HUB]: { [RA]: { name: 'rC', address: '10.99.0.2' }, [RB]: { name: 'rB', address: '10.99.0.3' } } };
    const forRB = taken({ clientsOf: (h) => renamed[h] ?? {}, self: RB });
    expect(clientNameError('rA', { takenNames: forRB })).toBeUndefined();
    expect(clientNameError('rC', { takenNames: forRB })).toBe('A device or client is already called rC.');
    // a swap: each takes the other's name
    const swapped: typeof hubs = { ...hubs, [HUB]: { [RA]: { name: 'rB', address: '10.99.0.2' }, [RB]: { name: 'rB', address: '10.99.0.3' } } };
    expect(clientNameError('rA', { takenNames: taken({ clientsOf: (h) => swapped[h] ?? {}, self: RB }) })).toBeUndefined();
  });

  it('a name a deleted client or a renamed configured device leaves is free', () => {
    const withoutRB: typeof hubs = { ...hubs, [HUB]: { [RA]: hubs[HUB]![RA]! } };
    expect(clientNameError('rB', { takenNames: taken({ clientsOf: (h) => withoutRB[h] ?? {}, self: RA }) })).toBeUndefined();
    expect(clientNameError('Cam-1', { takenNames: taken({ devices: { [CAM]: { name: 'Cam-2' } }, self: RA }) })).toBeUndefined();
    // the discovered device still counts: adopting it later would collide
    expect(clientNameError('PHONE', { takenNames: taken({ self: RA }) })).toBe('A device or client is already called PHONE.');
  });

  it('a rename to another case of its own name is no collision', () => {
    const names = taken({ self: RA });
    expect(clientNameError('RA', { takenNames: names })).toBeUndefined();
    expect(clientNameError('ra', { takenNames: names, domain: 'vpn.internal', dnsLabels: { rb: 'WireGuard client rB' } })).toBeUndefined();
  });

  it('the DNS hint of a rename: the old and the new name in the hub\'s domain, the same name, no label, no domain', () => {
    expect(clientDnsChange('rA', 'laptop', 'vpn.internal')).toEqual({ from: 'ra.vpn.internal', to: 'laptop.vpn.internal', same: false });
    expect(clientDnsChange('rA', 'RA', 'vpn.internal')).toEqual({ from: 'ra.vpn.internal', to: 'ra.vpn.internal', same: true });
    expect(clientDnsChange('rA', '___', 'vpn.internal')).toEqual({ from: 'ra.vpn.internal', to: undefined, same: false });
    expect(clientDnsChange('rA', 'laptop', '')).toBeUndefined();
    expect(clientDnsChange('rA', 'laptop', undefined)).toBeUndefined();
  });
});

describe('the access matrix', () => {
  it('without an entry a test network reaches the uplink, everything else is blocked', () => {
    expect(cellOf([], `network:${IOT}`, 'uplink', networks)).toEqual({ policy: 'allow', explicit: false });
    expect(cellOf([], `network:${HUB}`, 'uplink', networks)).toEqual({ policy: 'deny', explicit: false });
    expect(cellOf([], `network:${IOT}`, `network:${TEST}`, networks)).toEqual({ policy: 'deny', explicit: false });
    // an entry may name the network by its name
    expect(cellOf([{ from: { network: 'IoT' }, to: { network: 'lab-hub' }, policy: 'allow' }], `network:${IOT}`, `network:${HUB}`, networks)).toEqual({
      policy: 'allow',
      explicit: true,
    });
  });

  it('a click flips the cell; an entry that says what the default says is removed', () => {
    const blocked = toggleCell([], `network:${IOT}`, 'uplink', networks);
    expect(blocked).toEqual([{ from: { network: IOT }, to: { uplink: true }, policy: 'deny' }]);
    expect(toggleCell(blocked, `network:${IOT}`, 'uplink', networks)).toEqual([]);
    const byName = [{ from: { network: 'IoT' }, to: { management: true as const }, policy: 'allow' as const }];
    expect(toggleCell(byName, `network:${IOT}`, 'management', networks)).toEqual([]);
  });

  it('says the changes in words', () => {
    const names = { network: (id: string) => networks.find((n) => n.id === id)?.config.name };
    const after = toggleCell(toggleCell([], `network:${IOT}`, 'uplink', networks), `network:${TEST}`, `network:${HUB}`, networks);
    expect(matrixChanges([], after, networks, names)).toEqual([
      { field: 'IoT → Internet', from: 'allowed', to: 'blocked' },
      { field: 'Test → lab-hub', from: 'blocked', to: 'allowed' },
    ]);
  });
});

describe('the client actions (P3-M14-01)', () => {
  const KEY = 'qU1BFDFDgsH5I7uGhzuhQjkMSw6bP8nXN6CN4AKxEF8=';
  const NEW_KEY = 'FHQNDwQocDIBvHWRCNqB4itfFryYORwJaqSuvgYzoUo=';

  it('disables a client with enabled false and enables it by leaving the default', () => {
    const c = { name: 'rA', address: '10.99.0.2', keepalive: '1s' };
    expect(withEnabled(c, false)).toEqual({ ...c, enabled: false });
    expect(withEnabled({ ...c, enabled: false }, true)).toEqual(c);
    // a client the configuration has with an explicit enabled: true keeps it, so an enable after a disable is no change
    expect(withEnabled({ ...c, enabled: false }, true, { ...c, enabled: true })).toEqual({ ...c, enabled: true });
    expect(withEnabled(c, false, { ...c, enabled: true })).toEqual({ ...c, enabled: false });
  });

  it('rotates generated keys by the next generation, checked against the spec', () => {
    const c = { name: 'rA', address: '10.99.0.2', key: { mode: 'generated' as const, preshared_key: true } };
    const r = withRotatedKeys(c);
    expect(r.key).toEqual({ mode: 'generated', preshared_key: true, generation: 2 });
    expect(withRotatedKeys(r).key?.generation).toBe(3);
    // a client without key settings has generated keys of generation 1
    expect(withRotatedKeys({ name: 'rB', address: '10.99.0.3' }).key).toEqual({ generation: 2 });
    expect(keysText(c)).toBe('generation 1');
    expect(keysText(r)).toBe('generation 2');
    const cfg = { schema_version: 1, uplink: { interface: { name: 'eth0' } }, management: { interface: { name: 'eth1' } } };
    const net = { type: 'wireguard', kind: 'hub', name: 'lab-hub', address: '10.99.0.1/24', listen_port: 51820, clients: { 'c1000000-0000-4000-8000-000000000001': r } };
    expect(CompleteSetupBody.safeParse({ admin_password: 'correct horse battery staple', configuration: { ...cfg, networks: { 'd1000000-0000-4000-8000-000000000001': net } } }).success).toBe(true);
  });

  it("rotates the client's own key by its new public key, which must be a key and a new one", () => {
    const c = { name: 'rP', address: '10.99.0.5', key: { mode: 'provided' as const, public_key: KEY } };
    expect(rotatedKeyError(c, 'abc')).toBe("The client's new WireGuard public key (44 characters of base64).");
    expect(rotatedKeyError(c, KEY)).toBe('This is the key the client has now.');
    expect(rotatedKeyError(c, ` ${NEW_KEY} `)).toBeUndefined();
    // no generation: the gateway refuses one for a client's own key
    expect(withRotatedKeys(c, NEW_KEY).key).toEqual({ mode: 'provided', public_key: NEW_KEY });
    expect(keysText(c)).toBe('public key qU1BFDFD…');
  });
});
