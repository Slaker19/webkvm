import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from 'svelte';
import Status from '../routes/Status.svelte';
import { setLocale } from './i18n.svelte.js';

const api = vi.hoisted(() => ({
  systemStatus: vi.fn(),
  systemUpdate: vi.fn(),
  systemLogs: async () => '',
  systemBackups: async () => ({ mounted: false, backups: [] }),
  hostMetrics: async () => null,
  listActiveAlerts: async () => ({ alerts: [] }),
  listBackupJobs: async () => ({ jobs: [] }),
  listIncidents: async () => ({ incidents: [] }),
  listNotifyEvents: async () => ({ events: [] }),
}));

vi.mock('$lib/stores/auth.svelte.js', () => ({ api, auth: { isAdmin: () => true } }));
vi.mock('$lib/stores/capabilities.svelte.js', () => ({
  capabilities: { loaded: false },
  loadCapabilities: () => {},
}));

const target = document.createElement('div');
let app;

function showStatus(update) {
  api.systemStatus.mockResolvedValue({
    backend: { version: '0.1.16-rc8' },
    host: { hostname: 'test' },
    disk: {},
    load: {},
    platform: { nested_virt: {}, iommu: {} },
    ...update,
  });
  document.body.appendChild(target);
  app = mount(Status, { target });
}

const findButton = (root, text) =>
  [...root.querySelectorAll('button')].find((button) => button.textContent.includes(text));

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  target.remove();
  api.systemStatus.mockReset();
  api.systemUpdate.mockReset();
  setLocale('en');
});

describe.each([
  ['en', 'Could not check for updates', 'Up to date', 'Rebuild from source'],
  [
    'es',
    'No se pudo comprobar si hay actualizaciones',
    'Actualizado',
    'Recompilar desde el código',
  ],
  [
    'ca',
    'No s’ha pogut comprovar si hi ha actualitzacions',
    'Actualitzat',
    'Recompila des del codi',
  ],
])('Status update check (%s)', (locale, failed, current, rebuild) => {
  it('distinguishes a failed release lookup from a current installation', async () => {
    setLocale(locale);
    showStatus({ update_mode: 'release', update_check_ok: false, update_available: false });
    await vi.waitFor(() => expect(target.textContent).toContain(failed));
    expect(target.textContent).not.toContain(current);
  });

  it('shows that the installation is current only after a successful check', async () => {
    setLocale(locale);
    showStatus({ update_mode: 'release', update_check_ok: true, update_available: false });
    await vi.waitFor(() => expect(target.textContent).toContain(current));
    expect(target.textContent).not.toContain(failed);
  });

  it('keeps the manual rebuild when the upstream is unknown', async () => {
    setLocale(locale);
    showStatus({ update_mode: 'source', update_check_ok: false, update_available: false });
    await vi.waitFor(() => expect(findButton(target, rebuild)).toBeDefined());
    expect(target.textContent).toContain(failed);
    findButton(target, rebuild).click();
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).not.toBeNull());
    expect(api.systemUpdate).not.toHaveBeenCalled();
  });
});

it('retries a slow release check instead of leaving the failure on screen', async () => {
  // The backend check runs with a 2s timeout, so a cold GitHub lookup made the
  // card read "Could not check" until the operator pressed Refresh.
  const base = {
    backend: { version: '0.1.20' },
    host: { hostname: 'test' },
    disk: {},
    load: {},
    platform: { nested_virt: {}, iommu: {} },
    update_mode: 'release',
    update_available: false,
  };
  api.systemStatus
    .mockResolvedValueOnce({ ...base, update_check_ok: false })
    .mockResolvedValue({ ...base, update_check_ok: true });
  document.body.appendChild(target);
  app = mount(Status, { target });
  await vi.waitFor(() => expect(target.textContent).toContain('Up to date'), { timeout: 9000 });
  expect(api.systemStatus.mock.calls.length).toBeGreaterThan(1);
}, 12000);

it('shows only the release tag and asks for confirmation before starting the update', async () => {
  showStatus({
    update_mode: 'release',
    update_check_ok: true,
    update_available: true,
    latest_version: '0.1.16',
    latest_commit: 'bbbbbbb',
  });
  await vi.waitFor(() => expect(findButton(target, 'Update to v0.1.16')).toBeDefined());
  expect(target.textContent).toContain('v0.1.16 available');
  expect(target.textContent).not.toContain('bbbbbbb');
  findButton(target, 'Update to v0.1.16').click();
  await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')).not.toBeNull());
  const dialog = document.querySelector('[role="dialog"]');
  expect(dialog.textContent).toContain('Update to v0.1.16?');
  expect(api.systemUpdate).not.toHaveBeenCalled();
  api.systemUpdate.mockResolvedValue({ mode: 'release', log: '/tmp/update.log' });
  findButton(dialog, 'Update').click();
  expect(api.systemUpdate).toHaveBeenCalledOnce();
});

it('points container installs to the App Store instead of an in-app update', async () => {
  showStatus({
    update_mode: 'container',
    update_check_ok: true,
    update_available: true,
    latest_version: '0.1.26',
  });
  await vi.waitFor(() => expect(target.textContent).toContain('Update from the ZimaOS App Store'));
  expect(target.textContent).toContain('v0.1.26 available');
  expect(findButton(target, 'Update')).toBeUndefined();
  expect(api.systemUpdate).not.toHaveBeenCalled();
});

it('shows the upstream commit for a source update without displaying a release tag', async () => {
  showStatus({
    update_mode: 'source',
    update_check_ok: true,
    update_available: true,
    latest_version: '0.1.99-fix02',
    latest_commit: 'aaaaaaa',
  });
  await vi.waitFor(() => expect(findButton(target, 'Rebuild from source')).toBeDefined());
  expect(target.textContent).toContain('aaaaaaa');
  expect(target.textContent).not.toContain('0.1.99');
});
