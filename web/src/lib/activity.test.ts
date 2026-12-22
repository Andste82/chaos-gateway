import { describe, expect, it } from 'vitest';
import type { AuditEntry } from '../api/generated/model';
import {
  actionText,
  actionTone,
  activityLink,
  actorLink,
  actorText,
  auditExportUrl,
  auditFiltered,
  auditFiltersOf,
  auditParams,
  auditQueryOf,
  formatStamp,
  noAuditFilters,
  objectText,
} from './activity';

const entry = (over: Partial<AuditEntry>): AuditEntry => ({ id: '1', time: '2026-12-22T09:00:00Z', actor: { type: 'user', id: 'admin' }, via: 'ui', action: 'revision.apply', ...over });

describe('the words of an audit entry (#180)', () => {
  it('says an action as a sentence and an unknown one by its id', () => {
    expect(actionText('revision.apply')).toBe('Applied a revision');
    expect(actionText('auth.login_failed')).toBe('Failed to log in');
    expect(actionText('future.thing_done')).toBe('future thing done');
  });

  it('colours a failure as a block and a download of secrets as a fault', () => {
    expect(actionTone('revision.apply_failed')).toBe('block');
    expect(actionTone('auth.login_failed')).toBe('block');
    expect(actionTone('service.safe_mode')).toBe('block');
    expect(actionTone('wireguard.export')).toBe('fault');
    expect(actionTone('revision.apply')).toBe('normal');
  });

  it('names a token and a run by name and the first 8 characters of the id, as the API tokens page does', () => {
    expect(actorText({ type: 'user', id: 'admin' })).toBe('admin');
    expect(actorText({ type: 'token', id: '7c1e2a3b-0000-4000-8000-000000000001', name: 'nightly' })).toBe('token nightly (7c1e2a3b)');
    expect(actorText({ type: 'token', id: '7c1e2a3b-0000-4000-8000-000000000001' })).toBe('token 7c1e2a3b');
    expect(actorText({ type: 'run', id: '3f2a9c01-0000-4000-8000-000000000001', name: 'reconnect' })).toBe('run reconnect (3f2a9c01)');
    expect(actorText({ type: 'system', id: 'system' })).toBe('system');
    expect(actorText({ type: 'system', id: 'cli' })).toBe('system (cli)');
    expect(actorLink({ type: 'run', id: 'r1' })).toBe('/runs/r1');
    expect(actorLink({ type: 'token', id: 't1' })).toBeUndefined();
  });

  it('names the object by its kind and its name, else its id, shortened when it is a UUID', () => {
    expect(objectText(entry({ object: { kind: 'device', id: 'esp32-42', name: 'ESP32-42' } }))).toBe('Device ESP32-42');
    expect(objectText(entry({ object: { kind: 'overlay', id: 'aaaaaaaa-0000-4000-8000-000000000001' } }))).toBe('Overlay aaaaaaaa');
    expect(objectText(entry({ object: { kind: 'revision', id: '42' } }))).toBe('Revision 42');
    expect(objectText(entry({ object: { kind: 'tls_ca' } }))).toBe('Test CA');
    expect(objectText(entry({ object: { kind: 'some_new_kind', id: 'x' } }))).toBe('some new kind x');
    expect(objectText(entry({}))).toBe('');
  });

  it('writes a time stamp in the time zone of the browser', () => {
    const d = new Date(2026, 11, 22, 9, 5, 7);
    expect(formatStamp(d)).toBe('2026-12-22 09:05:07');
    expect(formatStamp('not a time')).toBe('—');
  });
});

describe('the filters of the audit log in the address (#180)', () => {
  it('reads the filters and leaves out what the gateway would refuse', () => {
    expect(auditFiltersOf({ action: 'revision', actor: ' nightly ', actor_type: 'token', via: 'api', object_kind: 'device', object_id: 'esp32-42', revision: '42', since: '24h' })).toEqual({
      action: 'revision',
      actor: 'nightly',
      actorType: 'token',
      via: 'api',
      objectKind: 'device',
      objectId: 'esp32-42',
      revision: '42',
      since: '24h',
    });
    expect(auditFiltersOf({ action: 'Revision', actor_type: 'robot', via: 'mail', revision: '0', since: '2y', object_id: 'x' })).toEqual(noAuditFilters());
    expect(auditFiltersOf({ action: 'a.b.c' }).action).toBe('');
    expect(auditFiltersOf({ action: ['revision'] }).action).toBe('');
  });

  it('writes only the filters that are set, and an object id only with its kind', () => {
    expect(auditQueryOf(noAuditFilters())).toEqual({});
    expect(auditFiltered(noAuditFilters())).toBe(false);
    const f = { ...noAuditFilters(), action: 'overlay', objectId: 'x', actor: '  ' };
    expect(auditQueryOf(f)).toEqual({ action: 'overlay' });
    expect(auditFiltered(f)).toBe(true);
    expect(auditQueryOf({ ...f, objectKind: 'device' })).toEqual({ action: 'overlay', object_kind: 'device', object_id: 'x' });
  });

  it('counts since back from now and builds the same query for the list and the download', () => {
    const now = new Date('2026-12-22T12:00:00Z');
    const f = { ...noAuditFilters(), via: 'ui', revision: '7', since: '1h' };
    expect(auditParams(f, now)).toEqual({ via: 'ui', revision: 7, since: '2026-12-22T11:00:00.000Z' });
    expect(auditExportUrl(f, now)).toBe('/api/v1/audit/export?via=ui&revision=7&since=2026-12-22T11%3A00%3A00.000Z');
    expect(auditExportUrl(noAuditFilters(), now)).toBe('/api/v1/audit/export');
    expect(activityLink({ revision: '7' })).toBe('/activity?revision=7');
    expect(activityLink({})).toBe('/activity');
  });
});
