// Copy to clipboard (issue #167): navigator.clipboard in a secure context, the textarea and
// execCommand('copy') outside one or when the clipboard refuses, and selecting the text as the last
// resort. jsdom has neither navigator.clipboard nor document.execCommand, and isSecureContext is not
// settable: each test stubs what it needs, and afterEach takes the stubs away again.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { copyRawSelection, copyText, selectContents } from './clipboard';

const text = '[Interface]\nPrivateKey = cHJpdmF0ZS1rZXk=\nAddress = 10.99.0.2/32\n';

/** What the stubbed execCommand saw when it was called. */
interface Seen {
  command: string;
  active: Element | null;
  value?: string;
  start?: number | null;
  end?: number | null;
  parent?: Element | null;
  tabIndex?: number;
  ariaHidden?: string | null;
  inDocument?: boolean;
}

function stubSecure(secure: boolean) {
  Object.defineProperty(window, 'isSecureContext', { configurable: true, value: secure });
}

function stubClipboard(writeText: (t: string) => Promise<void>) {
  const fn = vi.fn(writeText);
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: fn } });
  return fn;
}

/** A stubbed execCommand that records the focused textarea at the moment of the copy. */
function stubExec(result: boolean | (() => boolean) = true) {
  const seen: Seen[] = [];
  const fn = vi.fn((command: string) => {
    const a = document.activeElement;
    const ta = a instanceof HTMLTextAreaElement ? a : undefined;
    seen.push({
      command,
      active: a,
      value: ta?.value,
      start: ta?.selectionStart,
      end: ta?.selectionEnd,
      parent: ta?.parentElement,
      tabIndex: ta?.tabIndex,
      ariaHidden: ta?.getAttribute('aria-hidden'),
      inDocument: ta ? document.contains(ta) : undefined,
    });
    return typeof result === 'function' ? result() : result;
  });
  Object.defineProperty(document, 'execCommand', { configurable: true, writable: true, value: fn });
  return { fn, seen };
}

/** A dialog with a focused button, as the copy button stands in it. */
function dialog() {
  const d = document.createElement('div');
  d.setAttribute('role', 'dialog');
  const button = document.createElement('button');
  d.appendChild(button);
  document.body.appendChild(d);
  button.focus();
  return { d, button };
}

afterEach(() => {
  delete (window as { isSecureContext?: boolean }).isSecureContext;
  delete (navigator as { clipboard?: unknown }).clipboard;
  delete (document as { execCommand?: unknown }).execCommand;
  window.getSelection()?.removeAllRanges();
  document.body.innerHTML = '';
});

describe('copyText', () => {
  it('in a secure context the text goes through navigator.clipboard and no textarea is made', async () => {
    stubSecure(true);
    const write = stubClipboard(() => Promise.resolve());
    const exec = stubExec();
    const made = vi.spyOn(document, 'createElement');
    expect(await copyText(text)).toBe(true);
    expect(write).toHaveBeenCalledWith(text);
    expect(exec.fn).not.toHaveBeenCalled();
    expect(made).not.toHaveBeenCalledWith('textarea');
    made.mockRestore();
  });

  it('a rejected clipboard write falls back to execCommand with the same text selected', async () => {
    stubSecure(true);
    stubClipboard(() => Promise.reject(new DOMException('denied', 'NotAllowedError')));
    const exec = stubExec(true);
    const { d } = dialog();
    expect(await copyText(text)).toBe(true);
    expect(exec.seen).toHaveLength(1);
    const s = exec.seen[0]!;
    expect(s.command).toBe('copy');
    expect(s.active).toBeInstanceOf(HTMLTextAreaElement);
    expect(s.value).toBe(text);
    expect([s.start, s.end]).toEqual([0, text.length]);
    // without a container given, the dialog around the focused element takes the textarea
    expect(s.parent).toBe(d);
  });

  it('outside a secure context navigator.clipboard is not used, the textarea is placed inside the given dialog and removed afterwards', async () => {
    stubSecure(false);
    const write = stubClipboard(() => Promise.resolve());
    const exec = stubExec(true);
    const { d } = dialog();
    const other = document.createElement('section');
    d.appendChild(other);
    expect(await copyText(text, other)).toBe(true);
    expect(write).not.toHaveBeenCalled();
    expect(exec.seen[0]!.parent).toBe(other);
    expect(exec.seen[0]!.value).toBe(text);
    expect(document.querySelector('textarea')).toBeNull();
  });

  it('without a clipboard API, even in a secure context, the copy takes the fallback', async () => {
    stubSecure(true);
    const exec = stubExec(true);
    expect(await copyText(text)).toBe(true);
    expect(exec.seen[0]!.value).toBe(text);
    // no dialog around: the body takes the textarea
    expect(exec.seen[0]!.parent).toBe(document.body);
  });

  it('the focus returns to the element that had it before the textarea is removed', async () => {
    stubSecure(false);
    stubExec(true);
    const { button } = dialog();
    // what a focus trap sees: at the moment the textarea leaves the document, the focus is back on the button
    const focusAtRemoval: (Element | null)[] = [];
    const remove = HTMLTextAreaElement.prototype.remove;
    const spy = vi.spyOn(HTMLTextAreaElement.prototype, 'remove').mockImplementation(function (this: HTMLTextAreaElement) {
      focusAtRemoval.push(document.activeElement);
      remove.call(this);
    });
    await copyText(text);
    spy.mockRestore();
    expect(focusAtRemoval).toEqual([button]);
    expect(document.activeElement).toBe(button);
  });

  it('execCommand returning false, throwing or missing gives false', async () => {
    stubSecure(false);
    stubExec(false);
    expect(await copyText(text)).toBe(false);
    stubExec(() => {
      throw new Error('not allowed');
    });
    expect(await copyText(text)).toBe(false);
    delete (document as { execCommand?: unknown }).execCommand;
    expect(await copyText(text)).toBe(false);
    // the textarea never stays behind, whatever happened
    expect(document.querySelector('textarea')).toBeNull();
  });

  it('a rejected clipboard write whose fallback fails too gives false', async () => {
    stubSecure(true);
    stubClipboard(() => Promise.reject(new Error('denied')));
    stubExec(false);
    expect(await copyText(text)).toBe(false);
  });

  it('outside a secure context execCommand runs before copyText returns, without waiting for a microtask', () => {
    stubSecure(false);
    const exec = stubExec(true);
    dialog();
    // not awaited: Firefox and Safari allow the copy only within the click's own task
    void copyText(text);
    expect(exec.fn).toHaveBeenCalledTimes(1);
    expect(exec.seen[0]!.inDocument).toBe(true);
    expect(document.querySelector('textarea')).toBeNull();
  });

  it('the fallback textarea is not aria-hidden and cannot be reached by Tab', async () => {
    stubSecure(false);
    const exec = stubExec(true);
    dialog();
    await copyText(text);
    expect(exec.seen[0]!.tabIndex).toBe(-1);
    expect(exec.seen[0]!.ariaHidden).toBeNull();
  });
});

describe('selectContents', () => {
  it('selects exactly the text of the element', () => {
    document.body.innerHTML = `<p>before</p><pre id="t">${text}</pre><p>after</p>`;
    selectContents(document.getElementById('t')!);
    expect(window.getSelection()!.toString()).toBe(text);
  });
});

describe('copyRawSelection', () => {
  /** A copy event on `el` (jsdom has no ClipboardEvent): what it put into the clipboard, and whether it took over. */
  function copyOn(el: Element) {
    const data: Record<string, string> = {};
    const e = { currentTarget: el, clipboardData: { setData: (t: string, v: string) => (data[t] = v) }, preventDefault: vi.fn() };
    copyRawSelection(e as unknown as ClipboardEvent);
    return { data, prevented: e.preventDefault.mock.calls.length > 0 };
  }

  it('copies the selected text exactly, the newline that ends its last line included', () => {
    document.body.innerHTML = `<p>before</p><pre id="t">${text}</pre><p>after</p>`;
    const pre = document.getElementById('t')!;
    selectContents(pre);
    expect(copyOn(pre)).toEqual({ data: { 'text/plain': text }, prevented: true });
  });

  it('leaves a selection outside the element, reaching outside it, or none to the browser', () => {
    document.body.innerHTML = `<p id="b">before</p><pre id="t">${text}</pre><p>after</p>`;
    const pre = document.getElementById('t')!;
    selectContents(document.getElementById('b')!);
    expect(copyOn(pre)).toEqual({ data: {}, prevented: false });
    const r = document.createRange();
    r.setStart(document.getElementById('b')!.firstChild!, 2);
    r.setEnd(pre.firstChild!, 5);
    window.getSelection()!.removeAllRanges();
    window.getSelection()!.addRange(r);
    expect(copyOn(pre)).toEqual({ data: {}, prevented: false });
    window.getSelection()!.removeAllRanges();
    expect(copyOn(pre)).toEqual({ data: {}, prevented: false });
  });
});
