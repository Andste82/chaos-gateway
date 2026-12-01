// The API tokens screen (issue #169): the pure helpers of the list. The gateway lists its tokens oldest first and
// never with their value; the screen shows them newest first, so a token just made is at the top, and marks an
// expired one against the gateway's clock with the server's own rule (a token is expired when `!now.Before(exp)`).
import { API_BASE } from '../api/fetcher';
import type { ApiToken, ApiTokenCreate, TokenScope } from '../api/generated/model';
import { shellQuote } from '../stores/apiPanel';

/** The tokens newest first; tokens made in the same instant keep a stable order by their id. */
export function sortTokens(tokens: readonly ApiToken[]): ApiToken[] {
  return [...tokens].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || (a.id < b.id ? 1 : a.id > b.id ? -1 : 0));
}

const pad = (n: number) => String(n).padStart(2, '0');

/** `YYYY-MM-DD HH:MM` in the browser's time zone, "—" for a time stamp that is none. */
export function formatStamp(iso: string | undefined): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** The first 8 characters of a token's id: names may repeat (the gateway has no 409 for tokens), the id tells them apart. */
export function shortId(id: string): string {
  return id.slice(0, 8);
}

export interface ExpiryState {
  kind: 'never' | 'active' | 'expired';
  /** "never", "in 29 d" or "Expired". */
  text: string;
  /** When it expires (or expired), `YYYY-MM-DD HH:MM`; absent for a token without an expiry. */
  date?: string;
}

/**
 * Whether a token expires and when, against `now` (the gateway's clock, `useNow()`). Like the server, a token is
 * expired from the instant of its `expires_at` on, not only after it.
 */
export function expiryState(t: Pick<ApiToken, 'expires_at'>, now: Date): ExpiryState {
  if (!t.expires_at) return { kind: 'never', text: 'never' };
  const at = Date.parse(t.expires_at);
  const date = formatStamp(t.expires_at);
  const left = at - now.getTime();
  if (!(left > 0)) return { kind: 'expired', text: 'Expired', date };
  return { kind: 'active', text: `in ${formatLeft(left)}`, date };
}

/** "45 s", "12 min", "5 h", "29 d": the largest unit that fits, rounded down, so a token is never shown as living longer. */
function formatLeft(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min`;
  if (s < 86400) return `${Math.floor(s / 3600)} h`;
  return `${Math.floor(s / 86400)} d`;
}

// ---- the form of "New token"

/** The expiry choices: three presets, Never (no `expires_in` at all) and a custom duration in days or hours. */
export type TokenExpiry = '30d' | '90d' | '1y' | 'never' | 'custom';

export interface TokenForm {
  name: string;
  scope: TokenScope;
  expiry: TokenExpiry;
  /** The custom duration as typed, like `14d` or `12h`; read only when `expiry` is `custom`. */
  custom: string;
}

/** A field a message stands under: `expiry` is the choice, `custom` the custom duration's text field. */
export type TokenField = 'name' | 'scope' | 'expiry' | 'custom';

/**
 * The expiry choices of the form. 90 days is the default: a token that expires is the safer choice, and 90 days is
 * long enough for a CI secret. A year counts 365 days.
 */
export const EXPIRY_PRESETS: readonly { value: TokenExpiry; label: string; hours?: number }[] = [
  { value: '30d', label: '30 days', hours: 720 },
  { value: '90d', label: '90 days', hours: 2160 },
  { value: '1y', label: '1 year', hours: 8760 },
  { value: 'never', label: 'Never' },
  { value: 'custom', label: 'Custom' },
];

/** A fresh form: the scope overlays (what CI needs, the issue's main use) and 90 days. */
export function emptyTokenForm(): TokenForm {
  return { name: '', scope: 'overlays', expiry: '90d', custom: '' };
}

/** The longest custom expiry, 3650 days: far from Go's ParseDuration overflow (about 2562047 h), shared with chaosctl. */
export const MAX_EXPIRY_HOURS = 87_600;

/**
 * A custom expiry as typed: whole days or hours (`14d`, `12h`, ` 7D `), from 1 hour to 3650 days. Hours are fine
 * enough for a token, and the API knows no unit above `h`, so days become hours here.
 */
export function parseExpiry(text: string): { hours: number } | { error: string } {
  const m = /^\s*(\d+)\s*([dh])\s*$/i.exec(text);
  if (!m) return { error: 'Like 14d or 12h' };
  const n = Number(m[1]);
  const hours = m[2]!.toLowerCase() === 'd' ? n * 24 : n;
  if (hours < 1) return { error: 'At least 1 hour' };
  if (hours > MAX_EXPIRY_HOURS) return { error: 'At most 3650 days' };
  return { hours };
}

/** The hours the form's expiry stands for; undefined for Never and for a custom duration that is none. */
function expiryHours(f: TokenForm): number | undefined {
  if (f.expiry === 'never') return undefined;
  if (f.expiry === 'custom') {
    const p = parseExpiry(f.custom);
    return 'hours' in p ? p.hours : undefined;
  }
  return EXPIRY_PRESETS.find((p) => p.value === f.expiry)?.hours;
}

/** The longest name, in characters (code points, as the spec's maxLength counts them), not in bytes. */
export const MAX_TOKEN_NAME = 64;

/**
 * How long a create waits before the dialog gives it up while the app is offline: the app is offline from the first
 * failed request of any kind, and a create the gateway answers within this time keeps its value through such a stray
 * failure. A create is a random value, a hash and a save on the gateway, well under a second.
 */
export const OFFLINE_GRACE_MS = 5_000;

/** What keeps the form from being sent, by field. */
export function tokenErrors(f: TokenForm): Partial<Record<TokenField, string>> {
  const out: Partial<Record<TokenField, string>> = {};
  const name = f.name.trim();
  if (name === '') out.name = 'A name is required';
  else if ([...name].length > MAX_TOKEN_NAME) out.name = 'At most 64 characters';
  if (!(['read', 'overlays', 'full'] as string[]).includes(f.scope)) out.scope = 'Choose a scope';
  if (f.expiry === 'custom') {
    const p = parseExpiry(f.custom);
    if ('error' in p) out.custom = p.error;
  }
  return out;
}

/** The request of the form: the name trimmed, and `expires_in` left out for Never (never sent as ""). */
export function formToTokenRequest(f: TokenForm): ApiTokenCreate {
  const hours = expiryHours(f);
  return { name: f.name.trim(), scope: f.scope, ...(hours !== undefined ? { expires_in: `${hours}h` } : {}) };
}

/** The field a problem of the gateway's 422 belongs to, by its JSON pointer; undefined for any other path. */
export function tokenFieldOf(path: string | undefined): TokenField | undefined {
  switch (path) {
    case '/name':
      return 'name';
    case '/scope':
      return 'scope';
    case '/expires_in':
      return 'expiry';
    default:
      return undefined;
  }
}

/**
 * What the gateway will set, from `now` (the gateway's clock): "Expires about 2027-03-01 10:22 (gateway time)", the
 * Never sentence, or "" while a custom duration is none. "About": the gateway counts from when it gets the request.
 */
export function expiryPreview(f: TokenForm, now: Date): string {
  if (f.expiry === 'never') return 'Never expires; revoke it when it is no longer needed.';
  const hours = expiryHours(f);
  if (hours === undefined) return '';
  return `Expires about ${formatStamp(new Date(now.getTime() + hours * 3_600_000).toISOString())} (gateway time)`;
}

/** What each scope allows, in a line, and the warning shown while it is chosen (none for read). */
export const SCOPE_TEXT: Record<TokenScope, { line: string; warning?: string }> = {
  // a read includes the download of a capture not marked sensitive (only those and key logs need full): said here, as
  // the overlays warning names downloads and would otherwise suggest read cannot make them
  read: { line: 'Dashboards and monitoring: every read, the event stream and explain, including the download of captures not marked sensitive; changes nothing.' },
  overlays: {
    line: 'CI jobs and tests: faults, profiles, runs, captures and diagnostics; not the configuration.',
    warning:
      'Not tied to one device: it can impair any target, run diagnostics to any address and record and download the traffic of any device. Treat it as a lab-wide credential.',
  },
  full: {
    line: 'Everything you can do: the configuration, tokens, the certificate, WireGuard key exports.',
    warning:
      'A full token can do everything the admin can, including making more tokens and exporting WireGuard keys. Give CI the scope overlays unless it changes the configuration.',
  },
};

// ---- the one-time display

/**
 * The lines the dialog offers to copy with a token just made: the variables chaosctl reads (with the pinned
 * fingerprint of the gateway's own self-signed certificate, which chaosctl does not trust otherwise) and a curl line
 * that checks the token. The curl line names the variables, so the value is in the shell once (the export line) and
 * never on a command line `ps` shows. The Go test TestTheChaosctlLineOfTheTokenDialogRunsAsWritten runs the same
 * literal format through a shell and real chaosctl.
 */
export function tokenSnippets(value: string, origin: string, fingerprint?: string): { env: string; curl: string } {
  const env = [`export CHAOSGW_URL=${shellQuote(origin)}`, `CHAOSGW_TOKEN=${shellQuote(value)}`];
  if (fingerprint) env.push(`CHAOSGW_FINGERPRINT=${shellQuote(fingerprint)}`);
  return {
    env: env.join(' '),
    curl: `curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL${API_BASE}/auth/session"`,
  };
}

export type TokenHint = 'http' | 'tls' | 'url' | 'secret';

/** The hints under the lines, by the page's origin and whether the export line pins a fingerprint. */
export function tokenHints(origin: string, hasFingerprint: boolean): { id: TokenHint; text: string }[] {
  const out: { id: TokenHint; text: string }[] = [];
  const protocol = new URL(origin).protocol;
  if (protocol === 'http:') {
    out.push({ id: 'http', text: 'This page uses plain HTTP: the token travels unencrypted. Prefer the https address with the fingerprint.' });
  } else if (hasFingerprint) {
    out.push({ id: 'tls', text: "curl needs --cacert with the gateway's certificate, or -k in a lab where you accept the risk." });
  } else {
    out.push({
      id: 'tls',
      text: 'If chaosctl does not trust this certificate, add --ca-cert FILE or CHAOSGW_FINGERPRINT (chaosctl certificate show); curl needs --cacert.',
    });
  }
  out.push({ id: 'url', text: 'CHAOSGW_URL is the address this browser used; a CI runner on another network may need another one.' });
  out.push({
    id: 'secret',
    text:
      "Keep it in your CI system's secret store. A line pasted into an interactive shell goes into its history (bash skips a line that starts with a space when HISTCONTROL=ignorespace). " +
      'On a shared machine put the token in a file and use CHAOSGW_TOKEN_FILE instead of CHAOSGW_TOKEN, not next to it: the variable wins over the file.',
  });
  return out;
}
