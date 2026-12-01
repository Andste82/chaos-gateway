import { afterEach, describe, expect, it, vi } from 'vitest';
import { refocusAfterSwap, useFocusReturn } from './focus';

function button(id: string): HTMLButtonElement {
  const b = document.createElement('button');
  b.id = id;
  // jsdom has no layout: give the button a box, so it counts as visible
  b.getClientRects = () => [new DOMRect(0, 0, 10, 10)] as unknown as DOMRectList;
  document.body.appendChild(b);
  return b;
}

describe('useFocusReturn', () => {
  afterEach(() => {
    vi.useRealTimers();
    document.body.innerHTML = '';
  });

  it('gives the focus back to the opener when the dialog closes', () => {
    vi.useFakeTimers();
    const opener = button('opener');
    const f = useFocusReturn();
    opener.focus();
    f.onOpen();
    opener.blur();
    f.onClose(new Event('close'));
    vi.runAllTimers();
    expect(document.activeElement).toBe(opener);
  });

  // a fast user (or test) moves on before the dialog's close animation ends: the late return must
  // not take the focus away from what they focused meanwhile
  it('leaves the focus where it went while the dialog was closing', () => {
    vi.useFakeTimers();
    const opener = button('opener');
    const other = button('other');
    const f = useFocusReturn();
    opener.focus();
    f.onOpen();
    f.onClose(new Event('close'));
    other.focus();
    vi.runAllTimers();
    expect(document.activeElement).toBe(other);
  });

  // #167: the configuration of a client just added opens by itself; closed, the focus goes to that client's row
  it('a dialog with a return selector sends the focus to the element it names, or to the page start when it is gone', () => {
    vi.useFakeTimers();
    const main = document.createElement('main');
    main.innerHTML = '<h1>lab-hub</h1>';
    document.body.appendChild(main);
    const opener = button('opener');
    const row = button('row');
    row.setAttribute('data-config-of', 'c1');
    let selector: string | undefined = '[data-config-of="c1"]';
    const f = useFocusReturn(() => selector);
    opener.focus();
    f.onOpen();
    // the selector counts as it was when the dialog opened
    selector = undefined;
    opener.blur();
    f.onClose(new Event('close'));
    vi.runAllTimers();
    expect(document.activeElement).toBe(row);

    selector = '[data-config-of="c1"]';
    f.onOpen();
    row.remove();
    row.blur();
    f.onClose(new Event('close'));
    vi.runAllTimers();
    expect(document.activeElement).toBe(main.querySelector('h1'));
  });

  // the dialog's close ends just as the user presses Undo in a row: the swap places the focus, not the
  // dialog's return to the page start (its opener is gone)
  it('leaves the focus to an Undo swap that is still pending', () => {
    vi.useFakeTimers();
    const main = document.createElement('main');
    main.innerHTML = '<h1>Devices</h1>';
    document.body.appendChild(main);
    const group = document.createElement('span');
    group.setAttribute('data-focus-group', '');
    document.body.appendChild(group);
    const undo = button('undo');
    undo.setAttribute('data-focus-swap', '');
    group.appendChild(undo);

    const opener = button('opener');
    const f = useFocusReturn();
    opener.focus();
    f.onOpen();
    opener.remove();
    f.onClose(new Event('close'));

    undo.focus();
    undo.addEventListener('click', (e) => refocusAfterSwap(e));
    undo.click();
    undo.remove();
    const remove = button('remove');
    remove.setAttribute('data-focus-swap', '');
    group.appendChild(remove);

    vi.runAllTimers();
    expect(document.activeElement).toBe(remove);
  });
});
