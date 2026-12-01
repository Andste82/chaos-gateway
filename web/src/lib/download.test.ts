// The download of a text as a file (the configuration of a WireGuard client or link): a link with the
// file name and a blob URL, clicked once, and the URL revoked only a while later.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { downloadText, revokeAfterMs } from './download';

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  delete (URL as { createObjectURL?: unknown }).createObjectURL;
  delete (URL as { revokeObjectURL?: unknown }).revokeObjectURL;
});

describe('downloadText', () => {
  it('clicks a link with the file name and a blob URL of the text, and revokes the URL later, not at once', async () => {
    vi.useFakeTimers();
    let blob: Blob | undefined;
    const create = vi.fn((b: Blob) => {
      blob = b;
      return 'blob:conf';
    });
    const revoke = vi.fn();
    Object.assign(URL, { createObjectURL: create, revokeObjectURL: revoke });
    const clicked: { href: string; download: string; inDocument: boolean }[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push({ href: this.getAttribute('href')!, download: this.download, inDocument: document.contains(this) });
    });

    downloadText('[Interface]\n', 'rA.conf');
    expect(clicked).toEqual([{ href: 'blob:conf', download: 'rA.conf', inDocument: true }]);
    expect(await blob!.text()).toBe('[Interface]\n');
    expect(blob!.type).toBe('text/plain');
    expect(document.querySelector('a')).toBeNull();
    expect(revoke).not.toHaveBeenCalled();
    vi.advanceTimersByTime(revokeAfterMs);
    expect(revoke).toHaveBeenCalledWith('blob:conf');
  });
});
