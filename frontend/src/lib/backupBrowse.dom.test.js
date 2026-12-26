import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  openBackupBrowse: vi.fn(),
  getBackupBrowse: vi.fn(),
  closeBackupBrowse: vi.fn(),
  listBackupBrowse: vi.fn(),
}));

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: {
    openBackupBrowse: (...args) => fx.openBackupBrowse(...args),
    getBackupBrowse: (...args) => fx.getBackupBrowse(...args),
    closeBackupBrowse: (...args) => fx.closeBackupBrowse(...args),
    listBackupBrowse: (...args) => fx.listBackupBrowse(...args),
    backupBrowseDownloadUrl: (sid, path) => `/dl/${sid}?path=${encodeURIComponent(path)}`,
  },
}));

const { default: BackupFileBrowser } = await import('$lib/components/BackupFileBrowser.svelte');

let app;
const onClose = vi.fn();

async function settle(ms = 0) {
  await vi.advanceTimersByTimeAsync(ms);
  flushSync();
}

async function open() {
  app = mount(BackupFileBrowser, {
    target: document.body,
    props: { targetId: 't1', filename: 'f.tar.zst', vmLabel: (id) => `vm:${id}`, onClose },
  });
  flushSync();
  await settle();
}

const text = () => document.body.textContent;
const button = (label) =>
  [...document.querySelectorAll('button, a')].find((el) => el.textContent.trim() === label);

beforeEach(() => {
  vi.useFakeTimers();
  for (const fn of Object.values(fx)) fn.mockReset();
  onClose.mockReset();
  fx.closeBackupBrowse.mockResolvedValue({});
  fx.listBackupBrowse.mockImplementation(async (_sid, path) => ({
    path,
    entries:
      path === '/'
        ? [
            { name: 'a.txt', type: 'file', size: 2048 },
            { name: 'raro', type: 'link', size: 0 },
            { name: 'etc', type: 'dir', size: 0 },
          ]
        : [{ name: 'mi fichero&1', type: 'file', size: 5 }],
  }));
});

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  document.body.innerHTML = '';
  vi.useRealTimers();
});

describe('BackupFileBrowser', () => {
  it('waits for the backup, walks folders, links downloads and closes the session', async () => {
    fx.openBackupBrowse.mockResolvedValue({ id: 's1', state: 'opening' });
    fx.getBackupBrowse
      .mockResolvedValueOnce({ id: 's1', state: 'opening' })
      .mockResolvedValue({ id: 's1', state: 'ready' });
    await open();
    expect(fx.openBackupBrowse).toHaveBeenCalledWith({
      target_id: 't1',
      filename: 'f.tar.zst',
      vm: '',
    });
    expect(document.querySelector('[role="status"]')).toBeTruthy();
    await settle(1500);
    expect(fx.listBackupBrowse).not.toHaveBeenCalled();
    await settle(1500);
    // Folders first; a link has nothing to download.
    const rows = [...document.querySelectorAll('li')].map((li) => li.textContent);
    expect(rows[0]).toContain('etc');
    expect(document.querySelectorAll('li a')).toHaveLength(1);
    button('etc').click();
    await settle();
    expect(fx.listBackupBrowse).toHaveBeenLastCalledWith('s1', '/etc');
    expect(document.querySelector('li a').getAttribute('href')).toBe(
      `/dl/s1?path=${encodeURIComponent('/etc/mi fichero&1')}`
    );
    await unmount(app);
    app = null;
    expect(fx.closeBackupBrowse).toHaveBeenCalledWith('s1');
    const polls = fx.getBackupBrowse.mock.calls.length;
    await settle(5000);
    expect(fx.getBackupBrowse).toHaveBeenCalledTimes(polls);
  });

  it('explains a missing tool instead of showing the raw error', async () => {
    fx.openBackupBrowse.mockResolvedValue({
      id: 's1',
      state: 'failed',
      code: 'guestfs_missing',
      error: 'raw backend text',
    });
    await open();
    expect(document.querySelector('[role="alert"]').textContent).toContain('libguestfs-tools');
    expect(text()).not.toContain('raw backend text');
  });

  it('lets the user choose when a PBS run holds several instances', async () => {
    fx.openBackupBrowse
      .mockResolvedValueOnce({
        id: 's1',
        state: 'failed',
        code: 'browse_pick_vm',
        choices: ['web', 'db'],
      })
      .mockResolvedValueOnce({ id: 's2', state: 'ready' });
    await open();
    button('vm:db').click();
    await settle();
    expect(fx.openBackupBrowse).toHaveBeenLastCalledWith({
      target_id: 't1',
      filename: 'f.tar.zst',
      vm: 'db',
    });
    expect(text()).toContain('a.txt');
  });

  it('closes a session that arrives after the dialog is gone', async () => {
    let resolve;
    fx.openBackupBrowse.mockReturnValue(new Promise((r) => (resolve = r)));
    await open();
    await unmount(app);
    app = null;
    resolve({ id: 'late', state: 'opening' });
    await settle(5000);
    expect(fx.closeBackupBrowse).toHaveBeenCalledWith('late');
    expect(fx.getBackupBrowse).not.toHaveBeenCalled();
  });
});
