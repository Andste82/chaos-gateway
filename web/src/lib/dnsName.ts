// The gateway's own DNS names (issue #166, plan §2.6): a network with `dns.domain` is a zone the DNS proxy
// answers for every client, with `gw.<domain>` for the gateway and `<label>.<domain>` for every configured
// device and WireGuard client in it. The rules mirror the gateway's (internal/domain/dnsnames.go), so the
// forms refuse what the gateway refuses and warn where its preview warns: the same derivation of a label
// from a device name, the same reserved domains, the same private namespaces.
import type { Device, Network, WireGuardClient, WireGuardNetwork } from '../api/generated/model';

/** The label of the gateway's own name in every zone: gw.<domain>. */
export const gatewayLabel = 'gw';

/** The longest DNS label (RFC 1035). */
const maxLabel = 63;

/** The longest domain of a network: a 63-character label and a dot under it stay within 253 characters. */
export const maxDomain = 189;

/**
 * The DNS label derived from a device name, as the gateway derives it: lower case (ASCII), every character
 * outside a-z and 0-9 becomes `-`, runs of `-` collapse to one, a leading or trailing `-` is removed, and the
 * label is cut at 63 characters (and a `-` the cut leaves at the end is removed too). A name without a letter
 * or a digit gives "": such a device has no DNS name.
 */
export function dnsLabel(name: string): string {
  // bytes, not characters, as the gateway does: every byte of a multi-byte character is outside a-z0-9
  const bytes = new TextEncoder().encode(name);
  let out = '';
  let dash = false;
  for (const b of bytes) {
    let c = b;
    if (c >= 0x41 && c <= 0x5a) c += 0x20;
    if ((c >= 0x61 && c <= 0x7a) || (c >= 0x30 && c <= 0x39)) {
      if (dash && out) out += '-';
      dash = false;
      out += String.fromCharCode(c);
      continue;
    }
    dash = true;
  }
  return out.length > maxLabel ? out.slice(0, maxLabel).replace(/-+$/, '') : out;
}

/** A device's label: its `dns_name`, else the label derived from its name. */
export function deviceDnsLabel(d: Pick<Device, 'name' | 'dns_name'>): { label: string; derived: boolean } {
  if (d.dns_name) return { label: d.dns_name.toLowerCase(), derived: false };
  return { label: dnsLabel(d.name), derived: true };
}

/** A name as every comparison of names takes it: lower case, without a trailing dot. */
export function normalDnsName(s: string): string {
  return s.trim().toLowerCase().replace(/\.$/, '');
}

/** The DNS domain of a network (`dns.domain`, a local network's or a WireGuard network's), or "" without one. */
export function networkDomain(n: Network | undefined): string {
  const d = n?.type === 'lan' ? n.dns?.domain : (n as WireGuardNetwork | undefined)?.dns?.domain;
  return d ? normalDnsName(d) : '';
}

/** Whether `name` is `domain` or lies under it (both lower case). */
export function inDomain(name: string, domain: string): boolean {
  return name === domain || name.endsWith(`.${domain}`);
}

/** The top-level domains a network's domain must not be or lie under, with the reason. */
const reservedTopLevel: Record<string, string> = {
  local: 'local is the domain of multicast DNS (RFC 6762): its names never reach a DNS server',
  localhost: 'localhost names the host itself (RFC 6761)',
  invalid: 'invalid is reserved to never resolve (RFC 6761)',
  onion: "onion is the domain of Tor's hidden services (RFC 7686)",
  alt: 'alt is reserved for names outside the DNS (RFC 9476)',
  arpa: 'arpa is the infrastructure domain, the zone of the reverse names (PTR) among it; only home.arpa is for home networks (RFC 8375)',
};

/**
 * Why a domain cannot be a network's domain (the gateway's `reserved_domain`), or undefined when it can:
 * it is or lies under local, localhost, invalid, onion, alt or arpa (home.arpa and names under it are
 * allowed), or its last label is all digits (it looks like an IP address).
 */
export function reservedDomain(domain: string): string | undefined {
  const d = normalDnsName(domain);
  if (inDomain(d, 'home.arpa')) return undefined;
  const tld = d.slice(d.lastIndexOf('.') + 1);
  // own keys only: `in` would also see Object.prototype (lab.constructor would be refused for "function Object()")
  if (Object.hasOwn(reservedTopLevel, tld)) return reservedTopLevel[tld];
  if (/^\d+$/.test(tld)) return `the last label ${tld} is all digits: the domain looks like an IP address, and a top-level label is never numeric (RFC 1123, RFC 3696)`;
  return undefined;
}

/** Whether a domain lies in a namespace meant for private use: .internal (ICANN 2024), .test (RFC 6761) or home.arpa (RFC 8375). */
export function privateDomain(domain: string): boolean {
  const d = normalDnsName(domain);
  return ['internal', 'test', 'home.arpa'].some((p) => inDomain(d, p));
}

/** Whether a domain is a single label other than internal and test: the gateway answers every name under that top-level domain itself. */
export function topLevelDomain(domain: string): boolean {
  const d = normalDnsName(domain);
  return d !== '' && !d.includes('.') && d !== 'internal' && d !== 'test';
}

/**
 * The warning of the gateway's preview about a domain it accepts (`domain_is_top_level` or
 * `domain_not_private`), or undefined for a domain under .internal, .test or home.arpa.
 */
export function domainWarning(domain: string): string | undefined {
  const d = normalDnsName(domain);
  if (!d || reservedDomain(d)) return undefined;
  if (topLevelDomain(d)) return `The gateway answers every name under .${d} itself; real names under it become NXDOMAIN for every client (use a domain under .internal, .test or home.arpa).`;
  if (!privateDomain(d)) return `${d} is not under .internal, .test or home.arpa: the gateway answers every name under it itself, so names under it no longer go upstream.`;
  return undefined;
}

/** The domain the network form proposes for a network: its name as a label under .internal ("IoT" → iot.internal); "" for a name that gives no label. */
export function suggestedDomain(networkName: string): string {
  const label = dnsLabel(networkName);
  return label ? `${label}.internal` : '';
}

/**
 * Why a domain cannot be a network's next to the domains of the other networks: another network has it
 * (`duplicate_domain`), or it lies under another network's domain or that one under it (`nested_domain`);
 * undefined when it does not collide.
 */
export function domainConflict(domain: string, others: { name: string; domain?: string }[]): string | undefined {
  const d = normalDnsName(domain);
  if (!d) return undefined;
  for (const o of others) {
    const od = o.domain ? normalDnsName(o.domain) : '';
    if (!od) continue;
    if (od === d) return `${d} is already the domain of ${o.name}; a domain belongs to one network.`;
    if (inDomain(d, od)) return `${d} lies under ${od}, the domain of ${o.name}: two zones would answer the same names.`;
    if (inDomain(od, d)) return `${od}, the domain of ${o.name}, lies under ${d}: two zones would answer the same names.`;
  }
  return undefined;
}

/** A member of a network in the gateway's DNS (#166): a configured device of the network or a client of the hub, with its label. */
export interface DnsMember {
  id: string;
  name: string;
  label: string;
  /** The label is derived from the name (no `dns_name`); a WireGuard client's always is. */
  derived: boolean;
  client: boolean;
}

/**
 * The members a domain of the network `id` would name, in the order the gateway checks them (by UUID): the
 * configured devices whose network it is and the clients of the hub. A device placed by observation (no
 * network) is named at runtime and is not among them.
 */
export function networkMembers(
  id: string,
  devices: Record<string, Pick<Device, 'name' | 'network' | 'dns_name'>>,
  clients: Record<string, Pick<WireGuardClient, 'name'>>,
): DnsMember[] {
  const out: DnsMember[] = [];
  for (const [did, d] of Object.entries(devices)) {
    if (d.network !== id) continue;
    out.push({ id: did, name: d.name, ...deviceDnsLabel(d), client: false });
  }
  for (const [cid, c] of Object.entries(clients)) out.push({ id: cid, name: c.name, label: dnsLabel(c.name), derived: true, client: true });
  return out.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

function memberWhat(m: DnsMember): string {
  return m.client ? `the WireGuard client ${m.name}` : `the device ${m.name}`;
}

function memberAdvice(m: DnsMember): string {
  if (m.client) return 'rename the WireGuard client';
  return m.derived ? 'give the device a DNS name' : 'give the device another DNS name';
}

/**
 * Why `domain` cannot be the domain of a network with these members (the gateway's `reserved_name` and
 * `duplicate_dns_name` at the device): one of them would be gw.<domain>, the gateway's own name, or two of them
 * would have one name; undefined when every member gets a name of its own.
 */
export function membersConflict(domain: string, members: DnsMember[]): string | undefined {
  const d = normalDnsName(domain);
  if (!d) return undefined;
  const first = new Map<string, DnsMember>();
  for (const m of members) {
    if (!m.label) continue;
    if (m.label === gatewayLabel) return `With ${d}, ${memberWhat(m)} would be gw.${d}, the gateway's own name: ${memberAdvice(m)} first.`;
    const other = first.get(m.label);
    if (other) return `With ${d}, ${memberWhat(other)} and ${memberWhat(m)} would both be ${m.label}.${d}: ${memberAdvice(m)} first.`;
    first.set(m.label, m);
  }
  return undefined;
}
