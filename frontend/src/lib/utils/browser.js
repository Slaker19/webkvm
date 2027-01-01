/**
 * Browser detection that doesn't depend on SvelteKit's $app/environment.
 * Returns true in the browser, false during SSR.
 */
export const browser = typeof window !== 'undefined' && typeof document !== 'undefined';

/** True on a Mac, where shortcuts use the Command key. */
export const isMac =
  typeof navigator !== 'undefined' &&
  /mac/i.test(navigator.userAgentData?.platform || navigator.platform || navigator.userAgent || '');

/** shortcut('J'): '⌘J' on a Mac, 'Ctrl+J' anywhere else. */
export const shortcut = (key) => (isMac ? `⌘${key}` : `Ctrl+${key}`);
