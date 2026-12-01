import { defineStore } from 'pinia';
import { ref } from 'vue';
import type { ApplyResult, GatewayState } from '../api/generated/model';

// The WireGuard clients the last applies of this tab added, whose configuration is still to be shown
// (#167: after adding a client its configuration opens without going through the client list). The
// preview-and-apply drawer arms it when an apply succeeds; the client list of the hub (ClientsCard) opens
// the configuration of each one once the gateway lists the client, which on a hub of a revision that waits
// for confirmation is only after the confirmation (GET …/clients reads the active revision).
//
// It lives in pinia, not in a dialog: the add-client dialog is closed before the drawer applies, and the
// user may be on another screen when the apply ends or the revision is confirmed; the configuration then
// opens when the hub's page is opened. It is held in memory only: a reload loses it, which is harmless,
// since the export happens when the dialog opens, so nothing of an export-once key was taken yet, and
// the client is in the list. A logout drops it (main.ts): the export of an export-once client must not be
// taken by the dialog of the next admin.

/** A client an applied revision added, whose configuration has not been shown yet. */
export interface AddedClient {
  network: string;
  id: string;
  /** The revision that added it. */
  revision: number;
  /** The revision waited for confirmation when it was applied. */
  waits: boolean;
  /** The state showed the revision waiting for confirmation (see settle). */
  seenPending: boolean;
}

export const useAddedClientsStore = defineStore('addedClients', () => {
  /** In the order the clients were added: their configurations open one after the other. */
  const awaiting = ref<AddedClient[]>([]);

  /**
   * A revision was applied (its result `res`) that adds the clients `added`. An earlier entry whose client
   * is not in the configuration just applied is dropped first: that revision was rolled back, or the client
   * deleted since, without this tab seeing it (inConfig: the client is in the applied configuration). The
   * new clients come after the entries left, each id once.
   */
  function applied(res: Pick<ApplyResult, 'revision' | 'status'>, added: { network: string; id: string }[], inConfig: (network: string, id: string) => boolean) {
    const kept = awaiting.value.filter((e) => inConfig(e.network, e.id));
    for (const a of added) {
      if (kept.some((e) => e.id === a.id)) continue;
      kept.push({ network: a.network, id: a.id, revision: res.revision, waits: res.status === 'pending_confirm', seenPending: false });
    }
    awaiting.value = kept;
  }

  /**
   * Follows the gateway's state for the revisions that waited for confirmation: a revision rolled back
   * drops its clients. The gateway's rollback makes the revision before it active again (it makes no new
   * revision), so a revision seen waiting that is gone with an older revision active was rolled back.
   * Seen waiting first: the state cached from before the apply looks just like that (the old revision
   * active, none waiting), and must not drop what the apply just armed. A confirmation is not tracked: the
   * client list opens a client once the gateway lists it. An active revision newer than the entry's is
   * not taken as anything either: it is a confirmation followed by another apply, or a rollback followed by
   * one; a confirmed client opens when the hub lists it, a rolled back one is dropped by the next apply.
   */
  function settle(s: Pick<GatewayState, 'active_revision' | 'pending_confirm'>) {
    let changed = false;
    const next: AddedClient[] = [];
    for (const e of awaiting.value) {
      if (!e.waits) {
        next.push(e);
        continue;
      }
      if (s.pending_confirm?.revision === e.revision) {
        if (!e.seenPending) changed = true;
        next.push(e.seenPending ? e : { ...e, seenPending: true });
        continue;
      }
      if (e.seenPending && s.active_revision < e.revision) {
        changed = true;
        continue;
      }
      next.push(e);
    }
    if (changed) awaiting.value = next;
  }

  /** The event stream says a revision was rolled back: its clients are not in the gateway's configuration. */
  function rolledBack(revision: number) {
    if (awaiting.value.some((e) => e.revision === revision)) awaiting.value = awaiting.value.filter((e) => e.revision !== revision);
  }

  /** The first client of the hub still to be shown that the hub lists (`listed`: the ids of its clients as the gateway has them). */
  function next(network: string, listed: string[]): AddedClient | undefined {
    return awaiting.value.find((e) => e.network === network && listed.includes(e.id));
  }

  /** Its configuration is shown: it is not shown again. */
  function shown(id: string) {
    awaiting.value = awaiting.value.filter((e) => e.id !== id);
  }

  /** A logout: nothing is shown to the next session. */
  function forget() {
    awaiting.value = [];
  }

  return { awaiting, applied, settle, rolledBack, next, shown, forget };
});
