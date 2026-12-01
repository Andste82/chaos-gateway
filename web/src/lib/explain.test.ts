import { describe, expect, it } from 'vitest';
import type { DeviceDns, Explanation } from '../api/generated/model';
import { explainDestinationText, explainSourceText, resolvingName } from './explain';

// The two ends of an explanation as the Explain card shows them (issue #166), as `chaosctl explain` prints them
// (internal/ctl/explain_test.go): the DNS names of the devices and the address a name of the gateway's DNS resolves to.

const CAM = 'cccccccc-1111-4111-8111-cccccccccccc';
const ESP = 'aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa';

function dns(fqdn: string, address: string, status: DeviceDns['status'] = 'resolves'): DeviceDns {
  return { name: fqdn.split('.')[0], derived: true, fqdn, address, status };
}

function explanation(e: Partial<Explanation>): Explanation {
  return { generation: 1, source: {}, access: { verdict: 'allow', layer: 'access_matrix' }, faults: [], ...e };
}

describe('the ends of an explanation (#166)', () => {
  it('names a device by its DNS name only while the gateway answers the name with its address', () => {
    expect(resolvingName(dns('cam.iot.internal', '10.10.0.11'))).toBe('cam.iot.internal');
    expect(resolvingName(dns('cam.iot.internal', '10.10.0.11', 'taken'))).toBe('');
    expect(resolvingName({ derived: true, status: 'no_domain' })).toBe('');
    expect(resolvingName(undefined)).toBe('');
  });

  it('shows the source device with its address, its network and its DNS name', () => {
    const e = explanation({
      source: { ip: '10.10.0.11', device: { id: CAM, name: 'Kamera_Flur_1', dns: dns('kamera-flur-1.iot.internal', '10.10.0.11') }, network: { name: 'IoT' } },
    });
    expect(explainSourceText(e)).toBe('Kamera_Flur_1 (10.10.0.11, network IoT, kamera-flur-1.iot.internal)');
    // a device without a resolving name, an address without a device
    expect(explainSourceText(explanation({ source: { ip: '10.10.0.11', device: { id: CAM, name: 'Kamera_Flur_1', dns: { derived: true, status: 'no_domain' } } } }))).toBe(
      'Kamera_Flur_1 (10.10.0.11)',
    );
    expect(explainSourceText(explanation({ source: { ip: '198.51.100.7' } }))).toBe('198.51.100.7');
  });

  it('shows the address a name of a zone resolves to and the device that owns it', () => {
    const e = explanation({
      destination: { hostname: 'esp32-42.iot.internal', resolved: ['10.10.0.31'], device: { id: ESP, name: 'esp32-42', dns: dns('esp32-42.iot.internal', '10.10.0.31') } },
    });
    // the device's name is what was asked: it is not repeated
    expect(explainDestinationText(e, 'esp32-42.iot.internal')).toBe('esp32-42.iot.internal (10.10.0.31, device esp32-42)');
  });

  it('shows the DNS name of the device that owns an address that was asked', () => {
    const e = explanation({ destination: { ip: '10.10.0.31', device: { id: ESP, name: 'esp32-42', dns: dns('esp32-42.iot.internal', '10.10.0.31') } } });
    expect(explainDestinationText(e, '10.10.0.31')).toBe('10.10.0.31 (device esp32-42, esp32-42.iot.internal)');
  });

  it('says that a name of a zone without an address has none, instead of showing it like a name that goes upstream', () => {
    const e = explanation({ destination: { hostname: 'unknown.iot.internal', resolved: [] } });
    expect(explainDestinationText(e, 'unknown.iot.internal')).toBe("unknown.iot.internal (no address in the gateway's DNS)");
    expect(explainDestinationText(explanation({ destination: { hostname: 'broker.example.com' } }), 'broker.example.com')).toBe('broker.example.com');
    expect(explainDestinationText(explanation({}), '203.0.113.10')).toBe('203.0.113.10');
  });
});
