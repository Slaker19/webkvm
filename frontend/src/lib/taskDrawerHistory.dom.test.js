import { afterEach, describe, expect, it, vi } from 'vitest';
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

function showDrawer() {
  target = document.createElement('div');
  document.body.appendChild(target);
  taskDrawer.open = true;
  app = mount(TaskDrawer, { target });
}

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  target?.remove();
  tasks.splice(0);
  taskDrawer.open = false;
  taskDrawer.filter = 'all';
  taskDrawer.selectedId = null;
  api.getJobHistory.mockReset();
  setLocale('en');
});

describe.each([
  ['en', 'Could not load task history.'],
  ['es', 'No se pudo cargar el historial de tareas.'],
  ['ca', "No s'ha pogut carregar l'historial de tasques."],
])('Task history (%s)', (locale, failed) => {
  it('distinguishes failure from empty history and retries successfully', async () => {
    setLocale(locale);
    api.getJobHistory.mockRejectedValueOnce(new Error('offline'));
    showDrawer();
    await vi.waitFor(() =>
      expect(target.querySelector('[role="alert"]')?.textContent).toContain(failed)
    );
    expect(target.textContent).not.toContain(t('taskDrawer.noTasks'));
    api.getJobHistory.mockResolvedValueOnce({
      jobs: [{ id: 'job-1', name: 'clone:test-vm', status: 'done', updated_at: 1700000000 }],
    });
    const retry = [...target.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === t('layout.retry')
    );
    retry.click();
    await vi.waitFor(() => expect(target.textContent).toContain('job-1'));
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(target.textContent).not.toContain(t('taskDrawer.noTasks'));
    expect(api.getJobHistory).toHaveBeenCalledTimes(2);
  });

  it('does not claim the history is empty while loading', async () => {
    setLocale(locale);
    let resolve;
    api.getJobHistory.mockImplementationOnce(() => new Promise((done) => (resolve = done)));
    showDrawer();
    await vi.waitFor(() => expect(api.getJobHistory).toHaveBeenCalledOnce());
    expect(target.querySelector('[role="status"]')?.textContent).toContain(t('common.loading'));
    expect(target.textContent).not.toContain(t('taskDrawer.noTasks'));
    resolve({ jobs: [] });
    await vi.waitFor(() => expect(target.textContent).toContain(t('taskDrawer.noTasks')));
    expect(target.querySelector('[role="alert"]')).toBeNull();
  });
});

it('keeps the previous history if refreshing it fails', async () => {
  api.getJobHistory.mockResolvedValueOnce({
    jobs: [{ id: 'saved-job', name: 'backup', status: 'done', updated_at: 1700000000 }],
  });
  showDrawer();
  await vi.waitFor(() => expect(target.textContent).toContain('saved-job'));
  flushSync(() => (taskDrawer.open = false));
  api.getJobHistory.mockRejectedValueOnce(new Error('offline'));
  flushSync(() => (taskDrawer.open = true));
  await vi.waitFor(() => expect(target.querySelector('[role="alert"]')).not.toBeNull());
  expect(target.textContent).toContain('saved-job');
});

it('filters the persisted history with the same tabs as live tasks', async () => {
  api.getJobHistory.mockResolvedValueOnce({
    jobs: [
      { id: 'ok-job', name: 'backup', status: 'done', updated_at: 1700000001 },
      { id: 'bad-job', name: 'clone:x', status: 'error', updated_at: 1700000002 },
    ],
  });
  showDrawer();
  await vi.waitFor(() => expect(target.textContent).toContain('ok-job'));

  flushSync(() => (taskDrawer.filter = 'error'));
  expect(target.textContent).toContain('bad-job');
  expect(target.textContent).not.toContain('ok-job');

  flushSync(() => (taskDrawer.filter = 'success'));
  expect(target.textContent).toContain('ok-job');
  expect(target.textContent).not.toContain('bad-job');
});
