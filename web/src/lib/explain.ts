// The two ends of an explanation (`GET /explain`, plan §2.17) as the Explain card shows them, the same way `chaosctl
// explain` prints them (internal/ctl/explain.go): the source device with its address, network and DNS name, and the
// destination as asked with what the gateway knows about it, the addresses a name of its own DNS resolves to and the
// device that owns the address with that device's DNS name (issue #166). Without them a verdict for a name would not
// say which address it was judged against.
import type { DeviceDns, Explanation } from '../api/generated/model';

/** The FQDN of a device's DNS name while the gateway's DNS answers it with the device's address, else ''. */
export function resolvingName(d: DeviceDns | undefined): string {
  return d?.status === 'resolves' && d.fqdn ? d.fqdn : '';
}

/** The source: the device (else its address), with its address, its network and its DNS name in brackets. */
export function explainSourceText(e: Explanation): string {
  const s = e.source;
  const name = s.device?.name || s.ip || '-';
  const detail: string[] = [];
  if (s.ip && name !== s.ip) detail.push(s.ip);
  if (s.network?.name) detail.push(`network ${s.network.name}`);
  const fqdn = resolvingName(s.device?.dns);
  if (fqdn) detail.push(fqdn);
  return detail.length ? `${name} (${detail.join(', ')})` : name;
}

/**
 * The destination as asked (`asked` when the explanation does not repeat it), with the addresses a name resolves to and
 * the device that owns the address, with that device's DNS name unless it is what was asked. A name of a zone of the
 * gateway's DNS that has no address there (an empty `resolved`) says so: the gateway answers it itself, NXDOMAIN or
 * NODATA, and nothing goes upstream; the access reason says which.
 */
export function explainDestinationText(e: Explanation, asked: string): string {
  const d = e.destination;
  const dst = d?.hostname || d?.ip || asked;
  if (!d) return dst;
  if (d.resolved && d.resolved.length === 0) return `${dst} (no address in the gateway's DNS)`;
  const detail: string[] = [...(d.resolved ?? [])];
  if (d.device) {
    detail.push(`device ${d.device.name || d.device.id}`);
    const fqdn = resolvingName(d.device.dns);
    if (fqdn && fqdn.toLowerCase() !== dst.replace(/\.$/, '').toLowerCase()) detail.push(fqdn);
  }
  return detail.length ? `${dst} (${detail.join(', ')})` : dst;
}
