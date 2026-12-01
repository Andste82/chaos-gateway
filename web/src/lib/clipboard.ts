// Copy to clipboard (issue #167): the configuration of a WireGuard client or link goes into the
// clipboard as exactly the text its download saves. The UI of a gateway is often opened over plain
// HTTP on the management network, where the browser offers no `navigator.clipboard` (it exists in a
// secure context only, HTTPS or localhost), so the copy falls back to the old way: a selected textarea
// and `document.execCommand('copy')`. When that fails too, the dialog selects its text for Ctrl+C
// (`selectContents`, with `copyRawSelection` on the element so Ctrl+C keeps the text's final newline)
// and points to the download.

/**
 * Copies `text` into the clipboard; true when the browser says it did. `container` is the dialog the
 * copy is made from (the fallback's textarea must be inside it, see `execCopy`); without it the
 * dialog around the focused element is used.
 *
 * Firefox and Safari allow `execCommand('copy')` only while the click's transient user activation
 * lasts. An async function runs synchronously up to its first `await`, so outside a secure context
 * the fallback comes first and runs before anything is awaited: called directly in a click handler,
 * it still has the click's activation. In a secure context `writeText` may reject (no permission,
 * headless Chromium); the fallback then is best effort only, since the activation may be gone after
 * the await (Chromium keeps it, Firefox and Safari usually do not), and the dialog's selected text
 * is the real safety net.
 */
export async function copyText(text: string, container?: HTMLElement | null): Promise<boolean> {
  if (!window.isSecureContext || !navigator.clipboard?.writeText) return execCopy(text, container);
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return execCopy(text, container);
  }
}

/**
 * The fallback: an off-screen read-only textarea holding the text is focused and selected, and the
 * browser copies the selection. It is appended inside the dialog, since the dialog's focus trap
 * (Reka's FocusScope) takes the focus back from an element outside it. It is not `display: none`
 * (that cannot be selected) and not `aria-hidden` (it gets the focus, and a focused aria-hidden element
 * confuses assistive technology; it lives only within this one task), and it cannot be reached by Tab.
 * The focus goes back to where it was before the textarea is removed: removing the focused element
 * first would make the focus trap move the focus to the dialog itself.
 */
function execCopy(text: string, container?: HTMLElement | null): boolean {
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.readOnly = true;
  ta.tabIndex = -1;
  ta.style.cssText = 'position:fixed;top:0;left:-9999px;width:1px;height:1px;opacity:0;pointer-events:none';
  const back = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  (container ?? back?.closest<HTMLElement>('[role="dialog"]') ?? document.body).appendChild(ta);
  ta.focus({ preventScroll: true });
  ta.select();
  ta.setSelectionRange(0, text.length);
  let ok = false;
  try {
    ok = typeof document.execCommand === 'function' && document.execCommand('copy');
  } catch {
    ok = false;
  }
  back?.focus({ preventScroll: true });
  ta.remove();
  return ok;
}

/** Selects the contents of an element, the last resort: the user copies them with Ctrl+C. */
export function selectContents(el: Element): void {
  const sel = window.getSelection();
  if (!sel) return;
  const range = document.createRange();
  range.selectNodeContents(el);
  sel.removeAllRanges();
  sel.addRange(range);
}

/**
 * The `copy` handler of an element whose text is selected for Ctrl+C (`selectContents`): it copies the raw text the
 * selection covers. The browser would copy the selection as it renders it, which drops the newline that ends the last
 * line of a <pre>, so the clipboard would no longer hold exactly the text the download saves. A selection that reaches
 * outside the element is left to the browser.
 */
export function copyRawSelection(e: ClipboardEvent): void {
  const el = e.currentTarget;
  const sel = window.getSelection();
  if (!(el instanceof Node) || !sel || sel.rangeCount !== 1 || sel.isCollapsed || !e.clipboardData) return;
  const range = sel.getRangeAt(0);
  if (!el.contains(range.commonAncestorContainer)) return;
  e.clipboardData.setData('text/plain', range.toString());
  e.preventDefault();
}
