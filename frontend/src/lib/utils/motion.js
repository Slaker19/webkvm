/**
 * Returns 0 when the user has enabled `prefers-reduced-motion: reduce`,
 * otherwise returns `ms`. Use for JS-driven Svelte transition durations.
 *
 * @param {number} ms
 * @returns {number}
 */
export function motionDuration(ms) {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    return window.matchMedia('(prefers-reduced-motion: reduce)')?.matches ? 0 : ms;
  }
  if (typeof globalThis !== 'undefined' && typeof globalThis.matchMedia === 'function') {
    return globalThis.matchMedia('(prefers-reduced-motion: reduce)')?.matches ? 0 : ms;
  }
  return ms;
}
