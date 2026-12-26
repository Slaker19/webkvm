// The expiry travels as unix seconds; <input type="datetime-local"> works with
// a "YYYY-MM-DDTHH:mm" string in the browser's time zone.

export function unixToLocalInput(seconds) {
  if (!seconds) return '';
  const d = new Date(seconds * 1000);
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

// 0 = empty or not a date.
export function localInputToUnix(value) {
  const ms = value ? new Date(value).getTime() : NaN;
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : 0;
}

/** 'none' | 'set' | 'soon' (under 24 h) | 'expired' */
export function expiryState(seconds, nowMs = Date.now()) {
  if (!seconds) return 'none';
  const left = seconds * 1000 - nowMs;
  if (left <= 0) return 'expired';
  return left <= 24 * 3600 * 1000 ? 'soon' : 'set';
}
