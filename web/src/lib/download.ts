// Saves a text as a file through the browser's download (the configuration of a WireGuard client or
// link): a blob URL on a temporary link, clicked. The URL is revoked a while later, not at once, since
// some browsers start reading it only after the click has returned.

/** How long the blob URL stays valid after the click. */
export const revokeAfterMs = 10_000;

export function downloadText(text: string, fileName: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = fileName;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), revokeAfterMs);
}
