import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  role: 'admin',
  listPveSources: vi.fn(),
  listPveSourceGuests: vi.fn(),
  browsePveSource: vi.fn(),
  exportToPveSource: vi.fn(),
  preflightPveSource: vi.fn(),
  listPools: vi.fn(),
  listNetworks: vi.fn(),
  listVMs: vi.fn(),
}));

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: new Proxy(
    {
      listPveSources: (...args) => fx.listPveSources(...args),
      listPveSourceGuests: (...args) => fx.listPveSourceGuests(...args),
      browsePveSource: (...args) => fx.browsePveSource(...args),
      exportToPveSource: (...args) => fx.exportToPveSource(...args),
      preflightPveSource: (...args) => fx.preflightPveSource(...args),
      listPools: (...args) => fx.listPools(...args),
      listNetworks: (...args) => fx.listNetworks(...args),
      listVMs: (...args) => fx.listVMs(...args),
    },
    {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (typeof prop !== 'string') return undefined;
        return () => Promise.resolve([]);
      },
    }
  ),
  auth: {
    get status() {
      return 'in';
    },
    get isLoggedIn() {
      return true;
    },
    get user() {
      return fx.role;
    },
    get role() {
      return fx.role;
    },
    isAdmin: () => fx.role === 'admin',
    isOperator: () => true,
    isViewer: () => false,
    canMutate: () => true,
  },
}));

vi.mock('$lib/router.svelte.js', () => ({
  getRoute: () => ({
    name: 'migration',
    path: '/migration',
    params: {},
    query: {},
    roles: ['admin'],
  }),
  navigate: vi.fn(),
}));

import PveFolderBrowser from './components/PveFolderBrowser.svelte';
import GuestPicker from './components/migration/GuestPicker.svelte';
import Migration from '../routes/Migration.svelte';
import { setLocale } from './i18n.svelte.js';
import { getToasts, dismiss } from './stores/toast.svelte.js';
import { tasks, clearFinished } from './stores/tasks.svelte.js';

const settle = async () => {
  for (let i = 0; i < 8; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};

function setInput(el, value) {
  el.value = value;
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();
}

function findButtonByText(root, text) {
  return Array.from(root.querySelectorAll('button')).find((b) =>
    b.textContent.trim().includes(text)
  );
}

let target;
let app;

async function mountComp(Comp, props = {}) {
  target = document.createElement('div');
  document.body.appendChild(target);
  app = mount(Comp, { target, props });
  await settle();
  return target;
}

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem('webkvm.locale', 'en');
  setLocale('en');

  fx.role = 'admin';
  fx.listPveSources.mockReset();
  fx.listPveSourceGuests.mockReset();
  fx.browsePveSource.mockReset();
  fx.exportToPveSource.mockReset();
  fx.preflightPveSource.mockReset();
  fx.listPools.mockReset();
  fx.listNetworks.mockReset();
  fx.listVMs.mockReset();

  fx.listPveSources.mockResolvedValue({
    sources: [{ host: 'pve1.local', port: 8006, ssh_port: 22, fingerprint: 'SHA256:fp1' }],
  });
  fx.listPveSourceGuests.mockResolvedValue({ guests: [] });
  fx.preflightPveSource.mockResolvedValue({ ok: true, checks: [] });
  fx.listPools.mockResolvedValue([
    { name: 'webkvm-disks', purpose: 'disk' },
    { name: 'incus-pool', purpose: 'container', type: 'incus-dir', state: 'created' },
  ]);
  fx.listNetworks.mockResolvedValue([{ name: 'default' }]);
  fx.listVMs.mockResolvedValue([]);
});

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  target?.remove();
  document.body.innerHTML = '';
  for (const t of getToasts()) dismiss(t.id);
  clearFinished();
  vi.unstubAllGlobals();
});

describe('PveFolderBrowser', () => {
  it('browses folders, navigates breadcrumbs/up/refresh/keyboard, and selects folder with free space', async () => {
    let resolveInitial;
    fx.browsePveSource
      .mockImplementationOnce(
        () =>
          new Promise((r) => {
            resolveInitial = r;
          })
      )
      .mockResolvedValueOnce({
        path: '/mnt/pve',
        parent: '/mnt',
        entries: [{ name: 'dump', path: '/mnt/pve/dump' }],
        free_bytes: 5 * 1024 * 1024 * 1024,
      })
      .mockResolvedValueOnce({
        path: '/mnt',
        parent: '/',
        entries: [
          { name: 'pve', path: '/mnt/pve' },
          { name: 'iso', path: '/mnt/iso' },
        ],
        free_bytes: 10 * 1024 * 1024 * 1024,
      })
      .mockResolvedValueOnce({
        path: '/mnt',
        parent: '/',
        entries: [
          { name: 'pve', path: '/mnt/pve' },
          { name: 'iso', path: '/mnt/iso' },
        ],
        free_bytes: 10 * 1024 * 1024 * 1024,
      })
      .mockResolvedValueOnce({
        path: '/',
        parent: '',
        entries: [{ name: 'mnt', path: '/mnt' }],
        free_bytes: 2 * 1024 * 1024 * 1024,
      });

    const onSelect = vi.fn();
    await mountComp(PveFolderBrowser, {
      host: 'pve1.local',
      path: '/mnt',
      onSelect,
    });

    const toggleBtn = findButtonByText(target, 'Browse node folders');
    expect(toggleBtn).not.toBeUndefined();
    toggleBtn.click();
    flushSync();

    // Loading state
    expect(fx.browsePveSource).toHaveBeenCalledWith('pve1.local', '/mnt');
    expect(target.querySelector('[role="status"]')).not.toBeNull();
    expect(findButtonByText(target, 'Use this folder').disabled).toBe(true);

    resolveInitial({
      path: '/mnt',
      parent: '/',
      entries: [
        { name: 'pve', path: '/mnt/pve' },
        { name: 'iso', path: '/mnt/iso' },
      ],
      free_bytes: 10 * 1024 * 1024 * 1024,
    });
    await settle();

    expect(target.textContent).toContain('10.00 GB free');
    const folderBtns = target.querySelectorAll('[data-pve-entry-idx]');
    expect(folderBtns.length).toBe(2);

    // Keyboard navigation between folder buttons
    folderBtns[0].focus();
    folderBtns[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
    expect(document.activeElement).toBe(folderBtns[1]);
    folderBtns[1].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', bubbles: true }));
    expect(document.activeElement).toBe(folderBtns[0]);

    // Descend into /mnt/pve
    folderBtns[0].click();
    await settle();
    expect(fx.browsePveSource).toHaveBeenLastCalledWith('pve1.local', '/mnt/pve');
    expect(target.textContent).toContain('5.00 GB free');
    expect(target.textContent).toContain('dump');

    // Breadcrumb click back to /mnt
    const mntCrumb = Array.from(target.querySelectorAll('nav button')).find(
      (b) => b.textContent.trim() === 'mnt'
    );
    expect(mntCrumb).not.toBeUndefined();
    mntCrumb.click();
    await settle();
    expect(fx.browsePveSource).toHaveBeenLastCalledWith('pve1.local', '/mnt');

    // Refresh button reloads current path
    const refreshBtn = target.querySelector('button[aria-label="Refresh"]');
    expect(refreshBtn).not.toBeNull();
    refreshBtn.click();
    await settle();
    expect(fx.browsePveSource).toHaveBeenCalledTimes(4);
    expect(fx.browsePveSource).toHaveBeenLastCalledWith('pve1.local', '/mnt');

    // Up button navigates to parent '/'
    const upBtn = target.querySelector('button[aria-label="Parent folder"]');
    upBtn.click();
    await settle();
    expect(fx.browsePveSource).toHaveBeenLastCalledWith('pve1.local', '/');

    // Select current folder
    findButtonByText(target, 'Use this folder').click();
    await settle();
    expect(onSelect).toHaveBeenCalledWith('/', { free_bytes: 2 * 1024 * 1024 * 1024 });
    expect(findButtonByText(target, 'Use this folder')).toBeUndefined();
  });

  it('shows error state on browse failure, supports retry and Escape to close', async () => {
    fx.browsePveSource
      .mockRejectedValueOnce(new Error('Permission denied on /root/secret'))
      .mockResolvedValueOnce({
        path: '/var/tmp',
        parent: '/var',
        entries: [],
        free_bytes: 4 * 1024 * 1024 * 1024,
      });

    const onSelect = vi.fn();
    await mountComp(PveFolderBrowser, {
      host: 'pve1.local',
      path: '/root/secret',
      onSelect,
    });

    const toggleBtn = findButtonByText(target, 'Browse node folders');
    toggleBtn.click();
    await settle();

    const alert = target.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert.textContent).toContain('Permission denied on /root/secret');
    expect(findButtonByText(target, 'Use this folder').disabled).toBe(true);

    // Retry via Refresh recovers cleanly
    target.querySelector('button[aria-label="Refresh"]').click();
    await settle();
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(target.textContent).toContain('No subfolders here');
    expect(target.textContent).toContain('4.00 GB free');

    // Escape closes the browser and focuses toggle button
    const panel = target.querySelector('nav').closest('div.border');
    panel.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await settle();
    expect(findButtonByText(target, 'Use this folder')).toBeUndefined();
    expect(document.activeElement).toBe(toggleBtn);
    expect(onSelect).not.toHaveBeenCalled();
  });
});

describe('GuestPicker PveFolderBrowser and autostart label', () => {
  it('fills tempDir from PveFolderBrowser while keeping input editable, shows free space, and clarifies autostart label', async () => {
    fx.listPveSourceGuests.mockResolvedValueOnce({
      guests: [
        {
          vmid: 101,
          name: 'db-vm',
          type: 'qemu',
          node: 'pve1',
          status: 'running',
          vcpus: 2,
          memory_mb: 2048,
          disks_gb: 20,
          snapshots: 0,
        },
      ],
    });
    fx.browsePveSource.mockResolvedValueOnce({
      path: '/mnt/fast-tmp',
      parent: '/mnt',
      entries: [],
      free_bytes: 80 * 1024 * 1024 * 1024,
    });

    await mountComp(GuestPicker, {
      host: 'pve1.local',
      pools: [{ name: 'webkvm-disks', purpose: 'disk' }],
      networks: [{ name: 'default' }],
    });

    target.querySelector('tbody tr input[type="checkbox"]').click();
    await settle();

    // Clarified autostart label & help text
    expect(target.textContent).toContain('Start on node reboot');
    expect(target.textContent).toContain('boot.autostart');
    expect(target.textContent).not.toContain('Start after import');

    const tempInput = target.querySelector('#pve-temp-dir');
    expect(tempInput.disabled).toBe(false);

    findButtonByText(target, 'Browse node folders').click();
    await settle();
    findButtonByText(target, 'Use this folder').click();
    await settle();

    expect(tempInput.value).toBe('/mnt/fast-tmp');
    expect(tempInput.disabled).toBe(false);
    expect(target.textContent).toContain('Free space on node: 80.00 GB');

    // Editing manually keeps working
    setInput(tempInput, '/var/tmp/custom');
    expect(tempInput.value).toBe('/var/tmp/custom');
    expect(target.textContent).not.toContain('Free space on node:');
  });
});

describe('Migration Export to Proxmox card', () => {
  it('filters Incus containers, disables KVM VMs with requires VMA, sends exact export payload, and shows progress/result/warnings', async () => {
    fx.listVMs.mockResolvedValueOnce([
      { id: 'vm-kvm-1', name: 'win-kvm', type: 'vm', hypervisor: 'kvm', state: 'stopped' },
      {
        id: 'ct-incus-1',
        name: 'adguard',
        type: 'container',
        hypervisor: 'incus',
        state: 'running',
      },
      { id: 'ct-incus-2', name: 'caddy', type: 'container', hypervisor: 'incus', state: 'stopped' },
    ]);
    fx.browsePveSource.mockResolvedValueOnce({
      path: '/var/lib/vz/dump',
      parent: '/var/lib/vz',
      entries: [],
      free_bytes: 120 * 1024 * 1024 * 1024,
    });

    await mountComp(Migration);

    const card = target.querySelector('[data-testid="pve-export-card"]');
    expect(card).not.toBeNull();
    expect(card.textContent).toContain('Export to Proxmox');

    const hostSelect = card.querySelector('#pve-export-host');
    const guestSelect = card.querySelector('#pve-export-guest');
    expect(hostSelect.value).toBe('pve1.local');

    const guestOptions = Array.from(guestSelect.options);
    const kvmOpt = guestOptions.find((o) => o.value === 'vm-kvm-1');
    expect(kvmOpt).not.toBeUndefined();
    expect(kvmOpt.disabled).toBe(true);
    expect(kvmOpt.textContent).toContain('requires VMA');

    const incusOpt1 = guestOptions.find((o) => o.value === 'ct-incus-1');
    const incusOpt2 = guestOptions.find((o) => o.value === 'ct-incus-2');
    expect(incusOpt1.disabled).toBe(false);
    expect(incusOpt2.disabled).toBe(false);
    expect(guestSelect.value).toBe('ct-incus-1');

    // Select second container
    guestSelect.value = 'ct-incus-2';
    guestSelect.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
    expect(guestSelect.value).toBe('ct-incus-2');

    // Browse destination folder with PveFolderBrowser
    findButtonByText(card, 'Browse node folders').click();
    await settle();
    findButtonByText(card, 'Use this folder').click();
    await settle();
    expect(card.querySelector('#pve-export-dir').value).toBe('/var/lib/vz/dump');
    expect(card.textContent).toContain('120.00 GB');

    // Optional VMID empty -> 0, compress checked -> true
    let resolveExport;
    fx.exportToPveSource.mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveExport = r;
        })
    );

    const exportBtn = findButtonByText(card, 'Export to Proxmox');
    expect(exportBtn.disabled).toBe(false);
    exportBtn.click();
    flushSync();

    expect(fx.exportToPveSource).toHaveBeenCalledWith({
      host: 'pve1.local',
      guest: 'ct-incus-2',
      dir: '/var/lib/vz/dump',
      vmid: 0,
      compress: true,
    });
    expect(card.querySelector('[role="status"]')).not.toBeNull();
    expect(card.textContent).toContain('Exporting...');

    resolveExport({
      path: '/var/lib/vz/dump/vzdump-lxc-105-2026_12_09.tar.zst',
      size: 512 * 1024 * 1024,
      vmid: 105,
      warnings: ['Bind mount /data skipped'],
    });
    await settle();

    const resultBox = card.querySelector('[data-testid="pve-export-result"]');
    expect(resultBox).not.toBeNull();
    expect(resultBox.textContent).toContain('/var/lib/vz/dump/vzdump-lxc-105-2026_12_09.tar.zst');
    expect(resultBox.textContent).toContain('512.00 MB');
    expect(resultBox.textContent).toContain('105');
    expect(resultBox.textContent).toContain('Bind mount /data skipped');

    const task = tasks.find((t) => t.id === 'pve-export:pve1.local:ct-incus-2');
    expect(task).toBeTruthy();
    expect(task.status).toBe('success');

    // Second export with explicit VMID, compress=false, and error handling
    setInput(card.querySelector('#pve-export-vmid'), '250');
    const compressCb = card.querySelector('#pve-export-compress');
    compressCb.checked = false;
    compressCb.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();

    fx.exportToPveSource.mockRejectedValueOnce(new Error('No space left on /var/lib/vz/dump'));
    findButtonByText(card, 'Export to Proxmox').click();
    await settle();

    expect(fx.exportToPveSource).toHaveBeenLastCalledWith({
      host: 'pve1.local',
      guest: 'ct-incus-2',
      dir: '/var/lib/vz/dump',
      vmid: 250,
      compress: false,
    });
    const errAlert = card.querySelector('[role="alert"]');
    expect(errAlert).not.toBeNull();
    expect(errAlert.textContent).toContain('No space left on /var/lib/vz/dump');
  });

  it('calls real browsePveSource and exportToPveSource endpoints with encoded host', async () => {
    const actual = await vi.importActual('$lib/stores/auth.svelte.js');
    const calls = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((url, opts) => {
        calls.push({ url: String(url), method: opts?.method || 'GET', body: opts?.body || '' });
        return Promise.resolve(
          new Response(
            JSON.stringify({ path: '/var/tmp', parent: '/var', entries: [], free_bytes: 1024 }),
            {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }
          )
        );
      })
    );

    const weirdHost = 'fd00::1/lab';
    const enc = encodeURIComponent(weirdHost);
    await actual.api.browsePveSource(weirdHost, '/var/tmp');
    await actual.api.exportToPveSource({
      host: weirdHost,
      guest: 'adguard',
      dir: '/var/lib/vz/dump',
      vmid: 0,
      compress: true,
    });

    expect(calls).toEqual([
      {
        url: `/api/pve/sources/${enc}/browse`,
        method: 'POST',
        body: JSON.stringify({ path: '/var/tmp' }),
      },
      {
        url: '/api/pve/export',
        method: 'POST',
        body: JSON.stringify({
          host: weirdHost,
          guest: 'adguard',
          dir: '/var/lib/vz/dump',
          vmid: 0,
          compress: true,
        }),
      },
    ]);
  });
});
