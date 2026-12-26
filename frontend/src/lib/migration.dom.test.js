import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  role: 'admin',
  route: { name: 'migration', path: '/migration', params: {}, query: {}, roles: ['admin'] },
  navigate: vi.fn(),
  listPveSources: vi.fn(),
  probePve: vi.fn(),
  addPveSource: vi.fn(),
  testPveSource: vi.fn(),
  removePveSource: vi.fn(),
  listPveSourceGuests: vi.fn(),
  preflightPveSource: vi.fn(),
  importFromPveSource: vi.fn(),
  discoverPveHosts: vi.fn(),
  getClusterSSH: vi.fn(),
  generateClusterSSHKey: vi.fn(),
  listPools: vi.fn(),
  listNetworks: vi.fn(),
  listVMs: vi.fn(),
}));

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: new Proxy(
    {
      me: () => Promise.resolve({ username: fx.role, role: fx.role, must_change_password: false }),
      getBranding: () => Promise.resolve({}),
      listPveSources: (...args) => fx.listPveSources(...args),
      probePve: (...args) => fx.probePve(...args),
      addPveSource: (...args) => fx.addPveSource(...args),
      testPveSource: (...args) => fx.testPveSource(...args),
      removePveSource: (...args) => fx.removePveSource(...args),
      listPveSourceGuests: (...args) => fx.listPveSourceGuests(...args),
      preflightPveSource: (...args) => fx.preflightPveSource(...args),
      importFromPveSource: (...args) => fx.importFromPveSource(...args),
      discoverPveHosts: (...args) => fx.discoverPveHosts(...args),
      getClusterSSH: (...args) => fx.getClusterSSH(...args),
      generateClusterSSHKey: (...args) => fx.generateClusterSSHKey(...args),
      listPools: (...args) => fx.listPools(...args),
      listNetworks: (...args) => fx.listNetworks(...args),
      listVMs: (...args) => fx.listVMs(...args),
      listGroups: () => Promise.resolve({ groups: [] }),
      listNodes: () => Promise.resolve({ nodes: [] }),
      listAllSnapshots: () => Promise.resolve([]),
      hostMetrics: () => Promise.resolve([]),
      listAppliances: () => Promise.resolve([]),
      listTemplates: () => Promise.resolve([]),
      getHAModule: () => Promise.resolve({ enabled: false }),
      getHAReadiness: () => Promise.resolve({ state: 'disabled', blockers: [] }),
      listHAWorkloads: () => Promise.resolve({ workloads: [], preconditions: { ok: true } }),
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
    get mustChangePassword() {
      return false;
    },
    get avatar() {
      return '';
    },
    bootstrap: () => Promise.resolve(true),
    revalidate: () => Promise.resolve(),
    setSession: () => {},
    setAvatar: () => {},
    isAdmin: () => fx.role === 'admin',
    isOperator: () => fx.role === 'admin' || fx.role === 'operator',
    isViewer: () => fx.role === 'viewer',
    canMutate: () => fx.role === 'admin' || fx.role === 'operator',
  },
}));

vi.mock('$lib/router.svelte.js', () => ({
  getRoute: () => fx.route,
  navigate: (...args) => fx.navigate(...args),
}));

vi.mock('$lib/stores/events.svelte.js', () => ({
  events: {
    connected: false,
    reconnecting: false,
    connect: () => {},
    disconnect: () => {},
    onVmState: () => () => {},
    onVmRemoved: () => () => {},
    onVmMetrics: () => () => {},
    onHostMetrics: () => () => {},
  },
}));

import Migration from '../routes/Migration.svelte';
import Sidebar from './components/Sidebar.svelte';
import VmImportModal from './components/vm-list/VmImportModal.svelte';
import VmList from '../routes/VmList.svelte';
import App from '../App.svelte';
import { setLocale } from './i18n.svelte.js';
import { getToasts, dismiss } from './stores/toast.svelte.js';
import { tasks, clearFinished } from './stores/tasks.svelte.js';
import { resetSidebarOrder, sidebarOrder } from './stores/sidebarOrder.svelte.js';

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
  resetSidebarOrder();

  fx.role = 'admin';
  fx.route = { name: 'migration', path: '/migration', params: {}, query: {}, roles: ['admin'] };
  fx.navigate.mockReset();

  fx.listPveSources.mockReset();
  fx.probePve.mockReset();
  fx.addPveSource.mockReset();
  fx.testPveSource.mockReset();
  fx.removePveSource.mockReset();
  fx.listPveSourceGuests.mockReset();
  fx.preflightPveSource.mockReset();
  fx.importFromPveSource.mockReset();
  fx.discoverPveHosts.mockReset();
  fx.getClusterSSH.mockReset();
  fx.generateClusterSSHKey.mockReset();
  fx.listPools.mockReset();
  fx.listNetworks.mockReset();
  fx.listVMs.mockReset();

  fx.listPveSources.mockResolvedValue({ sources: [] });
  fx.preflightPveSource.mockResolvedValue({
    ok: true,
    checks: [{ id: 'guest', ok: true, detail: 'Guest ready' }],
  });
  fx.discoverPveHosts.mockResolvedValue({ hosts: [] });
  fx.getClusterSSH.mockResolvedValue({ configured: false, nodes: [] });
  fx.generateClusterSSHKey.mockResolvedValue({ configured: true });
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
  vi.useRealTimers();
});

describe('Migration page & Proxmox source workflow', () => {
  it('shows the 4-step wizard directly when there are no sources and supports manual setup commands', async () => {
    fx.getClusterSSH.mockResolvedValueOnce({ configured: false, nodes: [] }).mockResolvedValueOnce({
      configured: true,
      algorithm: 'ed25519',
      fingerprint: 'SHA256:clusterfp',
      public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIclusterkey webkvm',
    });
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal('navigator', { clipboard: { writeText } });

    await mountComp(Migration);

    expect(fx.listPveSources).toHaveBeenCalledTimes(1);

    const stepItems = target.querySelectorAll('nav ol li');
    expect(stepItems.length).toBe(4);
    expect(stepItems[0].getAttribute('aria-current')).toBe('step');

    const radios = target.querySelectorAll('input[type="radio"][name="pve-connect-mode"]');
    expect(radios.length).toBe(3);
    expect(radios[0].checked).toBe(true);
    expect(target.textContent).toContain('webkvm-migrate@pve');
    expect(target.querySelector('#pve-host')).toBeNull();
    // The setup commands belong to the manual path only.
    expect(target.textContent).not.toContain('pveum role add WebKVMMigrate');

    // Select manual mode -> fetches cluster SSH key & shows pveum commands
    radios[2].checked = true;
    radios[2].dispatchEvent(new Event('change', { bubbles: true }));
    await settle();

    expect(fx.getClusterSSH).toHaveBeenCalledTimes(1);
    expect(target.textContent).toContain('pveum role add WebKVMMigrate');
    expect(target.textContent).toContain(
      'pveum user token add webkvm-migrate@pve migrate --privsep 0'
    );

    const createKeyBtn = findButtonByText(target, 'Create cluster key');
    expect(createKeyBtn).not.toBeUndefined();
    createKeyBtn.click();
    await settle();

    expect(fx.generateClusterSSHKey).toHaveBeenCalledTimes(1);
    expect(fx.getClusterSSH).toHaveBeenCalledTimes(2);
    expect(target.textContent).toContain('mkdir -p /root/.ssh && chmod 700 /root/.ssh');
    expect(target.textContent).toContain('ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIclusterkey webkvm');

    const copyButtons = Array.from(target.querySelectorAll('button')).filter(
      (b) => b.textContent.trim() === 'Copy'
    );
    expect(copyButtons.length).toBe(2);
    copyButtons[0].click();
    await settle();
    expect(writeText).toHaveBeenCalledTimes(1);
    expect(target.textContent).toContain('Copied');

    // Both setup tasks ticked: the commands fold into one confirmation line.
    const task1 = target.querySelector('#pve-manual-task-1');
    const task2 = target.querySelector('#pve-manual-task-2');
    expect(task1).not.toBeNull();
    expect(task2).not.toBeNull();
    task1.checked = true;
    task1.dispatchEvent(new Event('change', { bubbles: true }));
    task2.checked = true;
    task2.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
    expect(target.textContent).toContain('The node is prepared on Proxmox');
    expect(target.textContent).not.toContain('pveum role add WebKVMMigrate');

    // And they can be reopened without losing the ticks.
    findButtonByText(target, 'Show the commands again').click();
    await settle();
    expect(target.textContent).toContain('pveum role add WebKVMMigrate');

    // Step 2 keeps the manual checklist and says where the token secret goes.
    findButtonByText(target, 'Continue').click();
    await settle();
    expect(target.textContent).toContain('Paste the secret printed by the last command');
    expect(target.querySelector('#pve-token-secret')).not.toBeNull();
  });

  it('lists saved sources, selects a source, tests it, and supports confirmed disconnect', async () => {
    fx.listPveSources.mockResolvedValueOnce({
      sources: [
        {
          host: 'pve1.local',
          port: 8006,
          ssh_port: 22,
          fingerprint: 'SHA256:abcdef1234567890abcdef1234567890',
          connected_at: '2026-12-08T10:00:00Z',
        },
        {
          host: 'pve2.local',
          port: 8006,
          ssh_port: 22,
          fingerprint: 'SHA256:99998888777766665555444433332222',
          connected_at: '2026-12-08T11:00:00Z',
        },
      ],
    });
    fx.listPveSourceGuests
      .mockResolvedValueOnce({ guests: [] })
      .mockResolvedValueOnce({ guests: [] });
    fx.testPveSource.mockResolvedValueOnce({ ok: true, guests: 3 });
    fx.removePveSource.mockResolvedValueOnce({ removed: true });

    await mountComp(Migration);

    expect(target.querySelector('#pve-host')).toBeNull();
    expect(target.textContent).toContain('pve1.local');
    expect(target.textContent).toContain('pve2.local');
    expect(fx.listPveSourceGuests).toHaveBeenCalledWith('pve1.local');

    const selectPve2 = target.querySelector('button[aria-label*="pve2.local"]');
    expect(selectPve2).not.toBeNull();
    selectPve2.click();
    await settle();
    expect(fx.listPveSourceGuests).toHaveBeenCalledWith('pve2.local');
    expect(selectPve2.getAttribute('aria-pressed')).toBe('true');

    const testBtns = Array.from(target.querySelectorAll('button')).filter(
      (b) => b.textContent.trim() === 'Test'
    );
    testBtns[0].click();
    await settle();
    expect(fx.testPveSource).toHaveBeenCalledWith('pve1.local');
    const statusBanner = target.querySelector('[role="status"]');
    expect(statusBanner).not.toBeNull();
    expect(statusBanner.textContent).toContain('pve1.local');
    expect(statusBanner.textContent).toContain('3');

    const disconnectBtns = Array.from(target.querySelectorAll('button')).filter(
      (b) => b.textContent.trim() === 'Disconnect'
    );
    disconnectBtns[0].click();
    await settle();
    expect(fx.removePveSource).not.toHaveBeenCalled();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    const confirmBtn = findButtonByText(dialog, 'Disconnect');
    confirmBtn.click();
    await settle();

    expect(fx.removePveSource).toHaveBeenCalledWith('pve1.local');
    expect(target.textContent).not.toContain('pve1.local');
    expect(target.textContent).toContain('pve2.local');
  });

  it('walks password wizard steps, discovers hosts, keeps fields when going back, auto-probes, confirms fingerprint, and transitions after success', async () => {
    const fp = {
      key_type: 'ssh-ed25519',
      sha256: 'SHA256:9xYzAbCdEf123456',
      known_hosts: 'pve1.local ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI...',
    };
    let resolveProbe;
    fx.discoverPveHosts.mockResolvedValueOnce({ hosts: [] }).mockResolvedValueOnce({
      hosts: [{ address: '192.168.1.2', version: '9.3.1' }],
    });
    fx.probePve.mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveProbe = r;
        })
    );
    fx.listPveSourceGuests.mockResolvedValueOnce({ guests: [] });

    await mountComp(Migration);

    // Step 1 -> Step 2
    findButtonByText(target, 'Continue').click();
    await settle();

    const hostInput = target.querySelector('#pve-host');
    const passInput = target.querySelector('#pve-password');
    expect(hostInput).not.toBeNull();
    expect(passInput).not.toBeNull();
    expect(passInput.getAttribute('type')).toBe('password');
    expect(document.activeElement).toBe(hostInput);
    expect(target.querySelector('#pve-ssh-port')).toBeNull();
    expect(findButtonByText(target, 'Continue').disabled).toBe(true);

    for (const id of ['pve-host', 'pve-password']) {
      expect(target.querySelector(`label[for="${id}"]`)).not.toBeNull();
    }

    // Network discovery: empty scan shows clear message, second scan returns a host
    findButtonByText(target, 'Search network').click();
    await settle();
    expect(target.textContent).toContain('No Proxmox VE nodes found');

    findButtonByText(target, 'Search network').click();
    await settle();
    expect(fx.discoverPveHosts).toHaveBeenCalledTimes(2);
    const foundRow = findButtonByText(target, '192.168.1.2 · Proxmox 9.3.1');
    expect(foundRow).not.toBeUndefined();
    foundRow.click();
    await settle();
    expect(target.querySelector('#pve-host').value).toBe('192.168.1.2');

    setInput(target.querySelector('#pve-host'), 'pve1.local');
    setInput(target.querySelector('#pve-password'), 'root-secret');
    expect(findButtonByText(target, 'Continue').disabled).toBe(false);

    // Back to Step 1 and forward again preserves entered data
    findButtonByText(target, 'Back').click();
    await settle();
    findButtonByText(target, 'Continue').click();
    await settle();
    expect(target.querySelector('#pve-host').value).toBe('pve1.local');
    expect(target.querySelector('#pve-password').value).toBe('root-secret');

    // Step 2 -> Step 3 auto-runs probe
    findButtonByText(target, 'Continue').click();
    flushSync();

    expect(fx.probePve).toHaveBeenCalledWith({
      host: 'pve1.local',
      ssh_port: 22,
      password: 'root-secret',
    });
    expect(target.querySelector('[role="status"][aria-live="polite"]')).not.toBeNull();
    expect(findButtonByText(target, 'Continue').disabled).toBe(true);

    resolveProbe({ fingerprint: fp, pve_version: '8.2.4' });
    await settle();

    expect(target.textContent).toContain('8.2.4');
    expect(target.textContent).toContain('SSH responds and the password is valid');
    expect(findButtonByText(target, 'Continue').disabled).toBe(false);

    // Step 3 -> Step 4
    findButtonByText(target, 'Continue').click();
    await settle();

    expect(target.textContent).toContain('SHA256:9xYzAbCdEf123456');
    expect(target.textContent).toContain(
      'for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done'
    );
    const connectBtnUnchecked = findButtonByText(target, 'Connect and prepare');
    expect(connectBtnUnchecked.disabled).toBe(true);

    const verifyCheckbox = target.querySelector('#pve-verify-fingerprint');
    expect(verifyCheckbox).not.toBeNull();
    verifyCheckbox.click();
    await settle();

    const connectBtnChecked = findButtonByText(target, 'Connect and prepare');
    expect(connectBtnChecked.disabled).toBe(false);
    // Step 4 connect error shows verbatim with Try again and Fix details, then retry succeeds
    fx.addPveSource
      .mockRejectedValueOnce(new Error('pveum failed: permission denied'))
      .mockResolvedValueOnce({
        source: {
          host: 'pve1.local',
          port: 8006,
          ssh_port: 22,
          fingerprint: fp.sha256,
          connected_at: '2026-12-08T12:00:00Z',
        },
      });
    connectBtnChecked.click();
    await settle();

    const step4Err = target.querySelector('[role="alert"]');
    expect(step4Err).not.toBeNull();
    expect(step4Err.textContent).toContain('pveum failed: permission denied');
    expect(findButtonByText(target, 'Fix details')).not.toBeUndefined();

    findButtonByText(target, 'Try again').click();
    await settle();

    expect(fx.addPveSource).toHaveBeenCalledTimes(2);
    expect(fx.addPveSource).toHaveBeenLastCalledWith({
      host: 'pve1.local',
      ssh_port: 22,
      password: 'root-secret',
      fingerprint: fp,
    });
    expect(target.textContent).toContain('Role WebKVMMigrate created');
    expect(target.textContent).toContain('User webkvm-migrate@pve created');

    const nextGuestBtn = findButtonByText(target, 'Next: choose a guest');
    expect(nextGuestBtn).not.toBeUndefined();
    nextGuestBtn.click();
    await settle();

    expect(fx.listPveSourceGuests).toHaveBeenCalledWith('pve1.local');
    expect(target.textContent).toContain('pve1.local');
  });

  it('displays probe errors verbatim on step 3 with retry and back-to-details controls', async () => {
    fx.probePve.mockRejectedValueOnce(new Error('SSH authentication failed for root@10.0.0.5:22'));

    await mountComp(Migration);

    findButtonByText(target, 'Continue').click();
    await settle();

    setInput(target.querySelector('#pve-host'), '10.0.0.5');
    setInput(target.querySelector('#pve-password'), 'wrong-pass');

    findButtonByText(target, 'Continue').click();
    await settle();

    const alert = target.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert.textContent).toContain('SSH authentication failed for root@10.0.0.5:22');
    expect(findButtonByText(target, 'Continue').disabled).toBe(true);
    expect(findButtonByText(target, 'Retry')).not.toBeUndefined();
    expect(findButtonByText(target, 'Back to details')).not.toBeUndefined();
  });

  it('supports token mode skipping step 3 and sending optional ports and ssh_key_path', async () => {
    fx.addPveSource.mockResolvedValueOnce({
      source: {
        host: 'pve-tok.local',
        port: 8443,
        ssh_port: 2222,
        tls_cert: 'SHA256:tlscert123',
        connected_at: '2026-12-08T12:00:00Z',
      },
    });
    fx.listPveSourceGuests.mockResolvedValueOnce({ guests: [] });

    await mountComp(Migration);

    const radios = target.querySelectorAll('input[type="radio"][name="pve-connect-mode"]');
    radios[1].checked = true;
    radios[1].dispatchEvent(new Event('change', { bubbles: true }));
    await settle();

    findButtonByText(target, 'Continue').click();
    await settle();

    const portsBtn = findButtonByText(target, 'Other ports');
    expect(portsBtn.getAttribute('aria-expanded')).toBe('false');
    portsBtn.click();
    await settle();
    expect(portsBtn.getAttribute('aria-expanded')).toBe('true');

    setInput(target.querySelector('#pve-host'), 'pve-tok.local');
    setInput(target.querySelector('#pve-ssh-port'), '2222');
    setInput(target.querySelector('#pve-api-port'), '8443');
    setInput(target.querySelector('#pve-token-id'), 'root@pam!migrate');
    setInput(target.querySelector('#pve-token-secret'), 'tok-secret-xyz');
    setInput(target.querySelector('#pve-ssh-key-path'), '/opt/webkvm/ssh/id_ed25519');

    // Step 2 goes directly to Step 4
    findButtonByText(target, 'Continue').click();
    await settle();

    expect(fx.probePve).not.toHaveBeenCalled();
    expect(target.querySelectorAll('nav ol li')[3].getAttribute('aria-current')).toBe('step');

    const connectBtn = findButtonByText(target, 'Connect');
    expect(connectBtn.disabled).toBe(true);

    target.querySelector('#pve-confirm-token-ssh').click();
    await settle();
    expect(connectBtn.disabled).toBe(false);

    connectBtn.click();
    await settle();

    expect(fx.addPveSource).toHaveBeenCalledWith({
      host: 'pve-tok.local',
      port: 8443,
      ssh_port: 2222,
      token_id: 'root@pam!migrate',
      token_secret: 'tok-secret-xyz',
      ssh_key_path: '/opt/webkvm/ssh/id_ed25519',
    });
    expect(target.textContent).toContain('API token verified');
  });

  it('renders guests with multi-select, preflight payload, exact import payload, task center, and import report', async () => {
    fx.listPveSources.mockResolvedValueOnce({
      sources: [{ host: 'pve1.local', port: 8006, ssh_port: 22, fingerprint: 'SHA256:fp1' }],
    });
    fx.listPveSourceGuests.mockResolvedValueOnce({
      guests: [
        {
          vmid: 101,
          name: 'db-vm',
          type: 'qemu',
          node: 'pve1',
          status: 'running',
          vcpus: 4,
          memory_mb: 4096,
          disks_gb: 50,
          snapshots: 2,
        },
        {
          vmid: 102,
          name: 'web-ct',
          type: 'lxc',
          node: 'pve1',
          status: 'stopped',
          vcpus: 2,
          memory_mb: 1024,
          disks_gb: 10,
          snapshots: 0,
        },
      ],
    });

    await mountComp(Migration);

    const table = target.querySelector('table');
    expect(table).not.toBeNull();
    const headers = Array.from(table.querySelectorAll('thead th')).map((th) =>
      th.textContent.trim()
    );
    expect(headers).toEqual([
      'Select',
      'Guest',
      'Type',
      'Status',
      'vCPU',
      'RAM',
      'Disks',
      'Snapshots',
    ]);

    const rows = table.querySelectorAll('tbody tr[aria-selected]');
    expect(rows.length).toBe(2);
    expect(rows[0].getAttribute('aria-selected')).toBe('false');
    expect(rows[1].getAttribute('aria-selected')).toBe('false');

    // Select VM with snapshots > 0
    rows[0].querySelector('button[aria-pressed]').click();
    await settle();
    expect(rows[0].getAttribute('aria-selected')).toBe('true');
    expect(target.textContent).toContain('Snapshots are NOT migrated');
    expect(target.querySelector('#pve-dest-name')?.value).toBe('db-vm');

    // Uncheck VM and select LXC container via checkbox
    rows[0].querySelector('input[type="checkbox"]').click();
    await settle();
    rows[1].querySelector('input[type="checkbox"]').click();
    await settle();
    expect(rows[1].getAttribute('aria-selected')).toBe('true');
    expect(rows[0].getAttribute('aria-selected')).toBe('false');
    expect(target.textContent).not.toContain('Snapshots are NOT migrated');
    expect(target.textContent).toContain('mpN');
    expect(target.textContent).toContain('neither powered off nor deleted');
    expect(target.querySelector('#pve-dest-name')?.value).toBe('web-ct');

    for (const id of [
      'pve-dest-name',
      'pve-dest-pool',
      'pve-dest-network',
      'pve-mode',
      'pve-temp-dir',
    ]) {
      expect(target.querySelector(`label[for="${id}"]`)).not.toBeNull();
    }

    // Temp dir validation blocks relative / .. paths
    setInput(target.querySelector('#pve-temp-dir'), '../escape');
    expect(target.querySelector('#pve-temp-dir').getAttribute('aria-invalid')).toBe('true');
    expect(target.querySelector('form button[type="submit"]').disabled).toBe(true);

    // Valid temp dir triggers debounced preflight
    setInput(target.querySelector('#pve-temp-dir'), '/mnt/pve-tmp');
    await new Promise((r) => setTimeout(r, 560));
    await settle();

    expect(fx.preflightPveSource).toHaveBeenCalledWith('pve1.local', {
      node: 'pve1',
      vmid: 102,
      type: 'lxc',
      name: 'web-ct',
      pool: 'incus-pool',
      network: 'default',
      temp_dir: '/mnt/pve-tmp',
    });

    const form = target.querySelector('form');
    let resolveImport;
    fx.importFromPveSource.mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveImport = r;
        })
    );
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();

    expect(findButtonByText(target, 'Add node').disabled).toBe(true);
    expect(findButtonByText(target, 'Cancel queue')).not.toBeUndefined();

    resolveImport({
      status: 'imported',
      id: 'ct-uuid-102',
      name: 'web-ct',
      format: 'incus',
      vmid: 102,
      warnings: ['mp0 bind mount skipped'],
    });
    await settle();

    expect(fx.importFromPveSource).toHaveBeenCalledTimes(1);
    const [calledHost, payload] = fx.importFromPveSource.mock.calls[0];
    expect(calledHost).toBe('pve1.local');
    expect(payload).toEqual({
      node: 'pve1',
      vmid: 102,
      type: 'lxc',
      name: 'web-ct',
      pool: 'incus-pool',
      network: 'default',
      keep_mac: false,
      autostart: false,
      mode: 'snapshot',
      temp_dir: '/mnt/pve-tmp',
      net_mode: 'keep',
      net_ip: '',
      net_gw: '',
    });
    expect(payload).not.toHaveProperty('host');
    expect(payload).not.toHaveProperty('password');
    expect(payload).not.toHaveProperty('token_secret');

    const task = tasks.find((t) => t.id === 'pve-import:pve1.local:pve1:102');
    expect(task).toBeTruthy();
    expect(task.status).toBe('success');

    // No standalone warning toasts; rendered in ImportReport instead
    expect(getToasts().filter((t) => t.type === 'warning')).toHaveLength(0);
    expect(target.textContent).toContain('Migration report');
    expect(target.textContent).toContain('mp0 bind mount skipped');
    expect(target.textContent).not.toContain('EFI variables are not migrated');

    findButtonByText(target, 'Open').click();
    expect(fx.navigate).toHaveBeenCalledWith('/vms/ct-uuid-102');
  });

  it('imports a multi-guest queue sequentially, continues after one failure, and retries the failed guest in report', async () => {
    fx.listPveSources.mockResolvedValueOnce({
      sources: [{ host: 'pve1.local', port: 8006, ssh_port: 22, fingerprint: 'SHA256:fp1' }],
    });
    fx.listPveSourceGuests.mockResolvedValueOnce({
      guests: [
        {
          vmid: 101,
          name: 'db-vm',
          type: 'qemu',
          node: 'pve1',
          status: 'running',
          vcpus: 4,
          memory_mb: 4096,
          disks_gb: 50,
          snapshots: 1,
        },
        {
          vmid: 102,
          name: 'web-ct',
          type: 'lxc',
          node: 'pve1',
          status: 'stopped',
          vcpus: 2,
          memory_mb: 1024,
          disks_gb: 10,
          snapshots: 0,
        },
      ],
    });

    await mountComp(Migration);

    findButtonByText(target, 'Select all').click();
    await settle();
    expect(target.textContent).toContain('Guests to migrate (2)');

    let resolveFirst;
    let resolveSecond;
    let firstReject;
    fx.importFromPveSource
      .mockImplementationOnce(
        () =>
          new Promise((res, rej) => {
            resolveFirst = res;
            firstReject = rej;
          })
      )
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveSecond = res;
          })
      )
      .mockResolvedValueOnce({
        status: 'imported',
        id: 'vm-uuid-101',
        name: 'db-vm',
        format: 'qcow2',
        vmid: 101,
        warnings: [],
      });
    void resolveFirst;

    const form = target.querySelector('form');
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await settle();

    // Only the first import should have started so far (sequential, never parallel)
    expect(fx.importFromPveSource).toHaveBeenCalledTimes(1);
    expect(fx.importFromPveSource.mock.calls[0][1].vmid).toBe(101);
    expect(target.textContent).toContain('1 of 2');

    // Fail the first guest -> queue must continue with the second
    firstReject(new Error('vzdump failed: no space left'));
    await settle();

    expect(fx.importFromPveSource).toHaveBeenCalledTimes(2);
    expect(fx.importFromPveSource.mock.calls[1][1].vmid).toBe(102);

    resolveSecond({
      status: 'imported',
      id: 'ct-uuid-102',
      name: 'web-ct',
      format: 'incus',
      vmid: 102,
      warnings: [],
    });
    await settle();

    expect(target.textContent).toContain('1 imported, 1 failed');
    expect(target.textContent).toContain('vzdump failed: no space left');
    expect(target.textContent).toContain('web-ct');

    // Retry the failed guest inside the report
    const retryBtn = findButtonByText(target, 'Retry');
    expect(retryBtn).not.toBeUndefined();
    retryBtn.click();
    await settle();

    expect(fx.importFromPveSource).toHaveBeenCalledTimes(3);
    expect(fx.importFromPveSource.mock.calls[2][1].vmid).toBe(101);
    expect(target.textContent).toContain('2 imported, 0 failed');
    expect(target.textContent).toContain('EFI variables are not migrated');
    expect(target.textContent).toContain('Snapshots from source guests are not migrated');
  });

  it('disables Import when a preflight check returns false and keeps UI usable on preflight network errors', async () => {
    fx.listPveSources.mockResolvedValueOnce({
      sources: [{ host: 'pve1.local', port: 8006, ssh_port: 22, fingerprint: 'SHA256:fp1' }],
    });
    fx.listPveSourceGuests.mockResolvedValueOnce({
      guests: [
        {
          vmid: 101,
          name: 'db-vm',
          type: 'qemu',
          node: 'pve1',
          status: 'running',
          vcpus: 4,
          memory_mb: 4096,
          disks_gb: 50,
          snapshots: 0,
        },
      ],
    });
    fx.preflightPveSource
      .mockResolvedValueOnce({
        ok: false,
        checks: [
          { id: 'guest', ok: true, detail: 'VM 101 db-vm' },
          { id: 'temp_dir', ok: false, detail: '/var/tmp: 2 GB free, estimated 51 GB' },
        ],
      })
      .mockRejectedValueOnce(new Error('Preflight connection timed out'));

    await mountComp(Migration);

    target.querySelector('tbody tr input[type="checkbox"]').click();
    await new Promise((r) => setTimeout(r, 560));
    await settle();

    expect(target.textContent).toContain('/var/tmp: 2 GB free, estimated 51 GB');
    expect(target.textContent).toContain('Blocked');
    const importBtn = target.querySelector('form button[type="submit"]');
    expect(importBtn.disabled).toBe(true);

    // Changing temp_dir triggers another preflight; a network error must NOT disable the UI
    setInput(target.querySelector('#pve-temp-dir'), '/mnt/fast-ssd');
    await new Promise((r) => setTimeout(r, 560));
    await settle();

    expect(target.textContent).toContain('Preflight connection timed out');
    expect(target.querySelector('#pve-temp-dir').disabled).toBe(false);
    expect(target.querySelector('form button[type="submit"]').disabled).toBe(false);
  });

  it('cancels only pending queue items while letting the active import finish', async () => {
    fx.listPveSources.mockResolvedValueOnce({
      sources: [{ host: 'pve1.local', port: 8006, ssh_port: 22, fingerprint: 'SHA256:fp1' }],
    });
    fx.listPveSourceGuests.mockResolvedValueOnce({
      guests: [
        {
          vmid: 101,
          name: 'db-vm',
          type: 'qemu',
          node: 'pve1',
          status: 'running',
          vcpus: 4,
          memory_mb: 4096,
          disks_gb: 50,
          snapshots: 0,
        },
        {
          vmid: 102,
          name: 'web-ct',
          type: 'lxc',
          node: 'pve1',
          status: 'stopped',
          vcpus: 2,
          memory_mb: 1024,
          disks_gb: 10,
          snapshots: 0,
        },
      ],
    });

    await mountComp(Migration);

    findButtonByText(target, 'Select all').click();
    await settle();

    let resolveFirst;
    fx.importFromPveSource.mockImplementationOnce(
      () =>
        new Promise((res) => {
          resolveFirst = res;
        })
    );

    target
      .querySelector('form')
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await settle();

    expect(fx.importFromPveSource).toHaveBeenCalledTimes(1);
    const cancelQueueBtn = findButtonByText(target, 'Cancel queue');
    cancelQueueBtn.click();
    flushSync();
    expect(target.textContent).toContain('Cancelling pending');

    resolveFirst({
      status: 'imported',
      id: 'vm-uuid-101',
      name: 'db-vm',
      format: 'qcow2',
      vmid: 101,
      warnings: [],
    });
    await settle();

    // Second item was never started
    expect(fx.importFromPveSource).toHaveBeenCalledTimes(1);
    expect(target.textContent).toContain('1 imported, 1 failed');
    expect(target.textContent).toContain('Cancelled before starting');
  });
});

describe('Sidebar, routing guard, and VmList/VmImportModal integration', () => {
  it('places the Migration group between Main and System for admins and handles persisted sidebarOrder', async () => {
    localStorage.setItem(
      'webkvm.sidebar.order.v1',
      JSON.stringify({ mode: 'custom', order: ['storage', 'vms', 'users'], hidden: [] })
    );
    sidebarOrder.mode = 'custom';
    sidebarOrder.order = ['storage', 'vms', 'users'];
    sidebarOrder.hidden = [];

    await mountComp(Sidebar);

    const groupHeaders = Array.from(target.querySelectorAll('nav [data-sidebar-group]')).map((el) =>
      el.textContent.trim()
    );
    expect(groupHeaders).toEqual(['Main', 'Import & Migration', 'System']);

    const migBtn = findButtonByText(target, 'Migration');
    expect(migBtn).not.toBeNull();
    expect(migBtn.getAttribute('aria-current')).toBe('page');

    migBtn.click();
    expect(fx.navigate).toHaveBeenCalledWith('/migration');
  });

  it('hides the Migration menu group and renders AccessDenied in App loader for non-admins', async () => {
    fx.role = 'operator';
    await mountComp(Sidebar);
    expect(findButtonByText(target, 'Migration')).toBeUndefined();
    expect(target.textContent).not.toContain('Import & Migration');

    await unmount(app);
    app = null;
    target.remove();

    fx.route = { name: 'migration', path: '/migration', params: {}, query: {}, roles: ['admin'] };
    await mountComp(App);
    expect(target.textContent).toContain('Access denied');
    expect(fx.listPveSources).not.toHaveBeenCalled();

    await unmount(app);
    app = null;
    target.remove();
    document.body.innerHTML = '';

    fx.role = 'admin';
    await mountComp(App);
    expect(fx.listPveSources).toHaveBeenCalledTimes(1);
    expect(target.querySelector('input[name="pve-connect-mode"]')).not.toBeNull();
  });

  it('removes the Proxmox tab from VmImportModal and adds Migrate from Proxmox CTA to empty VmList', async () => {
    await mountComp(VmImportModal, {
      open: true,
      pools: [{ name: 'webkvm-disks', purpose: 'disk' }],
    });
    expect(document.body.querySelector('#import-tab-proxmox')).toBeNull();
    expect(document.body.querySelector('#import-file-comp')).not.toBeNull();

    await unmount(app);
    app = null;
    target.remove();
    document.body.innerHTML = '';

    await mountComp(VmList);
    const migBtn = findButtonByText(target, 'Migrate from Proxmox');
    expect(migBtn).not.toBeNull();
    migBtn.click();
    expect(fx.navigate).toHaveBeenCalledWith('/migration');
  });

  it('URL-encodes {host} with encodeURIComponent in real API client calls', async () => {
    const actual = await vi.importActual('$lib/stores/auth.svelte.js');
    const calls = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((url, opts) => {
        calls.push({ url: String(url), method: opts?.method || 'GET' });
        return Promise.resolve(
          new Response(JSON.stringify({ ok: true, guests: [], removed: true, hosts: [] }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        );
      })
    );

    const weirdHost = 'fd00::1/lab';
    const enc = encodeURIComponent(weirdHost);
    await actual.api.testPveSource(weirdHost);
    await actual.api.listPveSourceGuests(weirdHost);
    await actual.api.preflightPveSource(weirdHost, { vmid: 100, type: 'qemu', node: 'pve' });
    await actual.api.importFromPveSource(weirdHost, { vmid: 100, type: 'qemu', node: 'pve' });
    await actual.api.removePveSource(weirdHost);
    await actual.api.discoverPveHosts();

    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      `POST /api/pve/sources/${enc}/test`,
      `POST /api/pve/sources/${enc}/guests`,
      `POST /api/pve/sources/${enc}/preflight`,
      `POST /api/pve/sources/${enc}/import`,
      `DELETE /api/pve/sources/${enc}`,
      'POST /api/pve/discover',
    ]);
  });
});
