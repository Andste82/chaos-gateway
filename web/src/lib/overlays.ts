// The modal dialogs and drawers open in the page (ModalDialog, SideDrawer), whichever component opened them. A
// dialog that opens by itself, with no control the user pressed (#167: the configuration of a WireGuard client
// just added), waits until none is open: stacked on a form the user is filling in, it would take the focus from it
// and, for an export-once client, use up the client's one export while the user looks at something else.
import { onScopeDispose, shallowReactive, watch } from 'vue';

const open = shallowReactive(new Set<symbol>());

/** Counts the dialog or drawer of the calling component as open while `isOpen` says so, and no longer once it is unmounted. */
export function trackOverlay(isOpen: () => boolean): void {
  const me = Symbol();
  // sync: a dialog just closed is no longer counted when the watchers of that same change run
  watch(isOpen, (o) => (o ? open.add(me) : open.delete(me)), { immediate: true, flush: 'sync' });
  onScopeDispose(() => open.delete(me));
}

/** A modal dialog or drawer is open (reactive). */
export function anyOverlayOpen(): boolean {
  return open.size > 0;
}
