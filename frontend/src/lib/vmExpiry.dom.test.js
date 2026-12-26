import { afterEach, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import VmScheduleTab from './components/vm-detail/VmScheduleTab.svelte';
import { unixToLocalInput } from './utils/expiry.js';

let app;
afterEach(() => {
  if (app) unmount(app);
  app = null;
  document.body.innerHTML = '';
});

function render(props) {
  app = mount(VmScheduleTab, {
    target: document.body,
    props: { saveSchedule: () => {}, ...props },
  });
  flushSync();
  const box = document.querySelector('[data-testid="vm-expiry"]');
  return { box, input: box.querySelector('input'), buttons: [...box.querySelectorAll('button')] };
}

it('saves the picked date as unix seconds', () => {
  const saveExpiry = vi.fn();
  const { input, buttons } = render({ saveExpiry });
  expect(buttons).toHaveLength(1);
  expect(buttons[0].disabled).toBe(true);
  input.value = '2035-01-31T18:05';
  input.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();
  buttons[0].click();
  expect(saveExpiry).toHaveBeenCalledWith(new Date(2035, 0, 31, 18, 5).getTime() / 1000);
});

it('shows and removes an expiry that has passed', () => {
  const saveExpiry = vi.fn();
  const at = Math.floor(Date.now() / 1000) - 3600;
  const { box, input, buttons } = render({ saveExpiry, expiresAt: at });
  expect(input.value).toBe(unixToLocalInput(at));
  expect(box.querySelector('[role="status"]')).not.toBeNull();
  buttons[1].click();
  expect(saveExpiry).toHaveBeenCalledWith(0);
});

it('locks the field for HA-managed instances and hides it on remote nodes', () => {
  expect(render({ expiryLocked: true }).input.disabled).toBe(true);
  unmount(app);
  app = mount(VmScheduleTab, {
    target: document.body,
    props: { saveSchedule: () => {}, unsupported: true, node: { name: 'n2' } },
  });
  flushSync();
  expect(document.querySelector('[data-testid="vm-expiry"]')).toBeNull();
});
