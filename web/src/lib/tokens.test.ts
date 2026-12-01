import { describe, expect, it } from 'vitest';
import type { ApiToken } from '../api/generated/model';
import {
  EXPIRY_PRESETS,
  SCOPE_TEXT,
  emptyTokenForm,
  expiryPreview,
  expiryState,
  formToTokenRequest,
  formatStamp,
  parseExpiry,
  shortId,
  sortTokens,
  tokenErrors,
  tokenFieldOf,
  tokenHints,
  tokenSnippets,
  type TokenForm,
} from './tokens';
import { formatAgo } from './format';

// Issue #169: the pure helpers of the API tokens screen.

const tok = (over: Partial<ApiToken> = {}): ApiToken => ({
  id: '70000000-0000-4000-8000-000000000001',
  name: 'ci-nightly',
  scope: 'overlays',
  created_at: '2026-12-01T10:00:00Z',
  ...over,
});

describe('token list', () => {
  it('lists the tokens newest first, so a token just made is at the top, and keeps the order of the input untouched', () => {
    const input = [
      tok({ id: 'a', name: 'oldest', created_at: '2026-01-01T00:00:00Z' }),
      tok({ id: 'b', name: 'newest', created_at: '2026-12-01T00:00:00Z' }),
      tok({ id: 'c', name: 'middle', created_at: '2026-06-01T00:00:00Z' }),
    ];
    expect(sortTokens(input).map((t) => t.name)).toEqual(['newest', 'middle', 'oldest']);
    expect(input.map((t) => t.name)).toEqual(['oldest', 'newest', 'middle']);
  });

  it('orders tokens made in the same instant by their id, so the list does not jump between two reads', () => {
    const same = '2026-12-01T00:00:00Z';
    const a = tok({ id: '1', name: 'one', created_at: same });
    const b = tok({ id: '2', name: 'two', created_at: same });
    expect(sortTokens([a, b]).map((t) => t.name)).toEqual(sortTokens([b, a]).map((t) => t.name));
  });

  it('says never for a token without expires_at', () => {
    expect(expiryState(tok(), new Date('2026-12-01T10:00:00Z'))).toEqual({ kind: 'never', text: 'never' });
  });

  it('counts the time left of an active token in the largest unit that fits, rounded down, with the date', () => {
    const now = new Date('2026-12-01T10:00:00Z');
    const in29 = expiryState(tok({ expires_at: '2026-12-30T22:00:00Z' }), now);
    expect(in29).toMatchObject({ kind: 'active', text: 'in 29 d' });
    expect(in29.date).toBe(formatStamp('2026-12-30T22:00:00Z'));
    expect(expiryState(tok({ expires_at: '2026-12-01T15:59:00Z' }), now).text).toBe('in 5 h');
    expect(expiryState(tok({ expires_at: '2026-12-01T10:12:30Z' }), now).text).toBe('in 12 min');
    expect(expiryState(tok({ expires_at: '2026-12-01T10:00:45Z' }), now).text).toBe('in 45 s');
  });

  it("marks a token expired at exactly its expires_at and after it, the server's !now.Before(expires_at)", () => {
    const at = '2026-12-01T10:00:00Z';
    expect(expiryState(tok({ expires_at: at }), new Date(Date.parse(at) - 1))).toMatchObject({ kind: 'active' });
    expect(expiryState(tok({ expires_at: at }), new Date(at))).toEqual({ kind: 'expired', text: 'Expired', date: formatStamp(at) });
    expect(expiryState(tok({ expires_at: at }), new Date(Date.parse(at) + 86_400_000))).toMatchObject({ kind: 'expired', text: 'Expired' });
  });

  it('says never for the last use of a token that was not used since the gateway started', () => {
    expect(formatAgo(tok().last_used_at, new Date())).toBe('never');
  });

  it('formats a time stamp as YYYY-MM-DD HH:MM in the local time zone and a missing one as a dash', () => {
    const d = new Date(2026, 2, 4, 7, 5, 59);
    expect(formatStamp(d.toISOString())).toBe('2026-03-04 07:05');
    expect(formatStamp(undefined)).toBe('—');
    expect(formatStamp('not a time')).toBe('—');
  });

  it('shortens an id to its first 8 characters, which tell tokens of the same name apart', () => {
    expect(shortId('70000000-0000-4000-8000-000000000001')).toBe('70000000');
  });
});

const form = (over: Partial<TokenForm> = {}): TokenForm => ({ ...emptyTokenForm(), name: 'ci-nightly', ...over });

describe('token form', () => {
  it('starts with the scope overlays and 90 days, the scope CI needs and an expiry that is the safer choice', () => {
    expect(emptyTokenForm()).toEqual({ name: '', scope: 'overlays', expiry: '90d', custom: '' });
    expect(formToTokenRequest(form())).toEqual({ name: 'ci-nightly', scope: 'overlays', expires_in: '2160h' });
  });

  it('requires a name, counts one of only spaces as empty and sends the name trimmed', () => {
    expect(tokenErrors(form({ name: '' })).name).toBe('A name is required');
    expect(tokenErrors(form({ name: '   ' })).name).toBe('A name is required');
    expect(tokenErrors(form({ name: '  grafana ' }))).toEqual({});
    expect(formToTokenRequest(form({ name: '  grafana ' })).name).toBe('grafana');
  });

  it('lets 64 characters pass and refuses 65, counted in characters, not bytes: 64 umlauts (128 bytes) and 64 emoji pass', () => {
    expect(tokenErrors(form({ name: 'a'.repeat(64) })).name).toBeUndefined();
    expect(tokenErrors(form({ name: 'a'.repeat(65) })).name).toBe('At most 64 characters');
    expect(new TextEncoder().encode('ä'.repeat(64)).length).toBe(128);
    expect(tokenErrors(form({ name: 'ä'.repeat(64) })).name).toBeUndefined();
    expect(tokenErrors(form({ name: 'ä'.repeat(65) })).name).toBe('At most 64 characters');
    expect(tokenErrors(form({ name: '🔑'.repeat(64) })).name).toBeUndefined();
    expect(tokenErrors(form({ name: '🔑'.repeat(65) })).name).toBe('At most 64 characters');
    // the spaces around a name do not count
    expect(tokenErrors(form({ name: ` ${'a'.repeat(64)} ` })).name).toBeUndefined();
  });

  it('sends 720h, 2160h and 8760h for the presets, and no expires_in at all for Never (the key is absent, not "")', () => {
    expect(formToTokenRequest(form({ expiry: '30d' })).expires_in).toBe('720h');
    expect(formToTokenRequest(form({ expiry: '90d' })).expires_in).toBe('2160h');
    expect(formToTokenRequest(form({ expiry: '1y' })).expires_in).toBe('8760h');
    const never = formToTokenRequest(form({ expiry: 'never' }));
    expect(never).toEqual({ name: 'ci-nightly', scope: 'overlays' });
    expect('expires_in' in never).toBe(false);
    expect(EXPIRY_PRESETS.map((p) => p.label)).toEqual(['30 days', '90 days', '1 year', 'Never', 'Custom']);
  });

  it('turns a custom duration in days or hours into hours, and refuses one that is none, is zero or is above 3650 days', () => {
    expect(parseExpiry('14d')).toEqual({ hours: 336 });
    expect(parseExpiry('12h')).toEqual({ hours: 12 });
    expect(parseExpiry(' 7D ')).toEqual({ hours: 168 });
    expect(parseExpiry('3650d')).toEqual({ hours: 87_600 });
    expect(parseExpiry('87600h')).toEqual({ hours: 87_600 });
    for (const bad of ['-1d', '1.5d', '14', '14w', 'soon', '', '1d12h']) expect(parseExpiry(bad), bad).toEqual({ error: 'Like 14d or 12h' });
    expect(parseExpiry('0d')).toEqual({ error: 'At least 1 hour' });
    expect(parseExpiry('0h')).toEqual({ error: 'At least 1 hour' });
    expect(parseExpiry('3651d')).toEqual({ error: 'At most 3650 days' });
    expect(parseExpiry('87601h')).toEqual({ error: 'At most 3650 days' });
    expect(parseExpiry('99999999999999999999d')).toEqual({ error: 'At most 3650 days' });

    expect(formToTokenRequest(form({ expiry: 'custom', custom: '14d' })).expires_in).toBe('336h');
    expect(tokenErrors(form({ expiry: 'custom', custom: 'soon' }))).toEqual({ custom: 'Like 14d or 12h' });
    // the custom text counts only while Custom is chosen
    expect(tokenErrors(form({ expiry: '30d', custom: 'soon' }))).toEqual({});
  });

  it("maps the gateway's 422 paths to their fields, and any other path to none", () => {
    expect(tokenFieldOf('/name')).toBe('name');
    expect(tokenFieldOf('/scope')).toBe('scope');
    expect(tokenFieldOf('/expires_in')).toBe('expiry');
    expect(tokenFieldOf('/colour')).toBeUndefined();
    expect(tokenFieldOf(undefined)).toBeUndefined();
  });

  it("says when the token will expire, counted from the gateway's now, or that it never does", () => {
    const now = new Date('2026-12-01T10:22:00Z');
    expect(expiryPreview(form(), now)).toBe(`Expires about ${formatStamp('2027-03-01T10:22:00Z')} (gateway time)`);
    expect(expiryPreview(form({ expiry: 'custom', custom: '12h' }), now)).toBe(`Expires about ${formatStamp('2026-12-01T22:22:00Z')} (gateway time)`);
    expect(expiryPreview(form({ expiry: 'never' }), now)).toBe('Never expires; revoke it when it is no longer needed.');
    expect(expiryPreview(form({ expiry: 'custom', custom: 'soon' }), now)).toBe('');
  });

  it('explains every scope in a line and warns for overlays and full, not for read', () => {
    expect(SCOPE_TEXT.read.warning).toBeUndefined();
    // read downloads the captures not marked sensitive (GET /captures/{id}/download needs read): its line says so, as
    // the overlays warning names downloads and would otherwise suggest a dashboard token cannot make them
    expect(SCOPE_TEXT.read.line).toContain('including the download of captures not marked sensitive');
    expect(SCOPE_TEXT.overlays.warning).toContain('Treat it as a lab-wide credential.');
    expect(SCOPE_TEXT.full.warning).toContain('Give CI the scope overlays unless it changes the configuration.');
    for (const s of ['read', 'overlays', 'full'] as const) expect(SCOPE_TEXT[s].line).not.toBe('');
  });
});

describe('token snippets', () => {
  it('sets the variables chaosctl reads in exactly this line (TestTheChaosctlLineOfTheTokenDialogRunsAsWritten runs the same format)', () => {
    expect(tokenSnippets('cgw_X', 'http://127.0.0.1:1').env).toBe("export CHAOSGW_URL='http://127.0.0.1:1' CHAOSGW_TOKEN='cgw_X'");
  });

  it('pins the fingerprint in the line only when one is given', () => {
    const fp = '3f'.repeat(32);
    expect(tokenSnippets('cgw_X', 'https://gw.lab:8443', fp).env).toBe(`export CHAOSGW_URL='https://gw.lab:8443' CHAOSGW_TOKEN='cgw_X' CHAOSGW_FINGERPRINT='${fp}'`);
    expect(tokenSnippets('cgw_X', 'https://gw.lab:8443').env).not.toContain('CHAOSGW_FINGERPRINT');
  });

  it('checks the token with curl through the variables, so the value is not on its command line', () => {
    const { curl } = tokenSnippets('cgw_secret', 'http://127.0.0.1:1');
    expect(curl).toBe('curl -H "Authorization: Bearer $CHAOSGW_TOKEN" "$CHAOSGW_URL/api/v1/auth/session"');
    expect(curl).not.toContain('cgw_');
  });

  it('quotes a value with an apostrophe safely for a POSIX shell', () => {
    expect(tokenSnippets("cgw_a'b", 'http://h').env).toBe(`export CHAOSGW_URL='http://h' CHAOSGW_TOKEN='cgw_a'\\''b'`);
  });

  it('gives the plain-HTTP hint over http, the curl hint over https with a fingerprint, the trust hint without one, and always the address and secret hints', () => {
    const ids = (origin: string, fp: boolean) => tokenHints(origin, fp).map((h) => h.id);
    expect(ids('http://gateway.lan', false)).toEqual(['http', 'url', 'secret']);
    expect(ids('https://gw.lab:8443', true)).toEqual(['tls', 'url', 'secret']);
    expect(ids('https://gw.lab:8443', false)).toEqual(['tls', 'url', 'secret']);
    expect(tokenHints('http://gateway.lan', false)[0]!.text).toContain('the token travels unencrypted');
    expect(tokenHints('https://gw.lab:8443', true)[0]!.text).toContain('curl needs --cacert');
    expect(tokenHints('https://gw.lab:8443', false)[0]!.text).toContain('--ca-cert FILE or CHAOSGW_FINGERPRINT');
    expect(tokenHints('https://gw.lab:8443', false)[2]!.text).toContain('CHAOSGW_TOKEN_FILE instead of CHAOSGW_TOKEN');
  });
});
