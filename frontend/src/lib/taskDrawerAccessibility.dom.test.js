import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import TaskDrawer from './components/TaskDrawer.svelte';
import { setLocale, t } from './i18n.svelte.js';
import { taskDrawer, tasks } from './stores/tasks.svelte.js';

const api = vi.hoisted(() => ({ getJobHistory: vi.fn() }));
vi.mock('$lib/stores/auth.svelte.js', () => ({ api }));
vi.mock('$lib/stores/events.svelte.js', () => ({
  events: { connected: true, reconnecting: false },
}));

let app;
let target;

beforeEach(() => {
  api.getJobHistory.mockResolvedValue({
    jobs: [{ id: 'saved-job', name: 'backup', status: 'done', updated_at: 1700000000 }],
  });
  tasks.push(
    { id: 'first', title: 'First task', status: 'success', logs: ['First log'] },
    { id: 'second', title: 'Second task', status: 'success', logs: ['Second log'] }
  );
  taskDrawer.open = true;
  taskDrawer.selectedId = 'first';
  target = document.createElement('div');
  document.body.appendChild(target);
  app = mount(TaskDrawer, { target });
  flushSync();
});

afterEach(async () => {
  await unmount(app);
  target.remove();
  tasks.splice(0);
  taskDrawer.open = false;
  taskDrawer.filter = 'all';
  taskDrawer.selectedId = null;
  api.getJobHistory.mockReset();
  setLocale('en');
});

function keydown(element, key) {
  const event = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true });
  element.dispatchEvent(event);
  flushSync();
  return event;
}

describe('TaskDrawer keyboard selection', () => {
  it.each(['Enter', ' '])('selects only the focused row with %j without scrolling', (key) => {
    const row = target.querySelectorAll('[role="button"]')[1];
    row.focus();
    const event = keydown(row, key);
    expect(taskDrawer.selectedId).toBe('second');
    expect(event.defaultPrevented).toBe(true);
    expect(tasks.map((task) => task.id)).toEqual(['first', 'second']);
    expect(document.activeElement).toBe(row);
  });

  it.each(['Enter', ' '])('does not select a row when its dismiss button receives %j', (key) => {
    const row = target.querySelectorAll('[role="button"]')[1];
    const dismiss = row.querySelector('button');
    dismiss.focus();
    const event = keydown(dismiss, key);
    expect(taskDrawer.selectedId).toBe('first');
    expect(event.defaultPrevented).toBe(false);
    // happy-dom does not synthesize the native keyboard click.
    dismiss.click();
    flushSync();
    expect(tasks.map((task) => task.id)).toEqual(['first']);
    expect(taskDrawer.selectedId).toBe('first');
    expect(target.textContent).not.toContain('Second task');
  });

  it('does not select a row for unrelated keys', () => {
    const event = keydown(target.querySelectorAll('[role="button"]')[1], 'ArrowDown');
    expect(taskDrawer.selectedId).toBe('first');
    expect(event.defaultPrevented).toBe(false);
  });

  it('dismisses the selected task without reselecting its deleted id', () => {
    target.querySelector('[role="button"] button').click();
    flushSync();
    expect(taskDrawer.selectedId).toBe('second');
    expect(tasks.map((task) => task.id)).toEqual(['second']);
    expect(target.textContent).not.toContain('First task');
  });
});

describe.each(['en', 'es', 'ca'])('TaskDrawer controls (%s)', (locale) => {
  it('names icon controls even when their visible labels are hidden on mobile', async () => {
    flushSync(() => setLocale(locale));
    await vi.waitFor(() => expect(target.textContent).toContain('saved-job'));
    for (const label of [
      t('taskDrawer.clearFinished'),
      t('common.dismiss'),
      t('taskCenter.downloadLog'),
      t('taskDrawer.hide'),
    ]) {
      expect(
        [...target.querySelectorAll('button')].some(
          (button) => button.getAttribute('aria-label') === label
        ),
        label
      ).toBe(true);
    }
  });

  it('exposes expanded state and a focus-visible indicator on the main toggle', () => {
    flushSync(() => setLocale(locale));
    const toggle = target.querySelector(`button[aria-label="${t('taskDrawer.toggle')}"]`);
    expect(toggle.classList.contains('focus-visible:outline-2')).toBe(true);
    expect(toggle.classList.contains('focus-visible:outline-ring')).toBe(true);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    toggle.click();
    flushSync();
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
  });
});
