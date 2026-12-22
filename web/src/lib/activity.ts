// The Activity screen (issue #180) and the recent events of the overview: what an audit entry says in words, who it
// names, and the filters of GET /audit as they stand in the address.
import type { Actor, AuditEntry, ListAuditParams } from '../api/generated/model';

/** The action families of the filter, in the order of the select: the part of an action before its dot. */
export const actionFamilies: { value: string; label: string }[] = [
  { value: 'revision', label: 'Revisions' },
  { value: 'overlay', label: 'Overlays' },
  { value: 'run', label: 'Runs' },
  { value: 'capture', label: 'Captures' },
  { value: 'diagnostic', label: 'Diagnostics' },
  { value: 'probe', label: 'Probes' },
  { value: 'auth', label: 'Logins and password' },
  { value: 'token', label: 'API tokens' },
  { value: 'wireguard', label: 'WireGuard keys' },
  { value: 'certificate', label: 'HTTPS certificate' },
  { value: 'tls', label: 'Test CA' },
  { value: 'service', label: 'Service and safe mode' },
  { value: 'setup', label: 'Setup' },
  { value: 'audit', label: 'Audit exports' },
];

/** The kinds of object an entry names, for the object filter. */
export const objectKinds: { value: string; label: string }[] = [
  { value: 'revision', label: 'Revision' },
  { value: 'overlay', label: 'Overlay' },
  { value: 'run', label: 'Run' },
  { value: 'capture', label: 'Capture' },
  { value: 'device', label: 'Device' },
  { value: 'network', label: 'Network' },
  { value: 'client', label: 'WireGuard client' },
  { value: 'probe', label: 'Probe' },
  { value: 'token', label: 'API token' },
  { value: 'session', label: 'Session' },
  { value: 'certificate', label: 'HTTPS certificate' },
  { value: 'tls_ca', label: 'Test CA' },
];

/** Every action the gateway records, in words; an action this build does not know is shown by its id. */
const actionTexts: Record<string, string> = {
  'auth.login': 'Logged in',
  'auth.login_failed': 'Failed to log in',
  'auth.logout': 'Logged out',
  'auth.password_change': 'Changed the password',
  'auth.password_reset': 'Reset the password on the host',
  'setup.complete': 'Completed the setup',
  'token.create': 'Created an API token',
  'token.delete': 'Revoked an API token',
  'revision.create': 'Created a revision',
  'revision.apply': 'Applied a revision',
  'revision.apply_failed': 'Failed to apply a revision',
  'revision.confirm': 'Confirmed a revision',
  'revision.discard': 'Discarded a revision',
  'revision.rollback': 'Rolled back',
  'revision.rolled_back': 'Rolled back an unconfirmed revision',
  'revision.export_secrets': 'Exported a revision with its secrets',
  'overlay.create': 'Added an overlay',
  'overlay.replace': 'Replaced an overlay',
  'overlay.delete': 'Removed an overlay',
  'overlay.reset': 'Reset the overlays',
  'overlay.apply_failed': 'Failed to apply an overlay',
  'overlay.renew': 'Renewed the lease of an overlay',
  'run.create': 'Started a run',
  'run.abort': 'Aborted a run',
  'run.renew': 'Renewed the lease of a run',
  'capture.start': 'Started a capture',
  'capture.stop': 'Stopped a capture',
  'capture.delete': 'Deleted a capture',
  'capture.download_secret': 'Downloaded the secrets of a capture',
  'diagnostic.run': 'Ran a diagnostic',
  'probe.calibrate': 'Calibrated a probe',
  'certificate.install': 'Installed an HTTPS certificate',
  'certificate.reset': 'Went back to the self-signed certificate',
  'tls.ca_regenerate': 'Regenerated the test CA',
  'wireguard.export': 'Exported a WireGuard configuration',
  'wireguard.private_key_consumed': 'Handed out a WireGuard private key',
  'wireguard.private_key_delete': 'Deleted a WireGuard private key',
  'service.start': 'The gateway started',
  'service.stop': 'The gateway stopped',
  'service.safe_mode': 'The gateway went into safe mode',
  'service.safe_mode_ended': 'Safe mode ended',
  'audit.export': 'Exported the audit log',
};

/** An action in words: "Applied a revision"; an unknown one by its id with spaces ("foo bar"). */
export function actionText(action: string): string {
  return actionTexts[action] ?? action.replace(/[._]/g, ' ');
}

/** Whether this build knows the action (the vitest of the list against the gateway's actions uses it). */
export function knownAction(action: string): boolean {
  return action in actionTexts;
}

const failures = new Set(['auth.login_failed', 'revision.apply_failed', 'overlay.apply_failed', 'revision.rolled_back', 'service.safe_mode']);
const secrets = new Set(['revision.export_secrets', 'capture.download_secret', 'wireguard.export', 'wireguard.private_key_consumed']);

/** How an entry is shown: a failure in the colour of a block, a download of secrets in the colour of a fault, as the overview does. */
export function actionTone(action: string): 'normal' | 'fault' | 'block' {
  if (failures.has(action)) return 'block';
  if (secrets.has(action)) return 'fault';
  return 'normal';
}

/** The first 8 characters of an id: how the API tokens page and chaosctl name a token. */
export function shortId(id: string): string {
  return id.length > 8 ? id.slice(0, 8) : id;
}

/** Who acted, in words: "admin", "token nightly (7c1e2a3b)", "run 3f2a9c01", "system". */
export function actorText(a: Actor): string {
  switch (a.type) {
    case 'user':
      return a.name || a.id;
    case 'token':
      return a.name ? `token ${a.name} (${shortId(a.id)})` : `token ${shortId(a.id)}`;
    case 'run':
      return a.name ? `run ${a.name} (${shortId(a.id)})` : `run ${shortId(a.id)}`;
    default:
      return a.id === 'system' ? 'system' : `system (${a.id})`;
  }
}

/** The page of an actor: a run has one. */
export function actorLink(a: Actor): string | undefined {
  return a.type === 'run' ? `/runs/${a.id}` : undefined;
}

/** The object of an entry in words: its kind and its name, or its id. */
export function objectText(e: AuditEntry): string {
  const o = e.object;
  if (!o?.kind) return '';
  const kind = objectKinds.find((k) => k.value === o.kind)?.label ?? o.kind.replace(/_/g, ' ');
  const name = o.name || (o.id && o.kind !== 'revision' ? shortIdIfUuid(o.id) : o.id);
  return name ? `${kind} ${name}` : kind;
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function shortIdIfUuid(id: string): string {
  return uuid.test(id) ? shortId(id) : id;
}

/** The filters of the screen, as the address keeps them (?action=&actor=&actor_type=&via=&object_kind=&object_id=&revision=&since=). */
export interface AuditFilters {
  action: string;
  actor: string;
  actorType: string;
  via: string;
  objectKind: string;
  objectId: string;
  revision: string;
  /** A span back from now: '', '1h', '24h', '7d', '30d'. */
  since: string;
}

export const sinceChoices: { value: string; label: string; ms: number }[] = [
  { value: '1h', label: 'Last hour', ms: 3_600_000 },
  { value: '24h', label: 'Last 24 hours', ms: 86_400_000 },
  { value: '7d', label: 'Last 7 days', ms: 7 * 86_400_000 },
  { value: '30d', label: 'Last 30 days', ms: 30 * 86_400_000 },
];

export function noAuditFilters(): AuditFilters {
  return { action: '', actor: '', actorType: '', via: '', objectKind: '', objectId: '', revision: '', since: '' };
}

const actorTypes = ['user', 'token', 'run', 'system'];
const vias = ['ui', 'api', 'cli', 'system'];
const actionPattern = /^[a-z_]+(\.[a-z_]+)?$/;

/** The filters of an address; a value the gateway would refuse is left out instead of failing the page. */
export function auditFiltersOf(query: Record<string, unknown>): AuditFilters {
  const q = (k: string) => (typeof query[k] === 'string' ? (query[k] as string).trim() : '');
  const f = noAuditFilters();
  f.action = actionPattern.test(q('action')) ? q('action') : '';
  f.actor = q('actor').slice(0, 128);
  f.actorType = actorTypes.includes(q('actor_type')) ? q('actor_type') : '';
  f.via = vias.includes(q('via')) ? q('via') : '';
  f.objectKind = q('object_kind').slice(0, 64);
  f.objectId = f.objectKind ? q('object_id').slice(0, 128) : '';
  f.revision = /^[1-9][0-9]{0,15}$/.test(q('revision')) ? q('revision') : '';
  f.since = sinceChoices.some((c) => c.value === q('since')) ? q('since') : '';
  return f;
}

/** The address of the filters: only those that are set. */
export function auditQueryOf(f: AuditFilters): Record<string, string> {
  const out: Record<string, string> = {};
  if (f.action) out.action = f.action;
  if (f.actor.trim()) out.actor = f.actor.trim();
  if (f.actorType) out.actor_type = f.actorType;
  if (f.via) out.via = f.via;
  if (f.objectKind) out.object_kind = f.objectKind;
  if (f.objectKind && f.objectId.trim()) out.object_id = f.objectId.trim();
  if (f.revision) out.revision = f.revision;
  if (f.since) out.since = f.since;
  return out;
}

export function auditFiltered(f: AuditFilters): boolean {
  return Object.keys(auditQueryOf(f)).length > 0;
}

/** The parameters of GET /audit and GET /audit/export for the filters; `since` is counted back from now. */
export function auditParams(f: AuditFilters, now: Date = new Date()): ListAuditParams {
  const p: ListAuditParams = {};
  if (f.action) p.action = f.action;
  if (f.actor.trim()) p.actor = f.actor.trim();
  if (f.actorType) p.actor_type = f.actorType as ListAuditParams['actor_type'];
  if (f.via) p.via = f.via as ListAuditParams['via'];
  if (f.objectKind) p.object_kind = f.objectKind;
  if (f.objectKind && f.objectId.trim()) p.object_id = f.objectId.trim();
  if (f.revision) p.revision = Number(f.revision);
  const span = sinceChoices.find((c) => c.value === f.since);
  if (span) p.since = new Date(now.getTime() - span.ms).toISOString();
  return p;
}

/** The address of the export of the filtered log (a download: the session cookie goes with it). */
export function auditExportUrl(f: AuditFilters, now: Date = new Date()): string {
  const q = new URLSearchParams(Object.entries(auditParams(f, now)).map(([k, v]) => [k, String(v)])).toString();
  return `/api/v1/audit/export${q ? `?${q}` : ''}`;
}

/** The address of the Activity screen with these filters: where an entry's revision or object leads. */
export function activityLink(query: Record<string, string>): string {
  const q = new URLSearchParams(query).toString();
  return `/activity${q ? `?${q}` : ''}`;
}

const pad = (n: number) => n.toString().padStart(2, '0');

/** A time stamp in the browser's time zone: "2026-12-22 14:03:12". */
export function formatStamp(at: Date | string): string {
  const d = typeof at === 'string' ? new Date(at) : at;
  if (Number.isNaN(d.getTime())) return '—';
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
