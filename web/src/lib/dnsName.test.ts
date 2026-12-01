import { describe, expect, it } from 'vitest';
import type { LanNetwork, WireGuardNetwork } from '../api/generated/model';
import { deviceDnsLabel, dnsLabel, domainConflict, domainWarning, inDomain, networkDomain, privateDomain, reservedDomain, suggestedDomain, topLevelDomain } from './dnsName';

// The gateway's own DNS names (#166): the rules of the gateway (internal/domain/dnsnames.go), with the
// same vectors as its tests, so the forms refuse and warn as the gateway does.

describe('the DNS label of a device name (#166)', () => {
  it('derives one lower-case label, with the vectors of the gateway', () => {
    const vectors: [string, string][] = [
      ['Kamera Flur 1', 'kamera-flur-1'], // not a valid Name today (no spaces), the derivation handles it
      ['Kamera_Flur_1', 'kamera-flur-1'],
      ['Kamera_Flur.1', 'kamera-flur-1'],
      ['ESP32-42', 'esp32-42'],
      ['a--b', 'a-b'],
      ['x_', 'x'],
      ['_x', 'x'],
      ['a.b', 'a-b'],
      ['a_b', 'a-b'],
      ['Müller', 'm-ller'],
      ['-', ''],
      ['_.', ''],
      ['Ä', ''],
      ['', ''],
      ['a'.repeat(63), 'a'.repeat(63)],
      ['A'.repeat(64), 'a'.repeat(63)],
      // the cut at 63 characters ends in `-`, which goes too
      [`${'a'.repeat(62)}_b`, 'a'.repeat(62)],
    ];
    for (const [name, want] of vectors) expect(dnsLabel(name), name).toBe(want);
  });

  it("is the device's dns_name when it has one, else derived from its name", () => {
    expect(deviceDnsLabel({ name: 'Kamera_Flur_1' })).toEqual({ label: 'kamera-flur-1', derived: true });
    expect(deviceDnsLabel({ name: 'Kamera_Flur_1', dns_name: 'cam1' })).toEqual({ label: 'cam1', derived: false });
    // an empty dns_name counts as none, as for the gateway
    expect(deviceDnsLabel({ name: 'Kamera_Flur_1', dns_name: '' })).toEqual({ label: 'kamera-flur-1', derived: true });
  });
});

describe('the domain of a network (#166)', () => {
  it('refuses local, localhost, invalid, onion, alt, arpa and names under them, and a numeric last label; home.arpa is allowed', () => {
    for (const d of ['local', 'lab.local', 'localhost', 'x.invalid', 'x.onion', 'alt', 'in-addr.arpa', 'arpa', '10.10', '1.2.3.4', 'lab.123']) expect(reservedDomain(d), d).toBeDefined();
    expect(reservedDomain('lab.local')).toMatch(/multicast DNS \(RFC 6762\)/);
    expect(reservedDomain('10.10')).toMatch(/the last label 10 is all digits/);
    for (const d of ['home.arpa', 'lab.home.arpa', 'lab.internal', 'x.test', 'lab', 'lab.testbed', 'example.com', 'lab1.internal']) expect(reservedDomain(d), d).toBeUndefined();
    // the keys of Object.prototype are no reserved top-level domains
    for (const d of ['lab.constructor', 'tostring', 'x.hasownproperty', 'lab.__proto__']) expect(reservedDomain(d), d).toBeUndefined();
  });

  it('knows the private namespaces and the top-level domains, as the gateway', () => {
    const priv: [string, boolean][] = [
      ['internal', true],
      ['x.internal', true],
      ['x.test', true],
      ['home.arpa', true],
      ['a.home.arpa', true],
      ['lab.testbed', false],
      ['lab', false],
      ['xinternal', false],
      ['example.com', false],
    ];
    for (const [d, want] of priv) expect(privateDomain(d), d).toBe(want);
    const top: [string, boolean][] = [
      ['lab', true],
      ['com', true],
      ['internal', false],
      ['test', false],
      ['x.lab', false],
    ];
    for (const [d, want] of top) expect(topLevelDomain(d), d).toBe(want);
    expect(inDomain('a.lab.internal', 'lab.internal')).toBe(true);
    expect(inDomain('lab.internal', 'lab.internal')).toBe(true);
    expect(inDomain('xlab.internal', 'lab.internal')).toBe(false);
  });

  it('warns of a top-level domain and of a domain outside the private namespaces, with the texts of the preview', () => {
    expect(domainWarning('lab')).toBe('The gateway answers every name under .lab itself; real names under it become NXDOMAIN for every client (use a domain under .internal, .test or home.arpa).');
    expect(domainWarning('lab.testbed')).toBe(
      'lab.testbed is not under .internal, .test or home.arpa: the gateway answers every name under it itself, so names under it no longer go upstream.',
    );
    for (const d of ['lab.internal', 'internal', 'x.test', 'home.arpa', '']) expect(domainWarning(d), d).toBeUndefined();
    // a refused domain has its error, no warning besides
    expect(domainWarning('lab.local')).toBeUndefined();
  });

  it('proposes the network name as a label under .internal', () => {
    expect(suggestedDomain('IoT')).toBe('iot.internal');
    expect(suggestedDomain('Lab_2')).toBe('lab-2.internal');
    expect(suggestedDomain('_')).toBe('');
  });

  it('refuses the domain of another network and one nested in it, either way', () => {
    const others = [{ name: 'IoT', domain: 'iot.internal' }, { name: 'Test' }];
    expect(domainConflict('iot.internal', others)).toBe('iot.internal is already the domain of IoT; a domain belongs to one network.');
    expect(domainConflict('IoT.Internal.', others)).toMatch(/^iot.internal is already the domain of IoT/);
    expect(domainConflict('cams.iot.internal', others)).toBe('cams.iot.internal lies under iot.internal, the domain of IoT: two zones would answer the same names.');
    expect(domainConflict('internal', others)).toBe('iot.internal, the domain of IoT, lies under internal: two zones would answer the same names.');
    expect(domainConflict('lab.internal', others)).toBeUndefined();
    expect(domainConflict('xiot.internal', others)).toBeUndefined();
  });

  it('is read from a local network and from a WireGuard network', () => {
    const lan: LanNetwork = { type: 'lan', name: 'IoT', address: '10.10.0.1/24', interfaces: [], dns: { domain: 'iot.internal' } };
    const hub: WireGuardNetwork = { type: 'wireguard', kind: 'hub', name: 'lab-hub', address: '10.99.0.1/24', listen_port: 51820, dns: { domain: 'vpn.internal' } };
    expect(networkDomain(lan)).toBe('iot.internal');
    expect(networkDomain(hub)).toBe('vpn.internal');
    expect(networkDomain({ ...lan, dns: {} })).toBe('');
    expect(networkDomain(undefined)).toBe('');
  });
});
