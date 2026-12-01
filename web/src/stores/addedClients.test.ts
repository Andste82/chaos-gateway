import { createPinia, setActivePinia } from 'pinia';
import { beforeEach, describe, expect, it } from 'vitest';
import { useAddedClientsStore } from './addedClients';

// #167: the clients an apply added open their configuration in the hub's client list once the gateway
// lists them; a rollback drops them, a logout too, and a reload loses them harmlessly (the export happens
// when the dialog opens).

const HUB = '4e2f9d1c-8b3a-4f6e-a1d7-2c9b8e7f6a54';
const ADMIN = 'a0000000-0000-4000-8000-0000000000a1';
const RC = 'c1000000-0000-4000-8000-000000000003';
const RD = 'c1000000-0000-4000-8000-000000000004';
const RE = 'c1000000-0000-4000-8000-000000000005';

const everywhere = () => true;
const active = (revision: number) => ({ revision, status: 'active' as const });
const waiting = (revision: number) => ({ revision, status: 'pending_confirm' as const });
const ids = (s: ReturnType<typeof useAddedClientsStore>) => s.awaiting.map((e) => e.id);

beforeEach(() => setActivePinia(createPinia()));

describe('the clients whose configuration opens after the apply (#167)', () => {
  it('an active apply awaits each new client in the order it was added; next() gives it only once its hub lists it', () => {
    const s = useAddedClientsStore();
    s.applied(active(43), [
      { network: HUB, id: RC },
      { network: HUB, id: RD },
    ], everywhere);
    expect(s.next(HUB, [])).toBeUndefined();
    expect(s.next(ADMIN, [RC, RD])).toBeUndefined();
    expect(s.next(HUB, [RD])?.id).toBe(RD);
    expect(s.next(HUB, [RD, RC])).toMatchObject({ network: HUB, id: RC, revision: 43, waits: false });
  });

  it('a revision waiting for confirmation keeps its clients awaited until it is active', () => {
    const s = useAddedClientsStore();
    s.applied(waiting(43), [{ network: ADMIN, id: RC }], everywhere);
    s.settle({ active_revision: 42 });
    s.settle({ active_revision: 42, pending_confirm: { revision: 43, deadline: '' } });
    expect(s.awaiting).toEqual([{ network: ADMIN, id: RC, revision: 43, waits: true, seenPending: true }]);
    // the hub's list reads the active revision: the client is in it once confirmed
    expect(s.next(ADMIN, [])).toBeUndefined();
    s.settle({ active_revision: 43 });
    expect(s.next(ADMIN, [RC])?.id).toBe(RC);
  });

  it('a rollback drops them once the state showed the revision waiting and then an older revision active again', () => {
    const s = useAddedClientsStore();
    s.applied(waiting(43), [{ network: ADMIN, id: RC }], everywhere);
    s.applied(active(44), [{ network: HUB, id: RD }], everywhere);
    s.settle({ active_revision: 42, pending_confirm: { revision: 43, deadline: '' } });
    s.settle({ active_revision: 42 });
    expect(ids(s)).toEqual([RD]);
  });

  it('the state right after the apply, still the old revision without a pending one, drops nothing', () => {
    const s = useAddedClientsStore();
    s.applied(waiting(43), [{ network: ADMIN, id: RC }], everywhere);
    s.settle({ active_revision: 42 });
    s.settle({ active_revision: 42 });
    expect(ids(s)).toEqual([RC]);
    expect(s.awaiting[0]!.seenPending).toBe(false);
  });

  it('confirmed and then another revision applied before the tab saw it: the entry stays and next() gives it once the hub lists it', () => {
    const s = useAddedClientsStore();
    s.applied(waiting(43), [{ network: ADMIN, id: RC }], everywhere);
    s.settle({ active_revision: 42 });
    s.settle({ active_revision: 44 });
    expect(ids(s)).toEqual([RC]);
    expect(s.next(ADMIN, [RC])?.id).toBe(RC);
  });

  it('rolled back without the tab ever seeing the pending state: the entry stays, is never given since the hub does not list it, and the next apply drops it', () => {
    const s = useAddedClientsStore();
    s.applied(waiting(43), [{ network: ADMIN, id: RC }], everywhere);
    s.settle({ active_revision: 42 });
    s.settle({ active_revision: 42 });
    expect(s.next(ADMIN, [])).toBeUndefined();
    s.applied(active(44), [], () => false);
    expect(s.awaiting).toEqual([]);
  });

  it('a rollback event drops exactly the clients of its revision', () => {
    const s = useAddedClientsStore();
    s.applied(active(43), [{ network: HUB, id: RC }], everywhere);
    s.applied(waiting(44), [
      { network: ADMIN, id: RD },
      { network: ADMIN, id: RE },
    ], everywhere);
    s.rolledBack(44);
    expect(ids(s)).toEqual([RC]);
    s.rolledBack(45);
    expect(ids(s)).toEqual([RC]);
  });

  it('a new apply appends its clients after those an earlier one left, without a second entry for the same id', () => {
    const s = useAddedClientsStore();
    s.applied(active(43), [{ network: HUB, id: RC }], everywhere);
    s.applied(active(44), [
      { network: HUB, id: RD },
      { network: HUB, id: RC },
    ], everywhere);
    expect(s.awaiting.map((e) => [e.id, e.revision])).toEqual([
      [RC, 43],
      [RD, 44],
    ]);
    // a client the configuration it applies does not have any more (deleted or rolled back since) goes
    s.applied(active(45), [{ network: HUB, id: RE }], (_hub, id) => id !== RC);
    expect(ids(s)).toEqual([RD, RE]);
  });

  it('shown() removes one', () => {
    const s = useAddedClientsStore();
    s.applied(active(43), [
      { network: HUB, id: RC },
      { network: HUB, id: RD },
    ], everywhere);
    s.shown(RC);
    expect(ids(s)).toEqual([RD]);
    expect(s.next(HUB, [RC, RD])?.id).toBe(RD);
  });

  it('forget() at a logout drops all', () => {
    const s = useAddedClientsStore();
    s.applied(active(43), [{ network: HUB, id: RC }], everywhere);
    s.applied(waiting(44), [{ network: ADMIN, id: RD }], everywhere);
    s.forget();
    expect(s.awaiting).toEqual([]);
  });
});
