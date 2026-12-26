import { expect, test } from 'vitest';
import { expiryState, localInputToUnix, unixToLocalInput } from './expiry.js';

test('datetime-local round trip keeps the minute', () => {
  const at = Math.floor(new Date(2027, 0, 31, 18, 5).getTime() / 1000);
  expect(unixToLocalInput(at)).toBe('2027-01-31T18:05');
  expect(localInputToUnix('2027-01-31T18:05')).toBe(at);
});

test('empty and invalid values mean no expiry', () => {
  expect(unixToLocalInput(0)).toBe('');
  expect(localInputToUnix('')).toBe(0);
  expect(localInputToUnix('nope')).toBe(0);
});

test('expiryState thresholds', () => {
  const now = 1_800_000_000_000;
  const s = now / 1000;
  expect(expiryState(0, now)).toBe('none');
  expect(expiryState(s, now)).toBe('expired');
  expect(expiryState(s + 86400, now)).toBe('soon');
  expect(expiryState(s + 86401, now)).toBe('set');
});
