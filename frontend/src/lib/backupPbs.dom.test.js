import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  listBackupTargets: vi.fn(),
  listBackupSchedules: vi.fn(),
  backupVerifyResults: vi.fn(),
  createBackupSchedule: vi.fn(),
  updateBackupSchedule: vi.fn(),
  listBackupJobs: vi.fn(),
  listBackupsOnTarget: vi.fn(),
  listBackupChains: vi.fn(),
  createBackupTarget: vi.fn(),
  updateBackupTarget: vi.fn(),
  testBackupTarget: vi.fn(),
  restoreAsVM: vi.fn(),
  listVMs: vi.fn(),
  listGroups: vi.fn(),
  listPools: vi.fn(),
  listNetworks: vi.fn(),
}));

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: new Proxy(
    {
      listBackupTargets: (...args) => fx.listBackupTargets(...args),
      listBackupSchedules: (...args) => fx.listBackupSchedules(...args),
      backupVerifyResults: (...args) => fx.backupVerifyResults(...args),
      createBackupSchedule: (...args) => fx.createBackupSchedule(...args),
      updateBackupSchedule: (...args) => fx.updateBackupSchedule(...args),
      listBackupJobs: (...args) => fx.listBackupJobs(...args),
      listBackupsOnTarget: (...args) => fx.listBackupsOnTarget(...args),
      listBackupChains: (...args) => fx.listBackupChains(...args),
      createBackupTarget: (...args) => fx.createBackupTarget(...args),
      updateBackupTarget: (...args) => fx.updateBackupTarget(...args),
      testBackupTarget: (...args) => fx.testBackupTarget(...args),
      restoreAsVM: (...args) => fx.restoreAsVM(...args),
      listVMs: (...args) => fx.listVMs(...args),
      listGroups: (...args) => fx.listGroups(...args),
      listPools: (...args) => fx.listPools(...args),
      listNetworks: (...args) => fx.listNetworks(...args),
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
      return 'admin';
    },
    get role() {
      return 'admin';
    },
    isAdmin: () => true,
    isOperator: () => true,
    isViewer: () => false,
    canMutate: () => true,
  },
}));

vi.mock('$lib/router.svelte.js', () => ({
  navigate: vi.fn(),
  getRoute: () => ({ name: 'backup', path: '/backup', params: {}, query: {} }),
}));

import Backup from '../routes/Backup.svelte';
import AddScheduleDialog from './components/AddScheduleDialog.svelte';
import { setLocale } from './i18n.svelte.js';
import { getToasts, dismiss } from './stores/toast.svelte.js';

const settle = async () => {
  for (let i = 0; i < 6; i++) {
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

function setSelect(el, value) {
  const opt = Array.from(el.options).find((o) => o.value === value);
  if (opt) opt.selected = true;
  el.value = value;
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

  Object.values(fx).forEach((fn) => fn.mockReset());
  fx.listBackupTargets.mockResolvedValue({ targets: [] });
  fx.listBackupSchedules.mockResolvedValue({ schedules: [] });
  fx.backupVerifyResults.mockResolvedValue({ results: [] });
  fx.createBackupSchedule.mockResolvedValue({});
  fx.updateBackupSchedule.mockResolvedValue({});
  fx.listBackupJobs.mockResolvedValue({ jobs: [] });
  fx.listBackupsOnTarget.mockResolvedValue({ backups: [], config: null });
  fx.listBackupChains.mockResolvedValue({ chains: [] });
  fx.createBackupTarget.mockResolvedValue({ id: 'pbs-1' });
  fx.updateBackupTarget.mockResolvedValue({ id: 'pbs-1' });
  fx.testBackupTarget.mockResolvedValue({ ok: true, message: 'PBS reachable' });
  fx.listVMs.mockResolvedValue([]);
  fx.listGroups.mockResolvedValue({ groups: [] });
  fx.listPools.mockResolvedValue([]);
  fx.listNetworks.mockResolvedValue([]);
});

describe('Backup restore verification', () => {
  const targets = [{ id: 'local', name: 'Local', type: 'local' }];

  it('creates a schedule with verification enabled', async () => {
    await mountComp(AddScheduleDialog, { open: true, targets });
    setInput(document.body.querySelector('#add-sched-name'), 'nightly');
    setSelect(document.body.querySelector('#add-sched-target'), 'local');
    document.body.querySelector('#add-sched-verify').click();
    findButtonByText(document.body, 'Add schedule').click();
    await settle();
    expect(fx.createBackupSchedule).toHaveBeenCalledWith(expect.objectContaining({ verify: true }));
  });

  it('edits an existing schedule and submits verification', async () => {
    fx.listBackupTargets.mockResolvedValue({ targets });
    fx.listBackupSchedules.mockResolvedValue({
      schedules: [
        {
          id: 'one',
          name: 'nightly',
          cron: '0 2 * * *',
          target_id: 'local',
          enabled: true,
          verify: true,
        },
      ],
    });
    await mountComp(Backup);
    findButtonByText(target, 'Schedules').click();
    await settle();
    findButtonByText(target, 'Edit schedule').click();
    await settle();
    expect(document.body.querySelector('#add-sched-verify').checked).toBe(true);
    findButtonByText(document.body, 'Save').click();
    await settle();
    expect(fx.updateBackupSchedule).toHaveBeenCalledWith(
      'one',
      expect.objectContaining({ verify: true })
    );
  });

  it('shows passed and partial verification results and error details', async () => {
    fx.backupVerifyResults.mockResolvedValue({
      results: [
        { vm: 'vm1', outcome: 'passed', started_at: '2026-01-01T00:00:00Z', duration_ms: 1200 },
        {
          vm: 'vm2',
          outcome: 'partial',
          started_at: '2026-01-01T00:00:00Z',
          duration_ms: 3000,
          error: 'agent unavailable',
        },
      ],
    });
    await mountComp(Backup);
    expect(target.textContent).toContain('passed');
    expect(target.textContent).toContain('partial');
    expect(target.textContent).toContain('guest agent did not respond');
    expect(target.textContent).toContain('agent unavailable');
  });

  it('shows an empty state without verification results', async () => {
    await mountComp(Backup);
    expect(target.textContent).toContain('No backup verifications yet.');
  });
});

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  target?.remove();
  document.body.innerHTML = '';
  for (const t of getToasts()) dismiss(t.id);
  vi.unstubAllGlobals();
});

describe('Backup PBS target UI', () => {
  it('shows PBS fields, hides path, tests and submits payload with type pbs and no path', async () => {
    await mountComp(Backup);

    findButtonByText(target, 'Create Target').click();
    await settle();

    const typeSelect = document.body.querySelector('#add-tgt-type');
    expect(typeSelect).not.toBeNull();
    expect(
      Array.from(typeSelect.options).some(
        (o) => o.value === 'pbs' && o.textContent.trim() === 'Proxmox Backup Server'
      )
    ).toBe(true);

    setSelect(typeSelect, 'pbs');
    await settle();

    expect(document.body.querySelector('#add-tgt-path')).toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-repo')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-ns')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-fp')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-auth-id')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-backup-id')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-pass')).not.toBeNull();
    expect(document.body.querySelector('#add-tgt-pbs-enc-key')).not.toBeNull();

    setInput(document.body.querySelector('#add-tgt-name'), 'pbs-main');
    setInput(document.body.querySelector('#add-tgt-pbs-repo'), 'backup@pbs@pbs.local:store');
    setInput(document.body.querySelector('#add-tgt-pbs-ns'), 'prod');
    setInput(document.body.querySelector('#add-tgt-pbs-fp'), 'aa:bb:cc');
    setInput(document.body.querySelector('#add-tgt-pbs-auth-id'), 'backup@pbs!tok');
    setInput(document.body.querySelector('#add-tgt-pbs-backup-id'), 'host-1');
    setInput(document.body.querySelector('#add-tgt-pbs-pass'), 's3cr3t');
    setInput(document.body.querySelector('#add-tgt-pbs-enc-key'), 'enc-key-val');

    findButtonByText(document.body, 'Test connection').click();
    await settle();

    expect(fx.testBackupTarget).toHaveBeenCalledOnce();
    const testPayload = fx.testBackupTarget.mock.calls[0][0];
    expect(testPayload.type).toBe('pbs');
    expect('path' in testPayload).toBe(false);
    expect(testPayload.repository).toBe('backup@pbs@pbs.local:store');
    expect(testPayload.namespace).toBe('prod');
    expect(testPayload.fingerprint).toBe('aa:bb:cc');
    expect(testPayload.auth_id).toBe('backup@pbs!tok');
    expect(testPayload.backup_id).toBe('host-1');
    expect(testPayload.password).toBe('s3cr3t');
    expect(testPayload.encryption_key).toBe('enc-key-val');
    expect(testPayload.enabled).toBe(true);
    expect(document.body.textContent).toContain('Connected: the target can be used.');

    const submitBtn = Array.from(document.body.querySelectorAll('button')).find(
      (b) => b.textContent.trim() === 'Create Target' && b.closest('[role="dialog"]')
    );
    expect(submitBtn).not.toBeUndefined();
    submitBtn.click();
    await settle();

    expect(fx.createBackupTarget).toHaveBeenCalledOnce();
    const createPayload = fx.createBackupTarget.mock.calls[0][0];
    expect(createPayload.type).toBe('pbs');
    expect('path' in createPayload).toBe(false);
    expect(createPayload.repository).toBe('backup@pbs@pbs.local:store');
    expect(createPayload.backup_id).toBe('host-1');
    expect(createPayload.password).toBe('s3cr3t');
    expect(createPayload.encryption_key).toBe('enc-key-val');
  });

  it('asks which instance to restore from a run with several', async () => {
    fx.listBackupTargets.mockResolvedValue({
      targets: [{ id: 'pbs-1', name: 'pbs', type: 'pbs', repository: 'r', enabled: true }],
    });
    fx.listBackupsOnTarget.mockResolvedValue({
      backups: [{ filename: 'webkvm-pbs-20261210T010000.000000000Z-abc123.pxar', size: 1 }],
    });
    fx.listVMs.mockResolvedValue([{ id: 'uuid-1', name: 'web' }]);
    const several = new Error('multiple VM archives');
    several.data = { code: 'restore_pick_vm', choices: ['uuid-1', 'db'] };
    fx.restoreAsVM.mockRejectedValueOnce(several).mockResolvedValueOnce({ job_id: 'j1' });
    await mountComp(Backup);
    findButtonByText(target, 'Files').click();
    await settle();
    Array.from(target.querySelectorAll('button'))
      .find((b) => b.textContent.trim() === 'Restore')
      .click();
    await settle();
    const submit = () =>
      Array.from(document.body.querySelectorAll('[role="dialog"] button'))
        .filter((b) => /Restore/.test(b.textContent))
        .at(-1)
        .click();
    submit();
    await settle();
    expect('vm' in fx.restoreAsVM.mock.calls[0][1]).toBe(false);
    const pick = document.body.querySelector('#restore-pick');
    expect(Array.from(pick.options).map((o) => o.textContent)).toEqual(['web', 'db']);
    expect(document.body.querySelector('#restore-name').value).toBe('web-restored');
    setSelect(pick, 'db');
    await settle();
    submit();
    await settle();
    expect(fx.restoreAsVM.mock.calls[1][1]).toMatchObject({ vm: 'db', name: 'db-restored' });
  });

  it('shows the deleted instances of a target and lets them go', async () => {
    fx.listVMs.mockResolvedValue([{ id: 'vm-1', name: 'web', state: 'running' }]);
    fx.listBackupTargets.mockResolvedValue({
      targets: [
        {
          id: 't1',
          name: 'Local',
          type: 'local',
          path: '/b',
          enabled: true,
          vm_filter: 'include',
          vm_ids: ['vm-1', 'gone-2'],
        },
      ],
    });
    await mountComp(Backup);
    findButtonByText(document.body, 'Edit').click();
    await settle();
    const row = [...document.body.querySelectorAll('label')].find((l) =>
      l.textContent.includes('It no longer exists')
    );
    expect(row.textContent).toContain('gone-2');
    row.querySelector('input').click();
    await settle();
    expect(document.body.textContent).not.toContain('It no longer exists');
    findButtonByText(document.body, 'Save').click();
    await settle();
    expect(fx.updateBackupTarget.mock.calls.at(-1)[1].vm_ids).toEqual(['vm-1']);
  });

  it('encrypts a target with a passphrase and switches it off explicitly', async () => {
    const base = { id: 't1', name: 'nas', type: 'local', path: '/mnt/nas', enabled: true };
    fx.listBackupTargets.mockResolvedValue({ targets: [{ ...base, encrypted: true }] });
    await mountComp(Backup);
    expect(document.body.textContent).toContain('Encrypted');

    const box = () => document.body.querySelector('[data-testid="target-encryption"]');
    const submit = async () => {
      Array.from(document.body.querySelectorAll('[role="dialog"] button'))
        .find((b) => /Save|Create Target/.test(b.textContent))
        .click();
      await settle();
    };
    const openEdit = async () => {
      findButtonByText(document.body, 'Edit').click();
      await settle();
    };

    // Editing without typing keeps the stored passphrase.
    await openEdit();
    expect(box().querySelector('input[type="checkbox"]').checked).toBe(true);
    await submit();
    let sent = fx.updateBackupTarget.mock.calls.at(-1)[1];
    expect('encryption_key' in sent).toBe(false);
    expect('clear_encryption' in sent).toBe(false);

    // A short passphrase never leaves the form.
    await openEdit();
    setInput(box().querySelector('#add-tgt-passphrase'), 'short');
    const before = fx.updateBackupTarget.mock.calls.length;
    await submit();
    expect(fx.updateBackupTarget.mock.calls.length).toBe(before);
    setInput(box().querySelector('#add-tgt-passphrase'), 'a long passphrase');
    await submit();
    sent = fx.updateBackupTarget.mock.calls.at(-1)[1];
    expect(sent.encryption_key).toBe('a long passphrase');

    await openEdit();
    box().querySelector('input[type="checkbox"]').click();
    await settle();
    await submit();
    sent = fx.updateBackupTarget.mock.calls.at(-1)[1];
    expect(sent.clear_encryption).toBe(true);
    expect('encryption_key' in sent).toBe(false);
  });

  it('validates repository and backup_id on PBS targets, renders repository on cards, masks secrets on edit, and disables verify in Files', async () => {
    fx.listBackupTargets.mockResolvedValue({
      targets: [
        {
          id: 'pbs-1',
          name: 'pbs-main',
          type: 'pbs',
          repository: 'backup@pbs@pbs.local:store',
          namespace: 'prod',
          backup_id: 'wk1',
          enabled: true,
          retention: { keep_last: 3 },
        },
      ],
    });
    fx.listBackupsOnTarget.mockResolvedValue({
      backups: [
        {
          filename: 'webkvm-host-20261210T010000.000000000Z-abc123-vm1.tar.zst',
          size: 1024,
          modified: '2026-12-10T01:00:00Z',
        },
      ],
      config: {
        filename: 'config/webkvm-config-latest.tar.zst',
        size: 512,
        modified: '2026-12-10T01:00:00Z',
      },
    });

    await mountComp(Backup);

    expect(target.textContent).toContain('backup@pbs@pbs.local:store');

    // Edit masks write-only secrets and omits empty secrets on save
    findButtonByText(target, 'Edit').click();
    await settle();

    const passInput = document.body.querySelector('#add-tgt-pbs-pass');
    const encInput = document.body.querySelector('#add-tgt-pbs-enc-key');
    expect(passInput.placeholder).toBe('••••••••');
    expect(encInput.placeholder).toBe('••••••••');

    setInput(document.body.querySelector('#add-tgt-pbs-backup-id'), 'bad id!');
    findButtonByText(document.body, 'Save').click();
    await settle();
    expect(fx.updateBackupTarget).not.toHaveBeenCalled();

    setInput(document.body.querySelector('#add-tgt-pbs-backup-id'), 'wk1_ok');
    findButtonByText(document.body, 'Save').click();
    await settle();

    expect(fx.updateBackupTarget).toHaveBeenCalledOnce();
    const updatePayload = fx.updateBackupTarget.mock.calls[0][1];
    expect(updatePayload.type).toBe('pbs');
    expect('path' in updatePayload).toBe(false);
    expect('password' in updatePayload).toBe(false);
    expect('encryption_key' in updatePayload).toBe(false);
    expect(updatePayload.enabled).toBe(true);
    expect(updatePayload.retention.keep_last).toBe(3);

    // Files tab disables Verify for PBS targets
    findButtonByText(target, 'Files').click();
    await settle();
    expect(target.textContent).toContain('Verification is executed by the PBS server');
    const verifyBtns = Array.from(target.querySelectorAll('button')).filter(
      (b) => b.textContent.trim() === 'Verify'
    );
    expect(verifyBtns.length).toBeGreaterThan(0);
    for (const btn of verifyBtns) {
      expect(btn.disabled).toBe(true);
    }
  });

  it('disables incremental mode in AddScheduleDialog for PBS targets', async () => {
    await mountComp(AddScheduleDialog, {
      open: true,
      targets: [{ id: 'pbs-1', name: 'pbs-main', type: 'pbs' }],
    });

    const targetSelect = document.body.querySelector('#add-sched-target');
    const modeSelect = document.body.querySelector('#add-sched-mode');
    setSelect(modeSelect, 'incremental');
    expect(modeSelect.value).toBe('incremental');

    setSelect(targetSelect, 'pbs-1');
    await settle();

    const incOpt = Array.from(modeSelect.options).find((o) => o.value === 'incremental');
    expect(incOpt.disabled).toBe(true);
    expect(modeSelect.value).toBe('full');
    expect(document.body.textContent).toContain(
      'Incremental mode is not available for PBS targets'
    );
  });

  it('calls /api/backup/targets/test with the full PBS payload', async () => {
    const actual = await vi.importActual('$lib/stores/auth.svelte.js');
    const calls = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((url, opts) => {
        calls.push({ url: String(url), method: opts?.method || 'GET', body: opts?.body || '' });
        return Promise.resolve(
          new Response(JSON.stringify({ ok: true, message: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        );
      })
    );

    const payload = {
      name: 'pbs-main',
      type: 'pbs',
      repository: 'backup@pbs@pbs.local:store',
      namespace: 'prod',
      fingerprint: 'aa:bb',
      auth_id: 'backup@pbs!tok',
      backup_id: 'wk',
      password: 'pw',
      encryption_key: 'ek',
      enabled: true,
      retention: { keep_last: 5, keep_days: 0, keep_daily: 0, keep_weekly: 0, keep_monthly: 0 },
    };
    await actual.api.testBackupTarget(payload);

    expect(calls).toEqual([
      {
        url: '/api/backup/targets/test',
        method: 'POST',
        body: JSON.stringify(payload),
      },
    ]);
  });
});
