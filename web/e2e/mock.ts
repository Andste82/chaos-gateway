// A mocked gateway API for the Playwright tests (plan M12: "Playwright against a mocked API for
// every state"). It answers /api/v1 from data a test sets up, records the requests, and replaces
// the browser's EventSource with one the test drives (`emit`), so live updates are deterministic.
// The data use the generated types, so a change of the spec breaks the fixtures at compile time.
import type { Page, Request, Route } from '@playwright/test';
import { deviceDnsLabel, domainWarning, networkDomain, normalDnsName } from '../src/lib/dnsName';
import { discoveredDeviceId } from '../src/lib/ids';
import { applyMergePatch } from '../src/lib/mergePatch';
import { inSubnet, parseIPv4, parseSubnet, reservationPool } from '../src/lib/networks';
import type {
  AccessRuleView,
  Actor,
  ApiToken,
  ApiTokenCreate,
  ApplyResult,
  Artifact,
  AuditEntry,
  BlockingReference,
  Capabilities,
  Capture,
  CaptureRequest,
  CaptureStorage,
  CertificateInfo,
  Configuration,
  DeviceNtp,
  DhcpLease,
  DnsQueryLogEntry,
  DomainChange,
  Explanation,
  DeviceDns,
  DeviceView,
  Event as GatewayEvent,
  FaultView,
  Flow,
  GatewayState,
  GroupView,
  Health,
  HostInterface,
  InterceptFlow,
  LinuxObjectState,
  LinuxState,
  NetworkView,
  Overlay,
  OverlayRequest,
  PortForward,
  PortForwardView,
  PreviewPortForward,
  PreflightReport,
  Preview,
  ValidationError,
  ProfileView,
  Revision,
  RouteEntry,
  Routing,
  RoutingStatus,
  Run,
  RunReport,
  RunRequest,
  RunStep,
  Scenario,
  ScenarioView,
  Session,
  SetupStatus,
  SystemInfo,
  UplinkTrafficSample,
  UplinkView,
  WireGuardClient,
  WireGuardClientView,
  WireGuardNetwork,
  WireGuardPeerStatus,
  DiagnosticRequest,
  DiagnosticResult,
  CalibrationRequest,
  CalibrationResult,
  ProbeView,
} from '../src/api/generated/model';

export const IOT = '0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21';
export const TEST = '2c9b8e7f-6a54-4e2f-9d1c-8b3a4f6ea1d7';

/** The toast with this title (the visible one, not the screen reader's copy). */
export function toast(page: Page, title: string) {
  return page.locator('[data-kind]').filter({ hasText: title });
}

export function device(over: Partial<DeviceView> & { id: string; name: string }): DeviceView {
  return {
    origin: 'configured',
    network: IOT,
    observed: { online: true, macs: ['02:00:00:00:00:2a'], addresses: ['10.10.0.42'], sources: ['dhcp', 'neighbor'] },
    ...over,
  };
}

/** The sample lab of the prototype: two networks, configured and discovered devices, faults. */
export function sampleLab(now = Date.now()) {
  const devices: DeviceView[] = [
    device({
      id: 'a1b2c3d4-0000-4000-8000-000000000042',
      name: 'ESP32-42',
      config: { name: 'ESP32-42', identifiers: { macs: ['02:00:00:00:00:2a'] }, trusts_test_ca: false },
      observed: {
        online: true,
        macs: ['02:00:00:00:00:2a'],
        addresses: ['10.10.0.42'],
        sources: ['dhcp', 'neighbor', 'conntrack'],
        upload_bps: 3100,
        download_bps: 2400,
        flows_active: 3,
        last_seen: new Date(now - 2000).toISOString(),
        lease: {
          ip: '10.10.0.42',
          mac: '02:00:00:00:00:2a',
          hostname: 'esp32-42',
          network: IOT,
          expires_at: new Date(now + 58 * 60_000).toISOString(),
          state: 'active',
        },
      },
      effective: [{ family: 'impairment', layer: 'overlay', id: 'f0000000-0000-4000-8000-000000000001', summary: 'upload 200 ms ± 50 ms, download 200 ms ± 50 ms' }],
      overlays: ['f0000000-0000-4000-8000-000000000001'],
    }),
    device({
      id: 'a1b2c3d4-0000-4000-8000-000000000057',
      name: 'Sensor-07',
      observed: { online: true, macs: ['02:00:00:00:00:39'], addresses: ['10.10.0.57'], upload_bps: 800, download_bps: 8000 },
      // the configured fault sensor7-slow wins for it (the gateway's summary, as GET /devices sends it)
      effective: [{ family: 'impairment', layer: 'config', id: 'c0f00000-0000-4000-8000-000000000007', name: 'sensor7-slow', summary: 'download rate 64kbit' }],
    }),
    device({
      id: 'a1b2c3d4-0000-4000-8000-000000000059',
      name: 'Sensor-09',
      observed: { online: false, macs: ['02:00:00:00:00:3b'], addresses: [] },
    }),
    device({
      id: 'd15c0000-0000-4000-8000-3af19c2207b4',
      name: 'dev-3a-f1-9c-22-07-b4',
      origin: 'discovered',
      observed: { online: true, macs: ['3a:f1:9c:22:07:b4'], addresses: ['10.10.0.133'], sources: ['neighbor'], upload_bps: 1200, download_bps: 900 },
    }),
    device({
      id: 'a1b2c3d4-0000-4000-8000-000000000015',
      name: 'Test-Phone',
      network: TEST,
      observed: { online: true, macs: ['02:00:00:00:01:0f'], addresses: ['10.20.0.15'], upload_bps: 22000, download_bps: 840000 },
    }),
  ];
  const networks: NetworkView[] = [
    {
      id: IOT,
      config: { type: 'lan', name: 'IoT', interfaces: [{ name: 'eth1' }], address: '10.10.0.1/24', dhcp: { enabled: true } },
      status: { state: 'ok', interface: 'br-iot', dhcp: { enabled: true, leases_active: 3 } },
    },
    {
      id: TEST,
      config: { type: 'lan', name: 'Test', interfaces: [{ name: 'eth2' }], address: '10.20.0.1/24' },
      status: { state: 'ok', interface: 'br-test' },
    },
  ];
  const overlays: Overlay[] = [
    {
      id: 'f0000000-0000-4000-8000-000000000001',
      kind: 'fault',
      owner: { type: 'user', id: 'admin' },
      target: { device: devices[0]!.id },
      fault: { latency: '200ms', jitter: '50ms', loss: '5%', protocol: 'tcp', ports: [8883] },
      ttl: '5m',
      expires_at: new Date(now + 4 * 60_000 + 12_000).toISOString(),
      created_at: new Date(now - 48_000).toISOString(),
      updated_at: new Date(now - 48_000).toISOString(),
      generation: 41,
      counters: { packets: 18342, bytes: 2_400_000, epoch: 1 },
      state: 'effective',
    },
    {
      id: 'f0000000-0000-4000-8000-000000000002',
      kind: 'profile',
      owner: { type: 'token', id: 'ci' },
      target: { network: IOT },
      profile: 'lte',
      created_at: new Date(now - 600_000).toISOString(),
      updated_at: new Date(now - 600_000).toISOString(),
      generation: 40,
      counters: { packets: 2104, bytes: 120_000, epoch: 1 },
      state: 'partially_overridden',
    },
  ];
  const faults: FaultView[] = [
    {
      id: 'c0f00000-0000-4000-8000-000000000007',
      config: { name: 'sensor7-slow', source: { device: devices[1]!.id }, download: { rate: '64kbit' }, enabled: true },
      state: 'effective',
      counters: { packets: 2104, bytes: 300_000, epoch: 1 },
    },
  ];
  return { devices, networks, overlays, faults };
}

export const RULE_DNS = 'a1000000-0000-4000-8000-000000000001';
export const RULE_DOT = 'a1000000-0000-4000-8000-000000000002';
export const RULE_WEB = 'a1000000-0000-4000-8000-000000000003';
export const RULE_OVERLAY = 'f0000000-0000-4000-8000-0000000000a1';

/** Access rules of the sample lab: three configured rules and one overlay rule in front of them. */
export function withRules(m: MockGateway, now = Date.now()): MockGateway {
  m.config = {
    ...m.config,
    access_rules: {
      [RULE_DNS]: { name: 'no-dns', source: { network: IOT }, protocol: 'udp', ports: [53], action: 'drop' },
      [RULE_DOT]: { name: 'no-dot', source: { network: IOT }, protocol: 'tcp', ports: [853], action: 'reject', cut_existing: true },
      [RULE_WEB]: { name: 'test-web', source: { network: TEST }, destination: { uplink: true }, protocol: 'tcp', ports: [80, 443], action: 'allow' },
    },
    access_rule_order: [RULE_DOT, RULE_DNS, RULE_WEB],
  };
  m.ruleViews = {
    [RULE_DNS]: { counters: { packets: 311, bytes: 24_000, epoch: 1, last_match: new Date(now - 180_000).toISOString() } },
    [RULE_DOT]: { counters: { packets: 18342, bytes: 12_400_000, epoch: 1, last_match: new Date(now - 2_000).toISOString() } },
    [RULE_WEB]: { counters: { packets: 90211, bytes: 310_000_000, epoch: 1 } },
  };
  m.overlays = [
    ...m.overlays,
    {
      id: RULE_OVERLAY,
      kind: 'rule',
      owner: { type: 'token', id: 't1', name: 'ci-runner' },
      target: { network: IOT },
      rule: { protocol: 'tcp', ports: [8883], action: 'reset' },
      ttl: '10m',
      expires_at: new Date(now + 9 * 60_000).toISOString(),
      created_at: new Date(now - 60_000).toISOString(),
      updated_at: new Date(now - 60_000).toISOString(),
      generation: 42,
      counters: { packets: 57, bytes: 4_000, epoch: 1 },
      state: 'effective',
    },
  ];
  return m;
}

export const FWD_WEB = 'e1000000-0000-4000-8000-000000000001';
export const FWD_RANGE = 'e1000000-0000-4000-8000-000000000002';
export const FWD_SENSOR = 'e1000000-0000-4000-8000-000000000003';
export const FWD_ADMIN = 'e1000000-0000-4000-8000-000000000004';

/**
 * Port forwards of the sample lab (M35a): from the uplink TCP 8080 to ESP32-42:80 (active, counted), a UDP
 * range 8000-8010 to 10.20.0.50:9000-9010, TCP 2222 to Sensor-09 (it has no address: inactive), and from
 * the management network TCP 8443 to ESP32-42:443 (disabled).
 */
export function withForwards(m: MockGateway): MockGateway {
  m.config = {
    ...m.config,
    port_forwards: {
      [FWD_WEB]: { name: 'esp-web', protocol: 'tcp', entry: 'uplink', external_port: 8080, target: { device: 'a1b2c3d4-0000-4000-8000-000000000042' }, target_port: 80 },
      [FWD_RANGE]: { protocol: 'udp', entry: 'uplink', external_port: 8000, external_port_end: 8010, target: { address: '10.20.0.50' }, target_port: 9000 },
      [FWD_SENSOR]: { name: 'sensor-ssh', protocol: 'tcp', entry: 'uplink', external_port: 2222, target: { device: 'a1b2c3d4-0000-4000-8000-000000000059' }, target_port: 22 },
      [FWD_ADMIN]: { name: 'esp-admin', protocol: 'tcp', entry: 'management', external_port: 8443, target: { device: 'a1b2c3d4-0000-4000-8000-000000000042' }, target_port: 443, enabled: false },
    },
  };
  m.forwardViews = { [FWD_WEB]: { counters: { packets: 12, bytes: 720, epoch: 1 } }, [FWD_RANGE]: { counters: { packets: 3, bytes: 240, epoch: 1 } } };
  return m;
}

/** A gateway with the feature `probes` and the probe probe-a on IoT, in the configuration and as the gateway lists it (M26a). */
export function withProbes(m: MockGateway): MockGateway {
  const probe = sampleProbe();
  m.capabilities.features = [...m.capabilities.features, 'probes'];
  m.probes = [probe];
  m.config = { ...m.config, probes: { [probe.id]: probe.config } };
  return m;
}

export const SCN_MQTT = '5c000000-0000-4000-8000-000000000001';
export const SCN_BOOT = '5c000000-0000-4000-8000-000000000002';
export const ESP32 = 'a1b2c3d4-0000-4000-8000-000000000042';
/** The built-in profile lte of the mock (its UUID is what a stored scenario refers to). */
export const LTE_ID = 'b0000000-0000-5000-8000-0000000000e1';

/** The scenario of plan §2.10: the broker is slowed, made lossy and cut, then everything is restored. */
export function mqttOutage(): Scenario {
  return {
    name: 'mqtt-outage',
    description: 'The broker gets slow, lossy and then unreachable; the device must reconnect.',
    target: { device: ESP32 },
    capture: true,
    steps: [
      { id: 'normal', at: '0s', profile: LTE_ID },
      { id: 'slow', at: '10s', fault: { latency: '200ms', jitter: '50ms' } },
      { id: 'lossy', at: '20s', fault: { latency: '200ms', jitter: '50ms', loss: '10%' } },
      { id: 'cut', at: '30s', rule: { action: 'drop', protocol: 'tcp', ports: [8883], cut_existing: true } },
      { id: 'restore', at: '45s', restore: true },
    ],
    checks: [
      { reconnected: { protocol: 'tcp', ports: [8883] }, window: { from: 'restore', within: '30s' } },
      { dns_query_seen: { name: 'broker.example.com' }, window: { from: 'restore', within: '30s' } },
    ],
  };
}

/**
 * Two scenarios of the sample lab (M19): mqtt-outage (steps, two checks, capture) and boot-loop (two steps on
 * the IoT network, no check).
 */
export function withScenarios(m: MockGateway): MockGateway {
  m.config = {
    ...m.config,
    scenarios: {
      [SCN_MQTT]: mqttOutage(),
      [SCN_BOOT]: { name: 'boot-loop', target: { network: IOT }, steps: [{ id: 'offline', at: '0s', profile: LTE_ID }, { id: 'back', at: '20s', restore: true }] },
    },
  };
  return m;
}

const stepKind = (o: object): string | undefined => Object.keys(o).find((k) => !['id', 'at', 'target', 'window', 'name'].includes(k));

/** A run of a scenario as the gateway reports it: every step and check pending until a test moves it on. */
export function runOf(scenarioId: string, over: Partial<Omit<Run, 'scenario'>> & { id: string; scenario?: Scenario }): Run {
  const sc = over.scenario ?? mqttOutage();
  const started = new Date(Date.now() - 1500).toISOString();
  const { scenario: _drop, ...rest } = over;
  const status = over.status ?? 'running';
  return {
    scenario: { id: scenarioId, name: sc.name, inline: false },
    snapshot: sc,
    revision: 42,
    target: sc.target,
    owner: { type: 'user', id: 'admin', name: 'admin' },
    status,
    created_at: started,
    ...(status === 'queued' ? {} : { started_at: started }),
    steps: sc.steps.map((st) => ({ id: st.id, status: 'pending' as const, scheduled_offset: st.at, type: stepKind(st) as RunStep['type'] })),
    checks: (sc.checks ?? []).map((c, index) => ({ index, name: `${stepKind(c)} ${index + 1}`, type: stepKind(c) as never, status: 'pending' as const })),
    ...rest,
  };
}

/** The artifacts a finished run has (report.json, report.xml, events) and, with `capture`, its capture. */
export function artifactsOf(runId: string, capture?: { id: string; size: number }): Artifact[] {
  return [
    ...(capture ? [{ kind: 'capture' as const, url: `/api/v1/captures/${capture.id}/download`, capture: capture.id, size_bytes: capture.size }] : []),
    { kind: 'report_json', url: `/api/v1/runs/${runId}/report.json` },
    { kind: 'report_xml', url: `/api/v1/runs/${runId}/report.xml` },
    { kind: 'events', url: `/api/v1/runs/${runId}/events` },
  ];
}

export const HUB = '4e2f9d1c-8b3a-4f6e-a1d7-2c9b8e7f6a54';
export const ADMIN_HUB = '7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d';
export const LINK = 'c3d4e5f6-a7b8-4c9d-8e0f-1a2b3c4d5e6f';
export const CLIENT_RA = '9a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
export const BGP = 'b9000000-0000-4000-8000-000000000001';

/**
 * The networks of the sample lab as the testbed has them (plan §4.2): IoT and Test, the test hub lab-hub
 * with the client rA (online) and the network behind it, the management hub admin, the link site-b with
 * a BGP session; an access matrix entry, DHCP leases of IoT, routes, and the kernel state of the Linux view.
 */
export function withNetworks(m: MockGateway, now = Date.now()): MockGateway {
  const lan = (id: string) => m.networks.find((n) => n.id === id)!.config;
  m.config = {
    ...m.config,
    // the management network has an interface of its own, which no test network may take
    management: { interface: { name: 'eth5' } },
    networks: {
      [IOT]: lan(IOT),
      [TEST]: lan(TEST),
      [HUB]: {
        type: 'wireguard',
        kind: 'hub',
        name: 'lab-hub',
        role: 'test',
        address: '10.99.0.1/24',
        listen_port: 51820,
        clients: { [CLIENT_RA]: { name: 'rA', address: '10.99.0.2', client_networks: ['10.50.0.0/24'], keepalive: '1s', key: { mode: 'generated', preshared_key: true } } },
      },
      [ADMIN_HUB]: { type: 'wireguard', kind: 'hub', name: 'admin', role: 'management', address: '10.98.0.1/24', listen_port: 51822 },
      [LINK]: {
        type: 'wireguard',
        kind: 'link',
        name: 'site-b',
        address: '10.255.0.0/31',
        listen_port: 51821,
        routes: ['10.60.0.0/24'],
        peer: { address: '10.255.0.1', endpoint: '203.0.113.40:51821', key: { mode: 'generated' } },
      },
    },
    access_matrix: { entries: [{ from: { network: 'IoT' }, to: { network: 'lab-hub' }, policy: 'allow' }] },
    routing: { asn: 65001, protocols: { [BGP]: { name: 'site-b-bgp', type: 'bgp', link: LINK, bgp: { neighbor_asn: 65002 }, announce: [{ network: IOT }] } } },
  };
  m.networks = [
    {
      ...m.networks.find((n) => n.id === IOT)!,
      status: {
        state: 'ok',
        interface: 'br-iot',
        ports: [{ name: 'eth1', present: true, link_up: true }],
        dhcp: { enabled: true, leases_active: 2, pool_free: 125 },
      },
    },
    m.networks.find((n) => n.id === TEST)!,
    { id: HUB, config: m.config.networks![HUB]!, status: { state: 'ok', interface: 'wg-lab-hub', public_key: 'qU1BFDFDgsH5I7uGhzuhQjkMSw6bP8nXN6CN4AKxEF8=' } },
    { id: ADMIN_HUB, config: m.config.networks![ADMIN_HUB]!, status: { state: 'ok', interface: 'wg-admin' } },
    {
      id: LINK,
      config: m.config.networks![LINK]!,
      status: {
        state: 'ok',
        interface: 'wg-site-b',
        link_peer: { online: true, last_handshake: new Date(now - 20_000).toISOString(), endpoint: '203.0.113.40:51821', rx_bytes: 52_000, tx_bytes: 48_000, learned_routes: ['10.70.0.0/24'] },
      },
    },
  ];
  m.clientStatus = {
    [CLIENT_RA]: { online: true, last_handshake: new Date(now - 12_000).toISOString(), endpoint: '198.51.100.7:40312', rx_bytes: 1_800_000, tx_bytes: 240_000 },
  };
  m.leases = {
    [IOT]: [
      { ip: '10.10.0.42', mac: '02:00:00:00:00:2a', hostname: 'esp32-42', network: IOT, device: 'a1b2c3d4-0000-4000-8000-000000000042', expires_at: new Date(now + 58 * 60_000).toISOString(), state: 'active' },
      { ip: '10.10.0.133', mac: '3a:f1:9c:22:07:b4', network: IOT, expires_at: new Date(now + 5 * 60_000).toISOString(), state: 'active' },
    ],
  };
  m.routingStatus = {
    bird: { running: true, version: '2.15.1', router_id: '10.10.0.1', last_reconfigure: new Date(now - 300_000).toISOString() },
    protocols: [
      {
        id: BGP,
        name: 'site-b-bgp',
        type: 'bgp',
        state: 'up',
        info: 'Established',
        since: new Date(now - 240_000).toISOString(),
        routes: { imported: 1, filtered: 1, exported: 1 },
        announced: ['10.10.0.0/24'],
        received: ['10.70.0.0/24', '0.0.0.0/0'],
      },
    ],
  };
  m.routing = m.config.routing!;
  m.routes = [
    { destination: '10.10.0.0/24', table: 100, origin: 'connected', network: IOT },
    { destination: '10.50.0.0/24', table: 100, origin: 'client', network: HUB },
    { destination: '10.60.0.0/24', table: 100, origin: 'static', network: LINK },
    { destination: '10.70.0.0/24', gateway: '10.255.0.1', table: 100, origin: 'learned', network: LINK, protocol: { id: BGP, name: 'site-b-bgp' } },
  ];
  m.linux = {
    ...m.linux,
    wireguard: 'wireguard wg-lab-hub up public key qU1BFDFDgsH5I7uGhzuhQjkMSw6bP8nXN6CN4AKxEF8=\n  address 10.99.0.1/24 mtu 1420 port 51820\n  peer FHQNDwQocDIBvHWRCNqB4itfFryYORwJaqSuvgYzoUo= allowed 10.50.0.0/24,10.99.0.2/32 preshared handshake 2026-10-13T12:00:00Z rx 1800000 tx 240000\n',
  };
  return m;
}

export function manyDevices(n: number): DeviceView[] {
  return Array.from({ length: n }, (_, i) => {
    const hex = i.toString(16).padStart(4, '0');
    const mac = `02:00:00:00:${hex.slice(0, 2)}:${hex.slice(2)}`;
    const discovered = i % 10 === 9;
    return device({
      id: `00000000-0000-4000-8000-00000000${hex}`,
      name: discovered ? `dev-${mac.replace(/:/g, '-')}` : `sensor-${String(i).padStart(3, '0')}`,
      origin: discovered ? 'discovered' : 'configured',
      network: i % 2 ? TEST : IOT,
      observed: {
        online: i % 3 !== 0,
        macs: [mac],
        addresses: [`10.${i % 2 ? 20 : 10}.${Math.floor(i / 250)}.${(i % 250) + 2}`],
        upload_bps: i * 10,
        download_bps: i * 20,
      },
      effective: i % 7 === 0 ? [{ family: 'impairment', layer: 'overlay', id: `f${hex}0000-0000-4000-8000-000000000000`, summary: '↓ 64 kbit/s' }] : [],
    });
  });
}

const interfaces: HostInterface[] = [
  { name: 'eth0', mac: '52:54:00:00:00:01', driver: 'virtio_net', bus: 'pci', link_up: true, addresses: ['192.168.1.57/24'], os_managed: true },
  { name: 'eth1', mac: '52:54:00:00:00:02', driver: 'virtio_net', bus: 'pci', link_up: true, addresses: ['192.168.56.10/24'], os_managed: true },
  { name: 'eth2', mac: '52:54:00:00:00:03', driver: 'igb', bus: 'pci', link_up: true, os_managed: false },
  { name: 'eth3', mac: '52:54:00:00:00:04', driver: 'igb', bus: 'pci', link_up: false, os_managed: true },
];

const preflightWarn: PreflightReport = {
  status: 'warn',
  checks: [
    { id: 'kernel.version', status: 'ok', message: 'kernel 6.8 is supported' },
    { id: 'module.sch_netem', status: 'warn', message: 'sch_netem is not loaded yet', fix: 'echo sch_netem | sudo tee /etc/modules-load.d/chaos-gateway.conf' },
    // the OS-configuration check of every interface but the uplink and the management interface (P3-M12-07)
    {
      id: 'interface.eth0.os_config',
      interface: 'eth0',
      status: 'warn',
      message: 'eth0 is configured by netplan (/etc/netplan/50-cloud-init.yaml, "eth0" under "ethernets"); a test interface must not be',
      fix: 'delete the entry "eth0:" under "ethernets" in /etc/netplan/50-cloud-init.yaml, then run "sudo netplan apply"',
    },
    { id: 'interface.eth2.os_config', interface: 'eth2', status: 'ok', message: 'eth2 carries no network configuration of the operating system' },
    {
      id: 'interface.eth3.os_config',
      interface: 'eth3',
      status: 'warn',
      message: 'eth3 is configured by netplan (/etc/netplan/60-lab.yaml, "lab" under "ethernets") and by NetworkManager (connection "Wired connection 2", /etc/NetworkManager/system-connections/Wired connection 2.nmconnection); a test interface must not be',
      fix: 'delete the entry "lab:" under "ethernets" in /etc/netplan/60-lab.yaml, then run "sudo netplan apply"; delete the NetworkManager connection "Wired connection 2" (sudo nmcli connection delete "Wired connection 2")',
    },
  ],
};

export interface Recorded {
  method: string;
  path: string;
  /** The query parameters. */
  query: Record<string, string>;
  headers: Record<string, string>;
  body: unknown;
}

/** Whether an audit entry matches the filters of GET /audit (#180): an action or a family, the actor by id or name, its type, the channel, the object, the revision, the time. */
function auditMatches(e: AuditEntry, q: URLSearchParams): boolean {
  const action = q.get('action');
  if (action && e.action !== action && (action.includes('.') || !e.action.startsWith(action + '.'))) return false;
  const actor = q.get('actor');
  if (actor && e.actor.id !== actor && e.actor.name !== actor) return false;
  if (q.get('actor_type') && e.actor.type !== q.get('actor_type')) return false;
  if (q.get('via') && e.via !== q.get('via')) return false;
  if (q.get('object_kind') && e.object?.kind !== q.get('object_kind')) return false;
  if (q.get('object_id') && e.object?.id !== q.get('object_id')) return false;
  if (q.get('revision') && String(e.revision ?? '') !== q.get('revision')) return false;
  if (q.get('since') && new Date(e.time) < new Date(q.get('since')!)) return false;
  if (q.get('until') && new Date(e.time) >= new Date(q.get('until')!)) return false;
  return true;
}

export class MockGateway {
  setupToken = 'setup-token-1234';
  password = 'correct horse battery staple';
  setup: SetupStatus = { completed: true };
  loggedIn = true;
  /** The scope of the session (the admin's is `full`). */
  sessionScope: Session['scope'] = 'full';
  /** Seconds for which POST /auth/login answers 429 rate_limited with Retry-After (the lockout after failed logins). */
  loginLockedFor = 0;
  unreachable = false;
  state: GatewayState = {
    generation: 42,
    active_revision: 42,
    safe_mode: false,
    last_apply: { revision: 42, generation: 42, at: new Date().toISOString(), result: 'ok', duration_ms: 87 },
    overlays_active: 2,
  };
  health: Health = { status: 'healthy', components: [{ name: 'executor', status: 'healthy' }] };
  info: SystemInfo = { hostname: 'gw-lab-01', os: 'Ubuntu 24.04', kernel: '6.8.0-142-generic', arch: 'amd64', version: 'test' };
  devices: DeviceView[] = [];
  networks: NetworkView[] = [];
  groups: GroupView[] = [];
  profiles: ProfileView[] = [{ id: 'b0000000-0000-5000-8000-0000000000e1', builtin: true, available: true, config: { name: 'lte', parts: { impairment: { latency: '50ms' } } } }];
  overlays: Overlay[] = [];
  faults: FaultView[] = [];
  audit: AuditEntry[] = [];
  /** The runs, oldest first (GET /runs lists them newest first, without their timelines). */
  runs: Run[] = [];
  /** The final reports by run (GET /runs/{id}/report.json). */
  reports: Record<string, Partial<RunReport>> = {};
  /** The next POST that starts a run is refused with 422 and these errors. */
  rejectRun?: ValidationError[];
  /** The captures, oldest first (GET /captures lists them newest first). */
  captures: Capture[] = [];
  /** The next POST /captures is refused with 422 and these errors, or, without errors, with this problem. */
  rejectCapture?: { errors?: ValidationError[]; code?: string; detail?: string; status?: number };
  /** What GET /captures/storage says besides the sum of the sizes of the captures (the quota, the volume). */
  captureStorage: Partial<CaptureStorage> = {};
  private nextCapture = 1;
  /**
   * What POST /diagnostics answers for a request: a result, or a refusal of the gateway (`refuse`: a status, a code, a
   * detail and, for a 422, the fields). Without it every diagnostic succeeds. `diagnosticDelay` holds the answer back, in ms.
   */
  diagnose?: (req: DiagnosticRequest) => DiagnosticResult | { refuse: { status: number; code: string; detail: string; errors?: ValidationError[] } };
  diagnosticDelay = 0;
  /** The probes (GET /probes; the feature `probes` of the capabilities makes the operations available). */
  probes: ProbeView[] = [];
  /**
   * What POST /probes/{id}/calibrate answers for a request: a result, or a refusal of the gateway. Without it the
   * measurement is within the tolerances. `calibrationDelay` holds the answer back, in ms.
   */
  calibrate?: (probe: ProbeView, req: CalibrationRequest) => CalibrationResult | { refuse: { status: number; code: string; detail: string; errors?: ValidationError[] } };
  calibrationDelay = 0;
  /** The exchanges the interception proxy saw, oldest first (GET /intercept/flows lists them newest first). */
  interceptFlows: InterceptFlow[] = [];
  /** The API tokens, as the gateway keeps them: never with their value (issue #169). GET /auth/tokens lists them oldest first. */
  tokens: ApiToken[] = [];
  private nextToken = 1;
  /** The value of the token the last POST /auth/tokens made: the only place the mock keeps one, for a test to look for it. */
  lastTokenValue?: string;
  /** The next POST /auth/tokens is refused with 422 and these errors, or, without errors, with this problem. */
  rejectToken?: { errors?: ValidationError[]; status?: number; code?: string; detail?: string };
  /** The next DELETE /auth/tokens/{id} is refused with this problem. */
  rejectTokenDelete?: { status: number; code?: string; detail?: string };
  /** GET /system/certificate: the gateway's own self-signed certificate. */
  certificate: CertificateInfo = {
    subject: 'CN=gw-lab-01',
    issuer: 'CN=gw-lab-01',
    self_signed: true,
    source: 'own',
    fingerprint_sha256: '3f'.repeat(32),
    dns_names: ['gw-lab-01'],
    chain_length: 1,
  };
  /** The next POST /tls/ca/regenerate is refused with this status; the number of replacements so far. */
  rejectRegenerate?: { status: number; code: string; detail: string };
  regenerated = 0;
  /** What the gateway can do (GET /capabilities). */
  capabilities: Capabilities = {
    version: 'test',
    features: ['runs', 'checks', 'captures', 'tls.intercept', 'diagnostics', 'time.faults', 'ntp.server'],
    overlay_kinds: ['fault', 'profile', 'rule', 'dns', 'tls', 'dhcp', 'time', 'wireguard'],
    fault_families: ['impairment', 'mtu', 'dns', 'tls', 'dhcp', 'time', 'tunnel'],
    step_types: ['profile', 'fault', 'rule', 'dns', 'tls', 'dhcp', 'time', 'wireguard', 'capture', 'wait', 'remove', 'restore'],
    check_types: ['reconnected', 'no_connection', 'traffic_seen', 'traffic_not_seen', 'dns_query_seen', 'ntp_queried', 'tls_rejected', 'tls_accepted'],
    diagnostic_types: ['ping', 'tcp', 'udp', 'dns', 'http', 'tls', 'path'],
  };
  private nextRun = 1;
  uplink: UplinkView = {
    config: { interface: { name: 'eth0' } },
    status: { interface: 'eth0', address: '192.168.1.57/24', gateway: '192.168.1.1', link_up: true, rx_bytes: 1_000_000, tx_bytes: 200_000 },
  };
  /** Bytes the uplink counters grow by per reading. */
  uplinkStep = { rx: 750_000, tx: 125_000 };
  /**
   * The gateway's history of the uplink's rates (`GET /uplink/traffic`), oldest first. Like the API's
   * sampler, a request adds a reading when 5 s passed since the last one (the first only starts the
   * history); a test may seed it.
   */
  uplinkTraffic: UplinkTrafficSample[] = [];
  private uplinkReadAt?: number;
  requests: Recorded[] = [];
  /**
   * How far the gateway's clock is ahead of the browser's (negative: behind). The answers carry the
   * gateway's time in their Date header, and its deadlines are on its clock.
   */
  clockSkewMs = 0;
  /** GET paths (without /api/v1) the gateway answers with this error status instead of the data. */
  failing: Record<string, number> = {};
  /**
   * GET paths (without /api/v1) the gateway answers only after the promise settles (a slow read: the loading states);
   * another method is held by the key `${method} ${path}` (a slow POST /auth/tokens is `POST /auth/tokens`).
   */
  holding: Record<string, Promise<void>> = {};
  /** The next POST /revisions is refused with 409 revision_conflict (someone else applied one). */
  conflictOnce = false;
  private nextRevision = 43;
  /** The configuration of the active revision (rules, faults, groups, …). */
  config: Configuration = { schema_version: 1, uplink: { interface: { name: 'eth0' } }, management: { interface: { name: 'eth1' } } };
  /** Who made the active revision. */
  activeBy: Actor = { type: 'user', id: 'admin', name: 'admin' };
  /** The revisions applied since the mock started (GET /revisions lists them, newest first). */
  applied: Revision[] = [];
  /** The domain diff of a revision against an earlier one (GET /revisions/{id}/diff), by revision. */
  diffs = new Map<number, DomainChange[]>();
  /** Counters, state and what overrides a configured rule or fault, by id. */
  ruleViews: Record<string, Partial<AccessRuleView>> = {};
  faultViews: Record<string, Partial<FaultView>> = {};
  systemRuleCounters = { packets: 4812, bytes: 38_000_000, epoch: 1, last_match: new Date().toISOString() };
  /** The next POST /revisions is refused with 422 and these errors (or those made from its merge patch); 409 name_taken when one is a duplicate_name, as the gateway does. */
  rejectRevision?: ValidationError[] | ((patch: unknown) => ValidationError[]);
  /** POST /revisions answers only after this settles (a candidate that takes its time). */
  revisionGate?: Promise<void>;
  /** POST /revisions/{id}/apply answers only after this settles (an apply that takes its time). */
  applyGate?: Promise<void>;
  /** The next apply fails at this step (`apply` or `verify`). */
  failApply?: 'apply' | 'verify';
  /** The next POST /overlays is refused with 422 and these errors. */
  rejectOverlay?: ValidationError[];
  /** The address a `force_new_ip` without one is given (the gateway takes the last free address of the pools). */
  forcedAddress = '10.10.0.254';
  /** What GET /port-forwards adds to a forward of the configuration (its counter, a status), by id. */
  forwardViews: Record<string, Partial<PortForwardView>> = {};
  /** The answer of GET /explain. */
  explanation?: Explanation;
  /** The answer of GET /explain by the query, instead of `explanation` (undefined: no such device). */
  explainWith?: (query: Record<string, string>) => Explanation | undefined;
  /** The connections GET /flows lists (the filters device and network select from them). */
  flows: Flow[] = [];
  /** What the NTP server did with a device's queries (GET /devices/{id}/ntp), by device id; a device without an entry has seen none (M34). */
  ntp: Record<string, Partial<DeviceNtp>> = {};
  /** The query log of the DNS proxy, oldest first (GET /dns/queries lists it newest first; the filters device, name and since select). */
  dnsQueries: DnsQueryLogEntry[] = [];
  /** DHCP leases by network id (GET /networks/{id}/leases). */
  leases: Record<string, DhcpLease[]> = {};
  /** The status of WireGuard clients by client id; a client without one is offline, never seen. */
  clientStatus: Record<string, WireGuardPeerStatus> = {};
  /** The next client export answers only after this settles (a slow export). */
  exportGate?: Promise<void>;
  /** Clients whose private key the gateway does not hold (any more): their export has a placeholder. */
  keyGone = new Set<string>();
  /** GET /system/interfaces: the host's interfaces with their assignment. */
  hostInterfaces: HostInterface[] = [
    { name: 'eth0', mac: '52:54:00:00:00:01', driver: 'virtio_net', bus: 'pci', link_up: true, addresses: ['192.168.1.57/24'], os_managed: true, assigned: { role: 'uplink' } },
    { name: 'eth1', mac: '52:54:00:00:00:02', driver: 'igb', bus: 'pci', link_up: true, os_managed: false, assigned: { role: 'network', network: IOT } },
    { name: 'eth2', mac: '52:54:00:00:00:03', driver: 'igb', bus: 'pci', link_up: true, os_managed: false, assigned: { role: 'network', network: TEST } },
    { name: 'eth3', mac: '52:54:00:00:00:04', driver: 'igb', bus: 'pci', link_up: true, os_managed: false },
    { name: 'eth4', mac: '52:54:00:00:00:05', driver: 'r8152', bus: 'usb', link_up: false, os_managed: false },
    { name: 'eth5', mac: '52:54:00:00:00:06', driver: 'igb', bus: 'pci', link_up: true, addresses: ['192.168.56.10/24'], os_managed: true, assigned: { role: 'management' } },
  ];
  /** GET /routing, /routing/status and /routing/routes. */
  routing: Routing = {};
  routingStatus: RoutingStatus = { bird: { running: false }, protocols: [] };
  routes: RouteEntry[] = [];
  /** GET /state/linux. */
  linux: LinuxState = {
    revision: 42,
    generation: 42,
    read_at: new Date().toISOString(),
    nftables: 'table inet chaosgw {\n  chain forward {\n    type filter hook forward priority 0; policy drop;\n    ct state { established, related } accept\n    iifname "br-iot" oifname "eth0" counter packets 12 bytes 840 accept\n    iifname "br-test" oifname "eth0" counter packets 3 bytes 180 accept\n  }\n}\n',
    tc: 'br-iot: qdisc 1: parent root htb default=0x1\nbr-iot:   sent 840 bytes 12 pkt (dropped 0, overlimits 0, requeues 0) backlog 0b 0p\n',
    routes: 'bridge br-iot up\n  address 10.10.0.1/24\n  port eth1\nbridge br-test up\n  address 10.20.0.1/24\n  port eth2\nroute table 100 10.10.0.0/24 dev br-iot\nroute table 100 10.20.0.0/24 dev br-test\n',
    wireguard: '',
  };
  /** GET /state/linux/{kind}/{id} by `kind/id`; an object without an entry holds nothing in the kernel. */
  linuxObjects: Record<string, Pick<LinuxObjectState, 'keys' | 'nftables' | 'tc'>> = {};
  /** How long a lockout-relevant apply waits for confirmation. */
  confirmWindowMs = 60_000;
  /**
   * The revision that waits for confirmation with its configuration: like the gateway's store, the active revision
   * (and with it every resource view) stays the one before until it is confirmed.
   */
  private pending?: { config: Configuration; revision: number };
  /** The Linux part of every preview. */
  previewLinux: Preview['linux'] = { nftables: '+ rule inet chaosgw access_rules ip saddr @net_iot udp dport 53 counter drop' };

  static sample(): MockGateway {
    const m = new MockGateway();
    Object.assign(m, sampleLab());
    // the configured faults are the active revision's; /faults adds their state and counters
    m.config = { ...m.config, faults: Object.fromEntries(m.faults.map((f) => [f.id, f.config])) };
    m.faultViews = Object.fromEntries(m.faults.map((f) => [f.id, { state: f.state, counters: f.counters }]));
    m.faults = [];
    m.tokens = sampleTokens();
    m.audit = [
      { id: '1', time: new Date(Date.now() - 60_000).toISOString(), actor: { type: 'user', id: 'admin', name: 'admin' }, via: 'ui', action: 'revision.apply', revision: 42 },
    ];
    return m;
  }

  /** A gateway at first start: the setup is open. */
  static firstStart(): MockGateway {
    const m = new MockGateway();
    m.loggedIn = false;
    m.setup = { completed: false, interfaces, preflight: preflightWarn, suggested_uplink: { name: 'eth0', mac: '52:54:00:00:00:01' } };
    m.state = { generation: 0, active_revision: 0, safe_mode: false };
    m.uplink = { config: { interface: { name: 'eth0' } }, status: {} };
    return m;
  }

  /** GET /captures/storage: the sizes of the captures against a quota of 5 GiB, a volume with 60 % free space, as the test sets it. */
  storageOfCaptures(): CaptureStorage {
    const GiB = 1024 ** 3;
    return {
      quota_bytes: 5 * GiB,
      used_bytes: this.captures.reduce((n, c) => n + (c.size_bytes ?? 0), 0),
      volume_total_bytes: 100 * GiB,
      volume_free_bytes: 60 * GiB,
      free_percent: 60,
      min_free_percent: 10,
      disk_low: false,
      running: this.captures.filter((c) => c.status === 'running').length,
      max_running: 8,
      ...this.captureStorage,
    };
  }

  session(): Session {
    return { kind: 'session', scope: this.sessionScope, user: 'admin', csrf_token: 'csrf-1', expires_at: new Date(Date.now() + 3_600_000).toISOString() };
  }

  async install(page: Page): Promise<void> {
    this.moveCustomProfiles();
    await page.addInitScript(() => {
      type Listener = (e: { data: string }) => void;
      class FakeEventSource {
        url: string;
        listeners: Record<string, Listener[]> = {};
        onopen: ((e: unknown) => void) | null = null;
        onerror: ((e: unknown) => void) | null = null;
        closed = false;
        constructor(url: string) {
          this.url = url;
          w.__sse.instances.push(this);
          setTimeout(() => this.onopen?.({}), 20);
        }
        addEventListener(type: string, fn: Listener) {
          (this.listeners[type] ??= []).push(fn);
        }
        close() {
          this.closed = true;
        }
      }
      const w = window as unknown as {
        __sse: { instances: FakeEventSource[]; emit: (type: string, ev: unknown) => void; fail: () => void; reopen: () => void };
        EventSource: unknown;
      };
      w.__sse = {
        instances: [],
        emit(type, ev) {
          for (const es of this.instances) if (!es.closed) for (const fn of es.listeners[type] ?? []) fn({ data: JSON.stringify(ev) });
        },
        fail() {
          for (const es of this.instances) if (!es.closed) es.onerror?.({});
        },
        reopen() {
          for (const es of this.instances) if (!es.closed) es.onopen?.({});
        },
      };
      w.EventSource = FakeEventSource;
    });
    await page.route('**/api/v1/**', (route, request) => this.handle(route, request));
  }

  /** Sends an event over the (fake) event stream of every open page. */
  async emit(page: Page, ev: Omit<GatewayEvent, 'id' | 'time'> & Partial<Pick<GatewayEvent, 'id' | 'time'>>): Promise<void> {
    const full = { id: `boot-${Math.random().toString(36).slice(2)}`, time: new Date().toISOString(), ...ev };
    await page.evaluate(([t, e]) => (window as unknown as { __sse: { emit: (a: string, b: unknown) => void } }).__sse.emit(t, e), [
      full.type,
      full,
    ] as const);
  }

  requestsTo(method: string, path: string): Recorded[] {
    return this.requests.filter((r) => r.method === method && r.path === path);
  }

  private page<T>(items: T[], url: URL) {
    const limit = Number(url.searchParams.get('limit') ?? 100);
    const start = Number(url.searchParams.get('cursor') ?? 0);
    const slice = items.slice(start, start + limit);
    return start + limit < items.length ? { items: slice, next_cursor: String(start + limit) } : { items: slice };
  }

  private async handle(route: Route, request: Request): Promise<void> {
    if (this.unreachable) return route.abort('connectionrefused');
    const url = new URL(request.url());
    const path = url.pathname.replace(/^\/api\/v1/, '');
    const method = request.method();
    let body: unknown;
    try {
      body = request.postDataJSON();
    } catch {
      body = request.postData();
    }
    this.requests.push({ method, path, query: Object.fromEntries(url.searchParams), headers: request.headers(), body });
    const headers: Record<string, string> = this.clockSkewMs ? { Date: new Date(this.now()).toUTCString() } : {};
    const json = (status: number, data: unknown) =>
      route.fulfill({ status, headers, contentType: status >= 400 ? 'application/problem+json' : 'application/json', body: JSON.stringify(data) });
    const problem = (status: number, code: string, detail: string) => json(status, { type: 'about:blank', title: code, status, code, detail });
    const failure = method === 'GET' ? this.failing[path] : undefined;
    if (failure) return problem(failure, 'internal', `the gateway failed to read ${path}`);
    const hold = method === 'GET' ? this.holding[path] : this.holding[`${method} ${path}`];
    if (hold) await hold;

    if (path === '/setup' && method === 'GET') return json(200, this.setup);
    if (path === '/setup' && method === 'POST') {
      if (this.setup.completed) return problem(409, 'setup_completed', 'the setup is completed');
      if (request.headers()['x-setup-token'] !== this.setupToken) return problem(401, 'unauthorized', 'a valid setup token is required');
      this.setup = { completed: true };
      this.password = (body as { admin_password: string }).admin_password;
      const deadline = new Date(this.now() + 60_000).toISOString();
      this.state = { ...this.state, active_revision: 1, generation: 1, pending_confirm: { revision: 1, deadline } };
      const res: ApplyResult = { revision: 1, status: 'pending_confirm', generation: 1, confirm_deadline: deadline, duration_ms: 312 };
      return json(200, res);
    }
    if (path === '/system/health') return json(200, this.health);
    if (!this.setup.completed) return problem(503, 'unavailable', 'the first-start setup is not finished');
    if (path === '/auth/login') {
      if (this.loginLockedFor > 0) {
        const s = this.loginLockedFor;
        const p = { type: 'about:blank', title: 'rate_limited', status: 429, code: 'rate_limited', detail: `too many failed logins; try again in ${s} seconds` };
        return route.fulfill({ status: 429, headers: { ...headers, 'Retry-After': String(s) }, contentType: 'application/problem+json', body: JSON.stringify(p) });
      }
      if ((body as { password?: string }).password !== this.password) return problem(401, 'unauthorized', 'wrong user name or password');
      this.loggedIn = true;
      return json(200, this.session());
    }
    if (!this.loggedIn) return problem(401, 'unauthorized', 'log in or send an API token');
    if (path === '/auth/session') return json(200, this.session());
    if (path === '/auth/logout') {
      this.loggedIn = false;
      return route.fulfill({ status: 204 });
    }
    if (method !== 'GET' && request.headers()['x-csrf-token'] !== 'csrf-1') return problem(403, 'csrf_failed', 'CSRF');

    if (path === '/auth/tokens' || path.startsWith('/auth/tokens/')) {
      // like the gateway: every token operation needs the scope full, and no answer but the create's holds a value
      if (this.sessionScope !== 'full') return problem(403, 'forbidden', 'this operation needs the scope "full"');
      if (path === '/auth/tokens' && method === 'GET') {
        const byAge = [...this.tokens].sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
        return json(200, this.page(byAge, url));
      }
      if (path === '/auth/tokens' && method === 'POST') {
        if (this.rejectToken) {
          const r = this.rejectToken;
          this.rejectToken = undefined;
          if (r.errors) return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the request body is not valid', errors: r.errors });
          return problem(r.status ?? 500, r.code ?? 'internal', r.detail ?? 'the gateway could not store the token');
        }
        const errors = tokenRequestErrors(body);
        if (errors.length) return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the request body is not valid', errors });
        const req = body as ApiTokenCreate;
        const n = this.nextToken++;
        const now = this.now();
        const token: ApiToken = {
          id: `70000000-0000-4000-8000-${String(n).padStart(12, '0')}`,
          name: req.name,
          scope: req.scope,
          created_at: new Date(now).toISOString(),
          ...(req.expires_in ? { expires_at: new Date(now + goDurationMs(req.expires_in)!).toISOString() } : {}),
        };
        this.tokens.push(token);
        this.lastTokenValue = `cgw_mock${String(n).padStart(4, '0')}${'k'.repeat(28)}`;
        return json(201, { ...token, token: this.lastTokenValue });
      }
      const one = /^\/auth\/tokens\/([^/]+)$/.exec(path);
      if (one && method === 'DELETE') {
        if (this.rejectTokenDelete) {
          const r = this.rejectTokenDelete;
          this.rejectTokenDelete = undefined;
          return problem(r.status, r.code ?? 'internal', r.detail ?? 'the gateway could not revoke the token');
        }
        if (!this.tokens.some((t) => t.id === one[1])) return problem(404, 'not_found', 'no such token');
        this.tokens = this.tokens.filter((t) => t.id !== one[1]);
        return route.fulfill({ status: 204, headers });
      }
    }
    if (path === '/system/certificate' && method === 'GET') return json(200, this.certificate);

    if (path === '/state') return json(200, this.state);
    if (path === '/system/info') return json(200, this.info);
    if (path === '/uplink') {
      const st = this.uplink.status;
      if (st.rx_bytes !== undefined && st.tx_bytes !== undefined) {
        this.uplink = { ...this.uplink, status: { ...st, rx_bytes: st.rx_bytes + this.uplinkStep.rx, tx_bytes: st.tx_bytes + this.uplinkStep.tx } };
      }
      return json(200, this.uplink);
    }
    if (path === '/uplink/traffic') {
      const st = this.uplink.status;
      const counters = st.rx_bytes !== undefined && st.tx_bytes !== undefined;
      const now = this.now();
      const readAt = this.uplinkReadAt ?? (this.uplinkTraffic.length ? Date.parse(this.uplinkTraffic.at(-1)!.time) : undefined);
      if (counters && readAt === undefined) this.uplinkReadAt = now;
      else if (counters && readAt !== undefined && now - readAt >= 4_500) {
        const dt = (now - readAt) / 1000;
        this.uplinkTraffic.push({ time: new Date(now).toISOString(), down_bps: (this.uplinkStep.rx * 8) / dt, up_bps: (this.uplinkStep.tx * 8) / dt });
        this.uplinkReadAt = now;
      }
      const since = url.searchParams.get('since');
      const samples = since ? this.uplinkTraffic.filter((s) => Date.parse(s.time) > Date.parse(since)) : this.uplinkTraffic;
      return json(200, { interval_seconds: 5, period_seconds: 600, interface: st.interface, counters, samples });
    }
    if (path === '/devices') return json(200, this.page(this.devices.map((d) => this.withDns(d)), url));
    const ntp = /^\/devices\/([^/]+)\/ntp$/.exec(path);
    if (ntp) {
      const d = this.devices.find((x) => x.id === ntp[1] || x.name === decodeURIComponent(ntp[1]!));
      if (!d) return problem(404, 'not_found', 'no such device');
      const none: DeviceNtp = { device: d.id, queries: 0, silenced: 0, dropped: 0, nts_ke: 0, answers: [], recent: [] };
      return json(200, { ...none, ...this.ntp[d.id] });
    }
    const dev = /^\/devices\/([^/]+)$/.exec(path);
    if (dev) {
      const d = this.devices.find((x) => x.id === dev[1] || x.name === decodeURIComponent(dev[1]!));
      return d ? json(200, this.withDns(d)) : problem(404, 'not_found', 'no such device');
    }
    if (path === '/networks') return json(200, this.page(this.networkViews(), url));
    const net = /^\/networks\/([^/]+)$/.exec(path);
    if (net) {
      const n = this.networkViews().find((x) => x.id === net[1]);
      return n ? json(200, n) : problem(404, 'not_found', 'no such network');
    }
    const leases = /^\/networks\/([^/]+)\/leases$/.exec(path);
    if (leases) return json(200, this.page(this.leases[leases[1]!] ?? [], url));
    const clients = /^\/networks\/([^/]+)\/clients$/.exec(path);
    if (clients) return json(200, this.page(this.clientViews(clients[1]!), url));
    const exp = /^\/networks\/([^/]+)\/clients\/([^/]+)\/export$/.exec(path);
    if (exp) {
      const c = this.clientViews(exp[1]!).find((x) => x.id === exp[2] || x.config.name === exp[2]);
      if (!c) return problem(404, 'not_found', 'no such client');
      const conf = this.confOf(exp[1]!, c);
      if (c.config.key?.export_once) this.keyGone.add(c.id);
      const gate = this.exportGate;
      this.exportGate = undefined;
      if (gate) await gate;
      return route.fulfill({ status: 200, headers: { ...headers, 'Content-Disposition': `attachment; filename="${c.config.name}.conf"` }, contentType: 'text/plain; charset=utf-8', body: conf });
    }
    const netExp = /^\/networks\/([^/]+)\/export$/.exec(path);
    if (netExp) {
      // a link: the remote side's wg-quick configuration, or the BIRD snippet of the protocol on it
      const n = this.config.networks?.[netExp[1]!] as WireGuardNetwork | undefined;
      if (n?.type !== 'wireguard' || n.kind !== 'link') return problem(422, 'validation_failed', 'only a link exports conf or bird here');
      const format = url.searchParams.get('format') ?? 'conf';
      const key = (seed: string) => btoa(seed.padEnd(32, '#').slice(0, 32));
      let body: string;
      if (format === 'bird') {
        const p = Object.values(this.config.routing?.protocols ?? {}).find((x) => x.link === netExp[1] || x.link === n.name);
        if (!p) return problem(422, 'validation_failed', 'no routing protocol runs on the link');
        body = `protocol bgp ${p.name} {\n  local as 65002;\n  neighbor ${n.address.split('/')[0]} as ${this.config.routing?.asn ?? 65001};\n  connect retry time 5;\n  error wait time 1, 30;\n}\n`;
      } else {
        body = ['[Interface]', `PrivateKey = ${key(`remote ${netExp[1]}`)}`, `Address = ${n.peer?.address ?? ''}/31`, '', '[Peer]', `PublicKey = ${key(`link ${netExp[1]}`)}`, `AllowedIPs = ${n.address}`, `Endpoint = 192.168.1.57:${n.listen_port}`, ''].join('\n');
      }
      return route.fulfill({ status: 200, headers: { ...headers, 'Content-Disposition': `attachment; filename="${n.name}.${format === 'bird' ? 'bird' : 'conf'}"` }, contentType: 'text/plain; charset=utf-8', body });
    }
    if (path === '/port-forwards') return json(200, this.page(this.forwardList(), url));
    const fwd = /^\/port-forwards\/([^/]+)$/.exec(path);
    if (fwd) {
      const f = this.forwardList().find((x) => x.id === fwd[1] || x.config.name === decodeURIComponent(fwd[1]!));
      return f ? json(200, f) : problem(404, 'not_found', 'no such port forward');
    }
    if (path === '/capabilities') return json(200, this.capabilities);
    if (path === '/tls/ca' && method === 'GET') {
      return route.fulfill({
        status: 200,
        headers: { ...headers, 'Content-Disposition': 'attachment; filename="chaos-gateway-test-ca.pem"' },
        contentType: 'application/x-pem-file',
        body: '-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----\n',
      });
    }
    if (path === '/tls/ca/regenerate' && method === 'POST') {
      if (this.rejectRegenerate) {
        const r = this.rejectRegenerate;
        this.rejectRegenerate = undefined;
        return problem(r.status, r.code, r.detail);
      }
      this.regenerated++;
      return route.fulfill({
        status: 200,
        headers: { ...headers, 'Content-Disposition': 'attachment; filename="chaos-gateway-test-ca.pem"' },
        contentType: 'application/x-pem-file',
        body: `-----BEGIN CERTIFICATE-----\nMIIBnew${this.regenerated}\n-----END CERTIFICATE-----\n`,
      });
    }
    if (path === '/intercept/flows' && method === 'GET') {
      const device = url.searchParams.get('device');
      const known = device ? this.devices.find((d) => d.id === device || d.name === device) : undefined;
      if (device && !known) return problem(404, 'not_found', `no such device: ${device}`);
      const host = url.searchParams.get('host');
      const since = url.searchParams.get('since');
      const faulted = url.searchParams.get('faulted');
      const hostMatches = (h: string | undefined) => {
        if (!host) return true;
        const name = (h ?? '').toLowerCase();
        return host.startsWith('*.') ? name === host.slice(2).toLowerCase() || name.endsWith(host.slice(1).toLowerCase()) : name === host.toLowerCase();
      };
      const list = [...this.interceptFlows]
        .reverse()
        .filter((f) => !known || f.device === known.id)
        .filter((f) => hostMatches(f.host))
        .filter((f) => !since || new Date(f.time) >= new Date(since))
        .filter((f) => faulted === null || (faulted === 'true') === ((f.actions ?? []).length > 0));
      return json(200, this.page(list, url));
    }
    if (path === '/diagnostics' && method === 'POST') {
      if (!this.capabilities.features.includes('diagnostics')) return problem(422, 'unsupported_feature', 'this operation is not available in this build; it arrives with milestone M24');
      const req = body as DiagnosticRequest;
      const answer = this.diagnose ? this.diagnose(req) : defaultDiagnostic(req, new Date(this.now()).toISOString());
      if (this.diagnosticDelay) await new Promise((r) => setTimeout(r, this.diagnosticDelay));
      if ('refuse' in answer) {
        const r = answer.refuse;
        if (r.errors) return json(r.status, { type: 'about:blank', title: r.code, status: r.status, code: r.code, detail: r.detail, errors: r.errors });
        return problem(r.status, r.code, r.detail);
      }
      return json(200, answer);
    }
    if (path === '/probes' && method === 'GET') {
      if (!this.capabilities.features.includes('probes')) return problem(422, 'unsupported_feature', 'this operation is not available in this build; it arrives with milestone M25');
      return json(200, this.page(this.probes, url));
    }
    const calibration = /^\/probes\/([^/]+)\/calibrate$/.exec(path);
    if (calibration && method === 'POST') {
      if (!this.capabilities.features.includes('probes')) return problem(422, 'unsupported_feature', 'this operation is not available in this build; it arrives with milestone M25');
      const probe = this.probes.find((p) => p.id === calibration[1] || p.config.name === decodeURIComponent(calibration[1]!));
      if (!probe) return problem(404, 'not_found', 'no such probe');
      const req = body as CalibrationRequest;
      const answer = this.calibrate ? this.calibrate(probe, req) : defaultCalibration(req);
      if (this.calibrationDelay) await new Promise((r) => setTimeout(r, this.calibrationDelay));
      if ('refuse' in answer) {
        const r = answer.refuse;
        if (r.errors) return json(r.status, { type: 'about:blank', title: r.code, status: r.status, code: r.code, detail: r.detail, errors: r.errors });
        return problem(r.status, r.code, r.detail);
      }
      return json(200, answer);
    }
    if (path.startsWith('/captures') && !this.capabilities.features.includes('captures')) return problem(422, 'unsupported_feature', 'this deployment cannot capture: the executor has no capture volume (--captures-dir)');
    if (path === '/captures' && method === 'GET') {
      const run = url.searchParams.get('run');
      return json(200, this.page([...this.captures].reverse().filter((c) => !run || c.run === run), url));
    }
    if (path === '/captures/storage' && method === 'GET') return json(200, this.storageOfCaptures());
    if (path === '/captures' && method === 'POST') {
      if (this.rejectCapture) {
        const r = this.rejectCapture;
        this.rejectCapture = undefined;
        if (r.errors) return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the capture request is not valid', errors: r.errors });
        return problem(r.status ?? 422, r.code ?? 'capacity_exceeded', r.detail ?? 'the volume of the captures has less than 10 % free space: delete captures, or free the disk');
      }
      const req = body as CaptureRequest;
      const id = `ca000000-0000-4000-8000-${String(this.nextCapture++).padStart(12, '0')}`;
      const capture: Capture = { ...req, id, status: 'running', started_at: new Date(this.now()).toISOString(), size_bytes: 0, packets: 0, dropped: 0 };
      this.captures.push(capture);
      return route.fulfill({ status: 201, headers: { ...headers, Location: `/api/v1/captures/${id}` }, contentType: 'application/json', body: JSON.stringify(capture) });
    }
    const capOne = /^\/captures\/([^/]+)(?:\/(stop|download))?$/.exec(path);
    if (capOne) {
      const cap = this.captures.find((c) => c.id === capOne[1]);
      if (!cap) return problem(404, 'not_found', 'no such capture (it never existed, or it was deleted)');
      if (capOne[2] === 'stop' && method === 'POST') {
        if (cap.status === 'running') {
          cap.status = 'stopped';
          cap.stop_reason = 'user';
          cap.stopped_at = new Date(this.now()).toISOString();
        }
        return json(200, cap);
      }
      if (capOne[2] === 'download' && method === 'GET') {
        const keylog = url.searchParams.get('part') === 'keylog';
        if (keylog && !cap.keylog) return problem(404, 'not_found', 'the capture has no TLS key log');
        const name = (cap.name ?? `capture-${cap.id.slice(0, 8)}`) + (keylog ? '.keylog.txt' : `.${cap.format ?? 'pcapng'}`);
        return route.fulfill({
          status: 200,
          headers: { ...headers, 'Content-Disposition': `attachment; filename="${name}"` },
          contentType: keylog ? 'text/plain' : 'application/x-pcapng',
          body: keylog ? 'CLIENT_RANDOM 00 11\n' : Buffer.from('0a0d0d0a', 'hex'),
        });
      }
      if (method === 'DELETE') {
        if (cap.status === 'running') return problem(422, 'validation_failed', 'the capture still runs: stop it first');
        this.captures = this.captures.filter((c) => c.id !== cap.id);
        return route.fulfill({ status: 204 });
      }
      if (!capOne[2] && method === 'GET') return json(200, cap);
    }
    if (path === '/scenarios' && method === 'GET') return json(200, this.page(this.scenarioList(), url));
    const scn = /^\/scenarios\/([^/]+)$/.exec(path);
    if (scn) {
      const v = this.scenarioList().find((x) => x.id === scn[1] || x.config.name === decodeURIComponent(scn[1]!));
      return v ? json(200, v) : problem(404, 'not_found', 'no such scenario');
    }
    const startRun = /^\/scenarios\/([^/]+)\/runs$/.exec(path);
    if ((startRun || path === '/runs') && method === 'POST') {
      if (this.rejectRun) {
        const errors = this.rejectRun;
        this.rejectRun = undefined;
        return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the run is not valid', errors });
      }
      const req = (startRun ? { scenario: decodeURIComponent(startRun[1]!), ...(body as object) } : body) as RunRequest;
      let sc: Scenario | undefined;
      let id: string | undefined;
      if (req.inline) sc = req.inline;
      else {
        const v = this.scenarioList().find((x) => x.id === req.scenario || x.config.name === req.scenario);
        if (!v) return problem(404, 'not_found', `no such scenario ${req.scenario}`);
        sc = v.config;
        id = v.id;
      }
      const busy = this.runs.find((r) => r.status === 'running' || r.status === 'queued');
      if (busy && url.searchParams.get('queue') === 'false') return problem(409, 'target_busy', `the target is busy: run ${busy.id} holds it`);
      const rid = `0a1b2c3d-0000-4000-8000-${String(this.nextRun++).padStart(12, '0')}`;
      const run = runOf(id ?? '', { id: rid, scenario: sc, status: busy ? 'queued' : 'running' });
      if (!id) run.scenario = { name: sc.name, inline: true };
      this.runs.push(run);
      return route.fulfill({ status: 201, headers: { ...headers, Location: `/api/v1/runs/${rid}` }, contentType: 'application/json', body: JSON.stringify(run) });
    }
    if (path === '/runs' && method === 'GET') {
      const status = url.searchParams.get('status');
      const scenario = url.searchParams.get('scenario');
      const list = [...this.runs]
        .reverse()
        .filter((r) => (!status || r.status === status) && (!scenario || r.scenario.id === scenario || r.scenario.name === scenario))
        .map(({ steps: _s, checks: _c, snapshot: _n, ...r }) => r);
      return json(200, this.page(list, url));
    }
    const runOne = /^\/runs\/([^/]+)(?:\/(abort|renew|report\.json|report\.xml|events))?$/.exec(path);
    if (runOne) {
      const run = this.runs.find((r) => r.id === runOne[1]);
      if (!run) return problem(404, 'not_found', `no such run ${runOne[1]}`);
      switch (runOne[2]) {
        case 'abort':
          if (run.status === 'queued' || run.status === 'running') {
            run.status = 'aborted';
            run.reason = 'aborted by admin';
            run.ended_at = new Date().toISOString();
            run.artifacts = artifactsOf(run.id);
          }
          return json(200, run);
        case 'report.json': {
          if (run.status === 'queued' || run.status === 'running') return problem(404, 'not_found', 'the report is there once the run has ended');
          const rep = this.reports[run.id];
          if (rep === undefined) return problem(404, 'not_found', 'no report');
          return json(200, { ...run, ...rep });
        }
        case 'report.xml':
        case 'events':
          return route.fulfill({ status: 200, contentType: 'text/plain', body: '' });
        case undefined:
          return json(200, run);
        default:
          return problem(404, 'not_found', 'the mock has no such run call');
      }
    }
    if (path === '/routing') return json(200, this.config.routing ?? this.routing);
    if (path === '/system/interfaces') return json(200, this.page(this.hostInterfaces, url));
    if (path === '/routing/status') return json(200, this.routingStatus);
    if (path === '/routing/routes') return json(200, this.page(this.routes, url));
    if (path === '/state/linux') return json(200, this.linux);
    const lobj = /^\/state\/linux\/(device|rule|fault)\/([^/]+)$/.exec(path);
    if (lobj) {
      const kind = lobj[1] as LinuxObjectState['kind'];
      const id = decodeURIComponent(lobj[2]!);
      const o = this.linuxObjects[`${kind}/${id}`] ?? { keys: [], nftables: '', tc: '' };
      return json(200, { kind, id, revision: 42, generation: 42, read_at: new Date().toISOString(), ...o } satisfies LinuxObjectState);
    }
    if (path === '/groups') return json(200, this.page(this.groups, url));
    if (path === '/profiles') return json(200, this.page(this.profileViews(), url));
    if (path === '/faults') return json(200, this.page(this.faultList(), url));
    if (path === '/rules') return json(200, { system_rules: [this.systemRule()], ...this.page(this.ruleList(), url) });
    if (path === '/explain') {
      const e = this.explainWith ? this.explainWith(Object.fromEntries(url.searchParams)) : this.explanation;
      return e ? json(200, e) : problem(404, 'not_found', 'no such device');
    }
    if (path === '/flows') {
      const device = url.searchParams.get('device');
      const network = url.searchParams.get('network');
      return json(200, this.page(this.flows.filter((f) => (!device || f.device === device) && (!network || f.network === network)), url));
    }
    if (path === '/dns/queries') {
      const device = url.searchParams.get('device');
      const name = url.searchParams.get('name');
      const rows = this.dnsQueries.filter((q) => (!device || q.device === device) && (!name || q.name === name));
      return json(200, this.page([...rows].reverse(), url));
    }
    if (path === '/revisions/active') return json(200, this.activeRevision());
    if (path === '/revisions' && method === 'GET') return json(200, this.page([...this.applied].reverse(), url));
    const diff = /^\/revisions\/(\d+)\/diff$/.exec(path);
    if (diff) return json(200, this.diffs.get(Number(diff[1])) ?? []);
    const preview = /^\/revisions\/(\d+)\/preview$/.exec(path);
    if (preview) {
      const c = this.candidates.get(Number(preview[1]));
      if (!c) return problem(404, 'not_found', 'no such revision');
      return json(200, this.previewOf(Number(preview[1]), c));
    }
    if (path === '/overlays' && method === 'POST') {
      if (this.rejectOverlay) {
        const errors = this.rejectOverlay;
        this.rejectOverlay = undefined;
        return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the overlay is not valid', errors });
      }
      const { overlay, created } = this.putOverlay(body as OverlayRequest);
      return json(created ? 201 : 200, overlay);
    }
    if (path === '/audit' || path === '/audit/export') {
      // #180: the audit log needs the scope full and is filtered by the gateway, as GET /audit is
      if (this.sessionScope !== 'full') return problem(403, 'forbidden', 'this operation needs the scope "full"');
      const items = this.audit.filter((e) => auditMatches(e, url.searchParams));
      if (path === '/audit') return json(200, this.page(items, url));
      this.audit = [{ id: String(this.audit.length + 1), time: new Date().toISOString(), actor: { type: 'user', id: 'admin', name: 'admin' }, via: 'ui', action: 'audit.export', detail: `${items.length} entries` }, ...this.audit];
      return route.fulfill({
        status: 200,
        headers: { 'Content-Type': 'application/jsonl', 'Content-Disposition': 'attachment; filename="chaosgw-audit-20261222T120000Z.jsonl"' },
        body: [...items].reverse().map((e) => JSON.stringify(e) + '\n').join(''),
      });
    }
    if (path === '/overlays' && method === 'GET') {
      const devId = url.searchParams.get('device');
      const d = this.devices.find((x) => x.id === devId);
      const items = devId
        ? this.overlays.filter((o) => o.target?.device === devId || (d && o.target?.network === d.network))
        : this.overlays;
      return json(200, this.page(items, url));
    }
    const ov = /^\/overlays\/([^/]+)$/.exec(path);
    if (ov && method === 'DELETE') {
      this.overlays = this.overlays.filter((o) => o.id !== ov[1]);
      this.devices = this.devices.map((d) => ({ ...d, effective: (d.effective ?? []).filter((f) => f.id !== ov[1]) }));
      return route.fulfill({ status: 204 });
    }
    if (path === '/revisions' && method === 'POST') {
      await this.revisionGate;
      const base = /"(\d+)"/.exec(request.headers()['if-match'] ?? '')?.[1];
      if (this.conflictOnce || Number(base) !== this.state.active_revision) {
        this.conflictOnce = false;
        return problem(409, 'revision_conflict', `revision ${base} is not the active revision any more`);
      }
      // like the gateway: a deleted network something still refers to makes the candidate invalid
      const dangling = this.danglingReferences(body);
      if (this.rejectRevision || dangling.length) {
        const errors = this.rejectRevision ? (typeof this.rejectRevision === 'function' ? this.rejectRevision(body) : this.rejectRevision) : dangling;
        this.rejectRevision = undefined;
        // like the gateway (internal/api/problem.go): a duplicate name among the problems makes it 409 name_taken, with all of them
        const dup = errors.find((e) => e.code === 'duplicate_name');
        if (dup) return json(409, { type: 'about:blank', title: 'Name taken', status: 409, code: 'name_taken', detail: dup.message, errors });
        return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: `the configuration is not valid (${errors.length} problems)`, errors });
      }
      const rev: Revision = {
        id: this.nextRevision++,
        status: 'candidate',
        base: this.state.active_revision,
        schema_version: 1,
        created_at: new Date().toISOString(),
        created_by: { type: 'user', id: 'admin' },
      };
      this.candidates.set(rev.id, body);
      this.candidateBases.set(rev.id, this.state.active_revision);
      return json(201, rev);
    }
    const apply = /^\/revisions\/(\d+)\/apply$/.exec(path);
    if (apply) {
      const id = Number(apply[1]);
      await this.applyGate;
      if (this.failApply) {
        const step = this.failApply;
        this.failApply = undefined;
        return problem(500, step === 'verify' ? 'verify_failed' : 'apply_failed', `apply of revision ${id} failed: ${step === 'verify' ? 'verify: the nftables state differs from the target' : 'tc: RTNETLINK answers: Invalid argument'}`);
      }
      if (this.revisionBase(id) !== this.state.active_revision) return problem(409, 'revision_conflict', `the candidate's base is not the active revision`);
      if (this.state.pending_confirm) return problem(409, 'confirm_pending', `revision ${this.state.pending_confirm.revision} waits for confirmation`);
      const patch = this.candidates.get(id) as { devices?: Record<string, { name: string } | null> } | undefined;
      // a deletion that orphans active overlays needs force=true, which removes them
      const references = this.referencesOf(patch);
      if (references.length && url.searchParams.get('force') !== 'true') {
        return json(422, { type: 'about:blank', title: 'validation_failed', status: 422, code: 'validation_failed', detail: 'the revision orphans active overlays', references });
      }
      this.overlays = this.overlays.filter((o) => !references.some((r) => r.id === o.id));
      if (this.requiresConfirm(patch)) {
        this.pending = { config: applyMergePatch(this.config, patch), revision: id };
        const deadline = new Date(this.now() + this.confirmWindowMs).toISOString();
        this.state = { ...this.state, generation: this.state.generation + 1, pending_confirm: { revision: id, deadline } };
        return json(200, { revision: id, status: 'pending_confirm', generation: this.state.generation, confirm_deadline: deadline, duration_ms: 87 } satisfies ApplyResult);
      }
      this.config = applyMergePatch(this.config, patch);
      this.activeBy = { type: 'user', id: 'admin', name: 'admin' };
      this.noteApplied(id, this.activeBy);
      for (const [devId, v] of Object.entries(patch?.devices ?? {})) {
        // the device as the new configuration has it (the patch merged into what it had)
        const cfg = this.config.devices?.[devId];
        if (cfg) this.devices = this.devices.map((d) => (d.id === devId ? { ...d, name: cfg.name, origin: 'configured', config: cfg } : d));
        // a removed device is discovered again, with the generated name: under the same id when that id was
        // derived from a MAC it is seen with (adopted from discovery), else under the id of its first MAC
        if (v === null) {
          this.devices = this.devices.map((d) => {
            if (d.id !== devId) return d;
            const macs = d.observed.macs ?? [];
            const mac = macs.find((m) => discoveredDeviceId(m) === d.id) ?? macs[0];
            const { config: _config, ...rest } = d;
            const name = mac ? `dev-${mac.replace(/:/g, '-')}` : `dev-${d.observed.addresses?.[0]?.replace(/\./g, '-')}`;
            return { ...rest, id: mac ? discoveredDeviceId(mac) : d.id, origin: 'discovered', name };
          });
        }
      }
      this.syncProbes(patch);
      this.state = { ...this.state, active_revision: id, generation: this.state.generation + 1 };
      const res: ApplyResult = { revision: id, status: 'active', generation: this.state.generation, duration_ms: 87 };
      return json(200, res);
    }
    const discard = /^\/revisions\/(\d+)$/.exec(path);
    if (discard && method === 'DELETE') return route.fulfill({ status: 204 });
    const rollback = /^\/revisions\/(\d+)\/rollback$/.exec(path);
    if (rollback) {
      if (this.state.pending_confirm?.revision !== Number(rollback[1])) return problem(409, 'not_a_candidate', `revision ${rollback[1]} does not wait for confirmation`);
      this.rollBackPending();
      return json(200, { id: Number(rollback[1]), status: 'rolled_back', schema_version: 1, created_at: new Date().toISOString(), created_by: { type: 'user', id: 'admin' } });
    }
    const confirm = /^\/revisions\/(\d+)\/confirm$/.exec(path);
    if (confirm) {
      if (this.state.pending_confirm?.revision !== Number(confirm[1])) return problem(409, 'not_a_candidate', `revision ${confirm[1]} does not wait for confirmation`);
      this.confirmPending();
      return json(200, { id: Number(confirm[1]), status: 'active', schema_version: 1, created_at: new Date().toISOString(), created_by: { type: 'user', id: 'admin' } });
    }
    return problem(404, 'not_found', `the mock has no ${method} ${path}`);
  }

  private candidates = new Map<number, unknown>();
  private candidateBases = new Map<number, number>();

  private revisionBase(id: number): number | undefined {
    return this.candidateBases.get(id);
  }

  /** Someone else applies a revision through the API (a test with a token): it is active at once. */
  applyFromApi(patch: Record<string, unknown>, by: Actor, changes: DomainChange[]): number {
    const id = this.nextRevision++;
    this.diffs.set(id, changes);
    this.config = applyMergePatch(this.config, patch);
    this.activeBy = by;
    this.noteApplied(id, by);
    this.state = { ...this.state, active_revision: id, generation: this.state.generation + 1 };
    return id;
  }

  private noteApplied(id: number, by: Actor) {
    const now = new Date().toISOString();
    this.applied = this.applied.map((r) => (r.status === 'active' ? { ...r, status: 'superseded' } : r));
    this.applied.push({ id, status: 'active', base: this.state.active_revision, schema_version: 1, created_at: now, created_by: by, applied_at: now });
  }

  activeRevision() {
    return {
      id: this.state.active_revision,
      status: 'active' as const,
      schema_version: 1,
      created_at: new Date().toISOString(),
      created_by: this.activeBy,
      configuration: this.config,
    };
  }

  ruleList(): AccessRuleView[] {
    const rules = this.config.access_rules ?? {};
    return (this.config.access_rule_order ?? Object.keys(rules)).map((id, position) => ({
      id,
      position,
      config: rules[id]!,
      state: rules[id]!.enabled === false ? ('disabled' as const) : ('effective' as const),
      ...(rules[id]!.enabled === false ? {} : { counters: { packets: 0, bytes: 0, epoch: 1 } }),
      ...this.ruleViews[id],
    }));
  }

  systemRule() {
    return {
      key: 'system:anti_lockout',
      name: 'Control plane access',
      description: 'The management sources always reach SSH and the UI/API.',
      counters: this.systemRuleCounters,
    };
  }

  faultList(): FaultView[] {
    const configured = Object.entries(this.config.faults ?? {}).map(([id, f]) => ({
      id,
      config: f,
      state: f.enabled === false ? ('disabled' as const) : ('effective' as const),
      ...this.faultViews[id],
    }));
    return [...this.faults, ...configured];
  }

  /**
   * The built-in profiles of `profiles` and the custom profiles of the active configuration. A custom
   * profile a test put into `profiles` is moved into the configuration the first time (it is an object
   * of the configuration, edited and deleted through revisions).
   */
  profileViews(): ProfileView[] {
    this.moveCustomProfiles();
    const all: ProfileView[] = [
      ...this.profiles,
      ...Object.entries(this.config.profiles ?? {}).map(([id, config]) => ({ id, builtin: false, ...(this.profileExtras[id] ?? { available: true }), config })),
    ];
    return all.map((p) => ({
      ...p,
      activations: this.overlays
        .filter((o) => o.kind === 'profile' && (o.profile === p.id || o.profile === p.config.name))
        .map((o) => ({ overlay: o.id, target: o.target!, owner: o.owner, expires_at: o.expires_at, state: o.state })),
    }));
  }

  /** What the gateway says about a custom profile besides its configuration (`available`), by id. */
  private profileExtras: Record<string, Pick<ProfileView, 'available' | 'unavailable_reason'>> = {};

  private moveCustomProfiles() {
    const custom = this.profiles.filter((p) => !p.builtin);
    if (!custom.length) return;
    this.config = { ...this.config, profiles: { ...Object.fromEntries(custom.map((p) => [p.id, p.config])), ...this.config.profiles } };
    for (const p of custom) this.profileExtras[p.id] = { available: p.available, ...(p.unavailable_reason ? { unavailable_reason: p.unavailable_reason } : {}) };
    this.profiles = this.profiles.filter((p) => p.builtin);
  }

  previewOf(id: number, patch: unknown): Preview {
    const p = patch as { access_rules?: Record<string, Record<string, unknown> | null>; faults?: Record<string, Record<string, unknown> | null>; access_rule_order?: string[] };
    const domain: DomainChange[] = [];
    for (const [key, v] of Object.entries(p.access_rules ?? {})) {
      const before = this.config.access_rules?.[key] as Record<string, unknown> | undefined;
      const name = String(before?.['name'] ?? v?.['name'] ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      const fields = v && before ? Object.entries(v).map(([f, nv]) => ({ path: f, old: before[f], new: nv })) : undefined;
      domain.push({ op, kind: 'access_rule', id: key, name, path: `/access_rules/${key}`, summary: `access rule ${name} ${op}`, ...(fields ? { fields } : {}) });
    }
    if (p.access_rule_order) domain.push({ op: 'changed', kind: 'access_rule', path: '/access_rule_order', summary: 'order of the access rules changed' });
    for (const [key, v] of Object.entries(p.faults ?? {})) {
      const before = this.config.faults?.[key];
      const name = String(before?.name ?? v?.['name'] ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'fault', id: key, name, path: `/faults/${key}`, summary: `fault ${name} ${op}` });
    }
    for (const [key, v] of Object.entries((patch as { profiles?: Record<string, { name?: string } | null> }).profiles ?? {})) {
      const before = this.config.profiles?.[key];
      const name = String(v?.name ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'profile', id: key, name, path: `/profiles/${key}`, summary: `profile ${name} ${op}` });
    }
    for (const [key, v] of Object.entries((patch as { scenarios?: Record<string, { name?: string } | null> }).scenarios ?? {})) {
      const before = this.config.scenarios?.[key];
      const name = String(v?.name ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'scenario', id: key, name, path: `/scenarios/${key}`, summary: `scenario ${name} ${op}` });
    }
    for (const [key, v] of Object.entries((patch as { devices?: Record<string, { name?: string } | null> }).devices ?? {})) {
      const before = this.config.devices?.[key];
      const name = String(v?.name ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'device', id: key, name, path: `/devices/${key}`, summary: `device ${name} ${op}` });
    }
    for (const [key, v] of Object.entries((patch as { groups?: Record<string, { name?: string; members?: string[] } | null> }).groups ?? {})) {
      const before = this.config.groups?.[key];
      const name = String(v?.name ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      const fields = v?.members && before ? [{ path: 'members', old: before.members ?? [], new: v.members }] : undefined;
      domain.push({ op, kind: 'group', id: key, name, path: `/groups/${key}`, summary: `group ${name} ${op}`, ...(fields ? { fields } : {}) });
    }
    const nets = (patch as { networks?: Record<string, { clients?: Record<string, { name?: string; address?: string } | null> } | null> }).networks ?? {};
    for (const [netId, n] of Object.entries(nets)) {
      for (const [key, c] of Object.entries(n?.clients ?? {})) {
        const before = (this.config.networks?.[netId] as WireGuardNetwork | undefined)?.clients?.[key];
        const name = String(c?.name ?? before?.name ?? key);
        const op = c === null ? 'removed' : before ? 'changed' : 'added';
        domain.push({ op, kind: 'client', id: key, name, path: `/networks/${netId}/clients/${key}`, summary: `WireGuard client ${name} ${op}${c?.address ? ` (${c.address})` : ''}` });
      }
    }
    for (const [netId, n] of Object.entries(nets)) {
      const before = this.config.networks?.[netId];
      const own = n === null ? null : Object.keys(n).filter((k) => k !== 'clients');
      if (own !== null && own.length === 0) continue;
      const name = String((n as { name?: string } | null)?.name ?? before?.name ?? netId);
      const op = n === null ? 'removed' : before ? 'changed' : 'added';
      const fields = n && before ? own!.map((f) => ({ path: f, old: (before as unknown as Record<string, unknown>)[f], new: (n as Record<string, unknown>)[f] })) : undefined;
      domain.push({ op, kind: 'network', id: netId, name, path: `/networks/${netId}`, summary: `network ${name} ${op}`, ...(fields ? { fields } : {}) });
    }
    const routing = (patch as { routing?: { protocols?: Record<string, { name?: string } | null> } & Record<string, unknown> }).routing;
    if (routing) {
      for (const [key, v] of Object.entries(routing.protocols ?? {})) {
        const before = this.config.routing?.protocols?.[key];
        const name = String(v?.name ?? before?.name ?? key);
        const op = v === null ? 'removed' : before ? 'changed' : 'added';
        domain.push({ op, kind: 'routing_protocol', id: key, name, path: `/routing/protocols/${key}`, summary: `routing protocol ${name} ${op}` });
      }
      if (Object.keys(routing).some((k) => k !== 'protocols')) domain.push({ op: 'changed', kind: 'routing', path: '/routing', summary: 'routing settings changed' });
    }
    if ((patch as { access_matrix?: unknown }).access_matrix) {
      domain.push({ op: 'changed', kind: 'access_matrix', path: '/access_matrix', summary: 'access between networks changed' });
    }
    for (const [key, v] of Object.entries((patch as { probes?: Record<string, { name?: string } | null> }).probes ?? {})) {
      const before = this.config.probes?.[key];
      const name = String(v?.name ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'probe', id: key, name, path: `/probes/${key}`, summary: `probe ${name} ${op}` });
    }
    const fwds = (patch as { port_forwards?: Record<string, Record<string, unknown> | null> }).port_forwards ?? {};
    for (const [key, v] of Object.entries(fwds)) {
      const before = this.config.port_forwards?.[key];
      const name = String(v?.['name'] ?? before?.name ?? key);
      const op = v === null ? 'removed' : before ? 'changed' : 'added';
      domain.push({ op, kind: 'port_forward', id: key, name, path: `/port_forwards/${key}`, summary: `port forward ${name} ${op}` });
    }
    const { port_forwards, warnings: forwardWarnings } = this.previewForwards(patch);
    const warnings = [...this.previewReservations(patch), ...forwardWarnings, ...this.previewDns(patch)];
    const references = this.referencesOf(patch);
    return {
      revision: id,
      base: this.revisionBase(id),
      domain,
      linux: this.previewLinux,
      requires_confirm: this.requiresConfirm(patch),
      ...(references.length ? { references } : {}),
      ...(port_forwards.length ? { port_forwards } : {}),
      ...(warnings.length ? { warnings } : {}),
    };
  }

  /**
   * The probes GET /probes lists after an apply (M26a): a probe the revision adds is built and gets an address from the
   * network's DHCP, one it removes is gone, and the configuration of one it changes is the new one.
   */
  private syncProbes(patch: unknown) {
    for (const [id, v] of Object.entries((patch as { probes?: Record<string, unknown> } | undefined)?.probes ?? {})) {
      const config = this.config.probes?.[id];
      if (v === null || !config) {
        this.probes = this.probes.filter((p) => p.id !== id);
        continue;
      }
      const known = this.probes.find((p) => p.id === id);
      if (known) this.probes = this.probes.map((p) => (p.id === id ? { ...p, config } : p));
      else {
        const n = this.probes.length + 1;
        this.probes = [
          ...this.probes,
          { id, config, observed: { addresses: [`10.10.0.${80 + n}`], macs: [`02:28:b4:ce:f6:${(0x10 + n).toString(16)}`], online: true, sources: ['probe', 'dhcp'] } },
        ];
      }
    }
  }

  /** The scenarios of the active configuration. */
  scenarioList(): ScenarioView[] {
    return Object.entries(this.config.scenarios ?? {}).map(([id, config]) => ({ id, config }));
  }

  /** The forward's target in words, as the gateway says it: "device ESP32-42", "10.20.0.50". */
  private forwardTarget(f: PortForward): string {
    if (f.target.device) return `device ${this.devices.find((d) => d.id === f.target.device)?.name ?? f.target.device}`;
    return f.target.address ?? '';
  }

  /** The port forwards of the active configuration with their status (like the gateway's) and counter. */
  forwardList(): PortForwardView[] {
    return Object.entries(this.config.port_forwards ?? {}).map(([id, config]) => {
      let status: PortForwardView['status'];
      const dev = config.target.device ? this.devices.find((d) => d.id === config.target.device) : undefined;
      const address = config.target.device ? dev?.observed.addresses?.[0] : config.target.address;
      if (config.enabled === false) status = { state: 'inactive', reason: 'disabled', message: 'inactive: the forward is disabled' };
      else if (!address) status = { state: 'inactive', reason: 'device_without_address', message: 'inactive: the device has no address' };
      else status = { state: 'active', target_address: address };
      return { id, config, status, ...this.forwardViews[id] };
    });
  }

  /**
   * The gateway's warning `fixed_ip_in_pool` (#76) for each device whose fixed address lies inside a DHCP pool
   * of its network after the candidate: allowed, so it is a warning at the device's fixed_ip and not a refusal.
   * A fixed address in a network with DHCP off (no scope, or one switched off) gets `fixed_ip_dhcp_off` (#94).
   */
  previewReservations(patch: unknown): { code: string; message: string; path: string }[] {
    const cfg = applyMergePatch(this.config, patch);
    const warnings: { code: string; message: string; path: string }[] = [];
    for (const [id, d] of Object.entries(cfg.devices ?? {})) {
      if (!d.fixed_ip || !d.network) continue;
      const [, n] = Object.entries(cfg.networks ?? {}).find(([nid, x]) => nid === d.network || x.name === d.network) ?? [];
      if (n?.type !== 'lan') continue;
      if (!n.dhcp || n.dhcp.enabled === false) {
        warnings.push({
          code: 'fixed_ip_dhcp_off',
          path: `/devices/${id}/fixed_ip`,
          message: `device "${d.name}" has the fixed address ${d.fixed_ip}, but DHCP is off in its network "${n.name}": no reservation is made until DHCP is turned on there`,
        });
        continue;
      }
      const r = reservationPool(n, d.fixed_ip);
      if (!r) continue;
      warnings.push({
        code: 'fixed_ip_in_pool',
        path: `/devices/${id}/fixed_ip`,
        message: `the fixed address ${d.fixed_ip} of device "${d.name}" lies in ${r.isDefault ? 'the default pool' : `pool ${n.dhcp!.pools!.indexOf(r.pool)}`} (${r.pool.start}-${r.pool.end}) of network "${n.name}": while another client holds that address the device gets a different one from the pool, until that lease is released`,
      });
    }
    return warnings;
  }

  /**
   * The enabled forwards after the candidate, and a warning for each fault that selects a forward's target
   * device (a configured fault or a fault overlay of the device), as the gateway's preview has them.
   */
  previewForwards(patch: unknown): { port_forwards: PreviewPortForward[]; warnings: { code: string; message: string; path: string }[] } {
    const cfg = applyMergePatch(this.config, patch);
    const port_forwards: PreviewPortForward[] = [];
    const warnings: { code: string; message: string; path: string }[] = [];
    const range = (from: number, to?: number) => (to !== undefined && to !== from ? `${from}-${to}` : String(from));
    for (const [id, f] of Object.entries(cfg.port_forwards ?? {})) {
      if (f.enabled === false) continue;
      const tp = f.target_port ?? f.external_port;
      const tEnd = f.target_port_end ?? tp + ((f.external_port_end ?? f.external_port) - f.external_port);
      const before = this.config.port_forwards?.[id];
      port_forwards.push({
        id,
        ...(f.name ? { name: f.name } : {}),
        protocol: f.protocol,
        entry: f.entry,
        external_ports: range(f.external_port, f.external_port_end),
        target: this.forwardTarget(f),
        target_ports: range(tp, tEnd),
        faults_apply: false,
        ...(!before || JSON.stringify(before) !== JSON.stringify(f) ? { new: true } : {}),
      });
      const dev = f.target.device;
      if (!dev) continue;
      const faults = [
        ...Object.entries(cfg.faults ?? {})
          .filter(([, x]) => x.source?.device === dev && x.enabled !== false)
          .map(([fid, x]) => x.name ?? fid),
        ...this.overlays.filter((o) => o.kind === 'fault' && o.target?.device === dev).map((o) => o.id),
      ];
      for (const fault of faults) {
        warnings.push({
          code: 'faults_not_on_forwards',
          path: `/port_forwards/${id}`,
          message: `faults do not apply to forwarded connections (M35b): the impairment fault ${fault} of ${this.forwardTarget(f)} does not impair the connections through the forward ${f.name ?? id}`,
        });
      }
    }
    port_forwards.sort((a, b) => (a.name ?? '').localeCompare(b.name ?? '') || a.id.localeCompare(b.id));
    return { port_forwards, warnings };
  }

  /**
   * The references of the configuration to a network the candidate deletes, as the gateway reports them
   * (`unknown_reference`): access rules, faults and devices, the access matrix and the routing protocols.
   */
  danglingReferences(patch: unknown): ValidationError[] {
    const nets = (patch as { networks?: Record<string, unknown> } | undefined)?.networks ?? {};
    const deleted = Object.keys(nets).filter((id) => nets[id] === null);
    const out: ValidationError[] = this.danglingDeviceReferences(patch);
    if (!deleted.length) return out;
    const cfg = applyMergePatch(this.config, patch);
    const ref = (path: string, id: string | undefined) => {
      const hit = deleted.find((d) => d === id || this.config.networks?.[d]?.name === id);
      if (hit) out.push({ path, code: 'unknown_reference', message: `there is no network "${id}"` });
    };
    for (const [id, r] of Object.entries(cfg.access_rules ?? {})) {
      ref(`/access_rules/${id}/source/network`, r.source.network);
      ref(`/access_rules/${id}/destination/network`, r.destination?.network);
    }
    for (const [id, f] of Object.entries(cfg.faults ?? {})) ref(`/faults/${id}/source/network`, f.source?.network);
    for (const [id, d] of Object.entries(cfg.devices ?? {})) ref(`/devices/${id}/network`, d.network);
    (cfg.access_matrix?.entries ?? []).forEach((e, i) => {
      ref(`/access_matrix/entries/${i}/from/network`, e.from.network);
      ref(`/access_matrix/entries/${i}/to/network`, e.to.network);
    });
    for (const [id, p] of Object.entries(cfg.routing?.protocols ?? {})) {
      ref(`/routing/protocols/${id}/link`, p.link);
      (p.announce ?? []).forEach((a, i) => ref(`/routing/protocols/${id}/announce/${i}/network`, a.network));
    }
    return out;
  }

  /**
   * The references of the configuration to a device the candidate deletes, as the gateway reports them
   * (`unknown_reference`): access rules and faults by their source, groups by their members, port
   * forwards by their target, scenarios by their target.
   */
  danglingDeviceReferences(patch: unknown): ValidationError[] {
    const devs = (patch as { devices?: Record<string, unknown> } | undefined)?.devices ?? {};
    const probes = (patch as { probes?: Record<string, unknown> } | undefined)?.probes ?? {};
    const deleted = [...Object.keys(devs).filter((id) => devs[id] === null), ...Object.keys(probes).filter((id) => probes[id] === null)];
    if (!deleted.length) return [];
    const cfg = applyMergePatch(this.config, patch);
    const out: ValidationError[] = [];
    const ref = (path: string, id: string | undefined) => {
      if (id && deleted.some((d) => d === id || this.config.devices?.[d]?.name === id || this.config.probes?.[d]?.name === id)) out.push({ path, code: 'unknown_reference', message: `there is no device "${id}"` });
    };
    for (const [id, r] of Object.entries(cfg.access_rules ?? {})) ref(`/access_rules/${id}/source/device`, r.source.device);
    for (const [id, f] of Object.entries(cfg.faults ?? {})) ref(`/faults/${id}/source/device`, f.source?.device);
    for (const [id, g] of Object.entries(cfg.groups ?? {})) (g.members ?? []).forEach((m, i) => ref(`/groups/${id}/members/${i}`, m));
    for (const [id, p] of Object.entries(cfg.port_forwards ?? {})) ref(`/port_forwards/${id}/target/device`, p.target.device);
    for (const [id, sc] of Object.entries(cfg.scenarios ?? {})) ref(`/scenarios/${id}/target/device`, sc.target.device);
    return out;
  }

  /**
   * The active overlays a candidate would orphan: the activations of a custom profile it deletes, and the
   * overlays that target a device it deletes (a device that comes back as discovered under the same id
   * is not configured any more, so its overlays go too).
   */
  referencesOf(patch: unknown): BlockingReference[] {
    const devs = (patch as { devices?: Record<string, unknown> } | undefined)?.devices ?? {};
    const onDevices = this.overlays
      .filter((o) => o.target?.device && devs[o.target.device] === null && this.config.devices?.[o.target.device])
      .map((o) => ({ kind: 'overlay' as const, id: o.id, owner: o.owner, object: `/devices/${o.target!.device}` }));
    const gone = (patch as { probes?: Record<string, unknown> } | undefined)?.probes ?? {};
    const onProbes = this.overlays
      .filter((o) => o.target?.device && gone[o.target.device] === null && this.config.probes?.[o.target.device])
      .map((o) => ({ kind: 'overlay' as const, id: o.id, owner: o.owner, object: `/probes/${o.target!.device}` }));
    return [...this.profileReferencesOf(patch), ...onDevices, ...onProbes];
  }

  /** The activations of a custom profile the candidate deletes. */
  private profileReferencesOf(patch: unknown): BlockingReference[] {
    const deleted = Object.entries((patch as { profiles?: Record<string, unknown> } | undefined)?.profiles ?? {})
      .filter(([, v]) => v === null)
      .map(([key]) => key);
    return this.overlays
      .filter((o) => o.kind === 'profile' && deleted.some((key) => o.profile === key || o.profile === this.config.profiles?.[key]?.name))
      .map((o) => {
        const key = deleted.find((k) => o.profile === k || o.profile === this.config.profiles?.[k]?.name)!;
        return { kind: 'overlay' as const, id: o.id, owner: o.owner, object: `/profiles/${key}` };
      });
  }

  /**
   * The network views, their configuration as the active revision has it (a client added by an apply is
   * there). Once the configuration has networks, a network it does not have is gone and one it adds is
   * listed.
   */
  networkViews(): NetworkView[] {
    const cfgs = this.config.networks;
    const added: NetworkView[] = Object.entries(cfgs ?? {})
      .filter(([id]) => !this.networks.some((n) => n.id === id))
      .map(([id, config]) => ({ id, config, status: { state: 'ok', interface: `${config.type === 'lan' ? 'br' : 'wg'}-${config.name}`.slice(0, 15) } }));
    return [...this.networks.filter((n) => !cfgs || n.id in cfgs), ...added].map((n) => {
      const cfg = cfgs?.[n.id];
      if (!cfg) return n;
      const clients = cfg.type === 'wireguard' ? Object.keys((cfg as WireGuardNetwork).clients ?? {}) : [];
      // a local network's ports are those of its configuration, present and up unless the status says otherwise
      const ports = cfg.type === 'lan' ? cfg.interfaces.map((i) => n.status.ports?.find((p) => p.name === i.name) ?? { name: i.name ?? i.mac, present: true, link_up: true }) : undefined;
      const status = cfg.type === 'wireguard' && (cfg as WireGuardNetwork).kind === 'hub'
        ? { ...n.status, peers_total: clients.length, peers_online: clients.filter((id) => this.clientStatus[id]?.online).length }
        : ports && n.status.ports
          ? { ...n.status, ports }
          : n.status;
      return { ...n, config: cfg, status };
    });
  }

  /** The clients of a hub of the active configuration, with their status. */
  clientViews(network: string): WireGuardClientView[] {
    const n = this.config.networks?.[network];
    if (n?.type !== 'wireguard') return [];
    return Object.entries((n as WireGuardNetwork).clients ?? {}).map(([id, c]) => ({
      id,
      network,
      config: c,
      status: this.clientStatus[id] ?? { online: false },
      private_key_stored: (c.key?.mode ?? 'generated') === 'generated' && !this.keyGone.has(id),
    }));
  }

  /**
   * A device view with its name in the gateway's DNS (#166), as GET /devices sends it: a fixture's `dns` as it
   * is, else, for a configured device, its `dns_name` or the label derived from its name in the domain of its
   * network (the configured one, else the one it is seen in), at its fixed IP or its first address there.
   * Simpler than the gateway: no collisions (taken, shadowed).
   */
  withDns(d: DeviceView): DeviceView {
    if (d.dns || d.origin !== 'configured') return d;
    const cfg = this.config.devices?.[d.id] ?? d.config ?? { name: d.name };
    const { label, derived } = deviceDnsLabel(cfg);
    const network = cfg.network ?? d.network;
    const n = network ? this.networkViews().find((x) => x.id === network)?.config : undefined;
    const domain = networkDomain(n);
    const base = { derived, ...(label ? { name: label } : {}), ...(network ? { network } : {}) };
    let dns: DeviceDns;
    if (!label) dns = { ...base, status: 'no_label' };
    else if (!domain || !n) dns = { ...base, status: 'no_domain' };
    else {
      const s = parseSubnet(n.address)!;
      const inside = (a: string | undefined) => a !== undefined && parseIPv4(a) !== undefined && inSubnet(parseIPv4(a)!, s);
      const address = inside(cfg.fixed_ip) ? cfg.fixed_ip : d.observed.addresses?.find(inside);
      dns = { ...base, fqdn: `${label}.${domain}`, ...(address ? { address, status: 'resolves' } : { status: 'no_address' }) };
    }
    return { ...d, dns };
  }

  /**
   * The gateway's preview warnings about the domains (#166): a top-level domain (`domain_is_top_level`) or one
   * outside .internal, .test and home.arpa (`domain_not_private`), and a search domain of DHCP that differs from
   * the DNS domain (`dhcp_domain_differs`).
   */
  previewDns(patch: unknown): { code: string; message: string; path: string }[] {
    const cfg = applyMergePatch(this.config, patch);
    const warnings: { code: string; message: string; path: string }[] = [];
    for (const [id, n] of Object.entries(cfg.networks ?? {})) {
      const domain = networkDomain(n);
      if (!domain) continue;
      const w = domainWarning(domain);
      if (w) warnings.push({ code: domain.includes('.') ? 'domain_not_private' : 'domain_is_top_level', path: `/networks/${id}/dns/domain`, message: w });
      const search = n.type === 'lan' ? n.dhcp?.options?.domain : undefined;
      if (search && normalDnsName(search) !== domain)
        warnings.push({
          code: 'dhcp_domain_differs',
          path: `/networks/${id}/dhcp/options/domain`,
          message: `DHCP hands out the search domain ${search}, but the network's DNS domain is ${domain}: the devices' short names are looked up under ${search}, where the gateway has no names`,
        });
    }
    return warnings;
  }

  /**
   * The wg-quick configuration the gateway would export for a client (keys made up, stable per client id, so a rename
   * keeps them, as the gateway's are stored under the client's id), after a comment line with its name. Its DNS
   * line follows the gateway (#166): a hub with a domain gives a client without a mode or with `gateway` the hub
   * and the domain; without a domain only `gateway` gets the hub; `custom` its servers; `none` nothing.
   */
  confOf(network: string, c: WireGuardClientView): string {
    const hub = this.config.networks?.[network] as WireGuardNetwork;
    const gw = hub.address.split('/')[0]!;
    const domain = networkDomain(hub);
    const mode = c.config.dns?.mode;
    const dns =
      mode === 'none'
        ? undefined
        : mode === 'custom'
          ? (c.config.dns?.servers ?? []).join(', ') || undefined
          : domain
            ? `${gw}, ${domain}`
            : mode === 'gateway'
              ? gw
              : undefined;
    const key = (seed: string) => btoa(seed.padEnd(32, '#').slice(0, 32));
    const priv = c.private_key_stored ? key(`private ${c.id}`) : '<PRIVATE_KEY>';
    const allowed = [hub.address.replace(/\.\d+\//, '.0/'), ...(c.config.reachable ?? []).map((r: NonNullable<WireGuardClient['reachable']>[number]) => (r.uplink ? '0.0.0.0/0' : (this.config.networks?.[r.network ?? ''] as { address?: string } | undefined)?.address?.replace(/\.\d+\//, '.0/') ?? ''))];
    return [
      // the comment line names the client (#167: it is the one line a rename changes)
      `# Chaos Gateway: ${c.config.name} on ${hub.name}`,
      '[Interface]',
      `PrivateKey = ${priv}`,
      `Address = ${c.config.address}/32`,
      ...(dns ? [`DNS = ${dns}`] : []),
      '',
      '[Peer]',
      `PublicKey = ${key(`hub ${network}`)}`,
      `AllowedIPs = ${allowed.filter(Boolean).join(', ')}`,
      `Endpoint = 192.168.1.57:${hub.listen_port}`,
      `PersistentKeepalive = 25`,
      '',
    ].join('\n');
  }

  /** Like the gateway (LockoutRelevant): the management settings or a WireGuard network with the role management changed. */
  requiresConfirm(patch: unknown): boolean {
    const p = patch as { management?: unknown; networks?: Record<string, unknown> } | undefined;
    if (p?.management) return true;
    return Object.keys(p?.networks ?? {}).some((id) => {
      const before = this.config.networks?.[id] as { role?: string } | undefined;
      const after = (p!.networks![id] ?? {}) as { role?: string };
      return before?.role === 'management' || after.role === 'management';
    });
  }

  /**
   * The revision that waits for confirmation is confirmed (by POST …/confirm, or by another tab or a script
   * through the API): it becomes the active one. Returns the event the gateway would send.
   */
  confirmPending(): Omit<GatewayEvent, 'id' | 'time'> {
    const rev = this.state.pending_confirm?.revision ?? this.pending?.revision ?? this.state.active_revision;
    const { pending_confirm: _done, ...rest } = this.state;
    this.state = { ...rest, last_known_good: rev };
    if (this.pending) {
      this.config = this.pending.config;
      this.activeBy = { type: 'user', id: 'admin', name: 'admin' };
      this.noteApplied(this.pending.revision, this.activeBy);
      this.state = { ...this.state, active_revision: this.pending.revision, generation: this.state.generation + 1 };
      this.pending = undefined;
    }
    return { type: 'revision_confirmed', message: `revision ${rev} confirmed`, data: { revision: rev } };
  }

  /**
   * The revision that waits for confirmation is rolled back (at its deadline, or on request): the active revision
   * stays what it was. Returns the event the gateway would send.
   */
  rollBackPending(reason = 'requested'): Omit<GatewayEvent, 'id' | 'time'> {
    const rev = this.state.pending_confirm?.revision ?? this.pending?.revision ?? this.state.active_revision;
    this.pending = undefined;
    const { pending_confirm: _gone, ...rest } = this.state;
    this.state = { ...rest, generation: this.state.generation + 1 };
    return { type: 'revision_rolled_back', message: `revision ${rev} rolled back`, data: { revision: rev, reason, restored: this.state.active_revision } };
  }

  /** POST /overlays: a new overlay, or the one with the same key replaced (it keeps its id). */
  putOverlay(req: OverlayRequest): { overlay: Overlay; created: boolean } {
    const kind = req.profile ? 'profile' : req.rule ? 'rule' : req.dns ? 'dns' : req.tls ? 'tls' : req.dhcp ? 'dhcp' : req.time ? 'time' : 'fault';
    // a fault's key has its family and its traffic, or its tunnel (a tunnel fault has no target); a DNS fault's the set of its
    // names, a TLS case's its selection and server names, a DHCP action's the action (plan §2.15)
    const sel = (o: OverlayRequest) =>
      kind === 'profile'
        ? ''
        : kind === 'dns'
          ? JSON.stringify([...(o.dns?.names ?? [])].map((n) => n.toLowerCase()).sort())
          : kind === 'tls'
            ? JSON.stringify([o.tls?.protocol, o.tls?.ports, o.tls?.port_ranges, o.tls?.destination, o.tls?.sni])
            : kind === 'dhcp'
              ? JSON.stringify(o.dhcp?.action)
              : kind === 'time'
                ? // the match as the gateway applies it: the protocol is UDP and, without ports, the port is 123 (domain.timeMatch)
                  JSON.stringify([
                    'udp',
                    o.time?.ports?.length || o.time?.port_ranges?.length ? (o.time?.ports?.length ? o.time.ports : undefined) : [123],
                    o.time?.port_ranges?.length ? o.time.port_ranges : undefined,
                    o.time?.destination,
                  ])
                : JSON.stringify([o.fault?.family ?? 'impairment', o.fault?.tunnel, o.fault?.protocol, o.fault?.ports, o.fault?.destination, o.rule?.protocol, o.rule?.ports]);
    const key = (o: OverlayRequest) => JSON.stringify([o.target ?? {}, sel(o)]);
    const old = this.overlays.find((o) => o.kind === kind && o.owner.id === 'admin' && key(o) === key(req));
    const unit: Record<string, number> = { s: 1000, m: 60_000, h: 3_600_000 };
    // the first removal is after `expires_in` when the request has it, and the overlay keeps its `ttl`
    const first = req.expires_in ?? req.ttl;
    const m = first ? /^(\d+)(s|m|h)$/.exec(first) : null;
    const ttlMs = m ? Number(m[1]) * unit[m[2]!]! : 0;
    const { expires_in: _writeOnly, ...body } = req;
    const overlay: Overlay = {
      ...body,
      id: old?.id ?? `f0000000-0000-4000-8000-${String(this.nextOverlay++).padStart(12, '0')}`,
      kind,
      owner: { type: 'user', id: 'admin', name: 'admin' },
      created_at: old?.created_at ?? new Date().toISOString(),
      updated_at: new Date().toISOString(),
      generation: ++this.state.generation,
      state: 'effective',
      // a forced new IP always reads back with the address the gateway chose; a DHCP action has no counter
      ...(req.dhcp?.action === 'force_new_ip' ? { dhcp: { ...req.dhcp, ip: req.dhcp.ip ?? this.forcedAddress } } : {}),
      ...(kind === 'dhcp' ? {} : { counters: { packets: 0, bytes: 0, epoch: 1 } }),
      ...(ttlMs ? { expires_at: new Date(this.now() + ttlMs).toISOString() } : {}),
    };
    this.overlays = old ? this.overlays.map((o) => (o.id === old.id ? overlay : o)) : [...this.overlays, overlay];
    return { overlay, created: !old };
  }
  private nextOverlay = 100;

  /** The time on the gateway's clock. */
  now(): number {
    return Date.now() + this.clockSkewMs;
  }

  /** The commit-confirm deadline of the setup passed on the gateway: it rolled back, the setup is open again. */
  rollBackSetup(): void {
    const open = MockGateway.firstStart();
    this.setup = open.setup;
    this.state = open.state;
    this.loggedIn = false;
  }
}

/** The milliseconds of a Go duration (`720h`, `1h30m`, `90s`), undefined for a string that is none. */
export function goDurationMs(d: string): number | undefined {
  if (!/^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$/.test(d)) return undefined;
  const unit: Record<string, number> = { ns: 1e-6, us: 1e-3, µs: 1e-3, ms: 1, s: 1_000, m: 60_000, h: 3_600_000 };
  let ms = 0;
  for (const [, n, , u] of d.matchAll(/([0-9]+(\.[0-9]+)?)(ns|us|µs|ms|s|m|h)/g)) ms += Number(n) * unit[u];
  return ms;
}

/**
 * What the gateway refuses in POST /auth/tokens (internal/api/authapi.go `CreateToken`): an unknown field, a missing
 * name or scope, a name of more than 64 characters (code points, as the spec's maxLength counts them), a scope that
 * is none, and an `expires_in` that is no positive Go duration or one past what Go can hold (about 2562047 h).
 */
export function tokenRequestErrors(body: unknown): ValidationError[] {
  const b = (body ?? {}) as Record<string, unknown>;
  const unknown = Object.keys(b).filter((k) => !['name', 'scope', 'expires_in'].includes(k));
  if (unknown.length) return unknown.map((k) => ({ path: `/${k}`, code: 'unknown_field', message: `unknown field "${k}"` }));
  const errors: ValidationError[] = [];
  if (typeof b.name !== 'string' || b.name === '') errors.push({ path: '/name', code: 'required', message: 'name is required' });
  if (typeof b.scope !== 'string' || b.scope === '') errors.push({ path: '/scope', code: 'required', message: 'scope is required' });
  if (errors.length) return errors;
  if ([...(b.name as string)].length > 64) errors.push({ path: '/name', code: 'max_length', message: 'at most 64 characters' });
  if (!['read', 'overlays', 'full'].includes(b.scope as string)) errors.push({ path: '/scope', code: 'enum', message: 'one of read, overlays, full' });
  if (b.expires_in !== undefined && b.expires_in !== '') {
    const ms = typeof b.expires_in === 'string' ? goDurationMs(b.expires_in) : undefined;
    if (ms === undefined || ms <= 0 || ms >= 2_562_047 * 3_600_000) errors.push({ path: '/expires_in', code: 'pattern', message: 'a positive Go duration such as 720h' });
  }
  return errors;
}

/**
 * Three tokens as a lab has them (issue #169): a CI token of scope overlays used 5 minutes ago that expires in 60 days,
 * a dashboard token of scope read that was never used and never expires, and an old full token that expired yesterday.
 */
export function sampleTokens(now = Date.now()): ApiToken[] {
  const day = 86_400_000;
  return [
    { id: '70000000-0000-4000-8000-0000000000c1', name: 'old-ci', scope: 'full', created_at: new Date(now - 400 * day).toISOString(), expires_at: new Date(now - day).toISOString() },
    { id: '70000000-0000-4000-8000-0000000000c2', name: 'grafana', scope: 'read', created_at: new Date(now - 30 * day).toISOString() },
    {
      id: '70000000-0000-4000-8000-0000000000c3',
      name: 'ci-nightly',
      scope: 'overlays',
      created_at: new Date(now - 2 * day).toISOString(),
      last_used_at: new Date(now - 300_000).toISOString(),
      expires_at: new Date(now + 60 * day).toISOString(),
    },
  ];
}

/** `n` tokens of scope read, made a minute apart (a long list). */
export function manyTokens(n: number, now = Date.now()): ApiToken[] {
  return Array.from({ length: n }, (_, i) => ({
    id: `7a000000-0000-4000-8000-${String(i + 1).padStart(12, '0')}`,
    name: `bulk-${String(i + 1).padStart(3, '0')}`,
    scope: 'read' as const,
    created_at: new Date(now - (n - i) * 60_000).toISOString(),
  }));
}

/** A diagnostic that succeeded, as the gateway would answer the request (the default of MockGateway.diagnose). */
export function defaultDiagnostic(req: DiagnosticRequest, startedAt: string): DiagnosticResult {
  const base = { type: req.type, from: req.from?.probe ? 'probe:cgp-3a1f7c52' : 'gateway', ok: true, started_at: startedAt, duration_ms: 12.5 };
  switch (req.type) {
    case 'ping':
      return { ...base, ping: { sent: req.count ?? 5, received: req.count ?? 5, loss_percent: 0, rtt_min_ms: 0.4, rtt_avg_ms: 0.6, rtt_max_ms: 1.1, rtt_mdev_ms: 0.2 } };
    case 'tcp':
    case 'udp':
      return { ...base, connect: { reachable: true, rtt_ms: 1.2, detail: req.type === 'tcp' ? 'connected' : 'reply of 4 bytes' } };
    case 'dns':
      return { ...base, dns: { name: req.dns_name ?? req.host, server: '169.254.100.2:53', rcode: 'NOERROR', answers: ['203.0.113.10'], rtt_ms: 3.4 } };
    case 'http':
      return { ...base, http: { status: 200, rtt_ms: 14.2, headers: { 'Content-Type': 'text/plain', Server: 'testbed' } } };
    case 'tls':
      return { ...base, tls: tlsOf(true) };
    default:
      return {
        ...base,
        path: [
          { step: 'dns', ok: true, detail: `${req.host} is 203.0.113.10 (asked 169.254.100.2:53, 3.4 ms)` },
          { step: 'route', ok: true, detail: 'a route to 203.0.113.10 exists, the packets leave from 203.0.113.1' },
          { step: 'tcp', ok: true, detail: `connected to port ${req.port} in 1.2 ms` },
          ...(req.tls === false ? [] : [{ step: 'tls' as const, ok: true, detail: 'TLS 1.3, TLS_AES_128_GCM_SHA256' }]),
        ],
        ...(req.tls === false ? {} : { tls: tlsOf(true) }),
      };
  }
}

/** The details of a TLS handshake, with a certificate that verifies or has expired. */
export function tlsOf(verified: boolean): NonNullable<DiagnosticResult['tls']> {
  return {
    version: 'TLS 1.3',
    cipher: 'TLS_AES_128_GCM_SHA256',
    alpn: 'h2',
    verified,
    ...(verified ? {} : { verify_error: 'certificate has expired' }),
    certificates: [
      {
        subject: 'CN=broker.example.com',
        issuer: 'CN=Chaos Gateway test CA,O=Chaos Gateway',
        not_before: verified ? '2026-10-01T00:00:00Z' : '2025-07-01T00:00:00Z',
        not_after: verified ? '2027-10-01T00:00:00Z' : '2025-10-01T00:00:00Z',
        dns_names: ['broker.example.com'],
      },
    ],
  };
}

/** A probe as GET /probes lists it. */
export function sampleProbe(over: Partial<ProbeView> & { name?: string; address?: string; network?: string } = {}): ProbeView {
  const { name = 'probe-a', address = '10.10.0.77', network = '0b7c6a3e-1f2d-4c5b-9a8e-7d6c5b4a3f21', ...rest } = over;
  return {
    id: '3a1f7c52-6b0e-4d83-9c2a-1e4d5f60a7b8',
    config: { name, network },
    observed: { addresses: address ? [address] : [], macs: ['02:28:b4:ce:f6:08'], online: !!address, sources: ['probe', 'dhcp'] },
    ...rest,
  };
}

/** A measurement that matched, as the gateway would answer the request (the default of MockGateway.calibrate). */
export function defaultCalibration(req: CalibrationRequest): CalibrationResult {
  const delayed = !!req.profile;
  return {
    within_tolerance: true,
    expected: { rtt_ms: delayed ? 101 : 1, loss_percent: 0 },
    measured: { baseline_rtt_ms: 1, rtt_median_ms: delayed ? 102.3 : 1.1, rtt_p95_ms: delayed ? 104 : 1.4, loss_percent: 0, loss_ci99: [0, 0.3] },
    samples: { sent: 2000, received: 2000 },
    checks: [
      { name: 'latency', ok: true, detail: 'the median round trip is 102.30 ms against 1.00 ms unimpaired: 101.30 ms added, 100.00 ms expected (tolerance ±7.00 ms)' },
      { name: 'loss', ok: true, detail: '0 of 2000 datagrams were lost (0.00 %); 0.00 % expected' },
    ],
    detail: 'latency: ok; loss: ok',
  };
}
