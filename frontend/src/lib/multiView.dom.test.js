import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import MultiView from '../routes/MultiView.svelte';
import { setLocale, t } from '$lib/i18n.svelte.js';

const listVMs = vi.hoisted(() =>
  vi.fn().mockResolvedValue([
    {
      id: 'vm-1',
      name: 'station-1',
      state: 'shutoff',
      vcpus: 2,
      ram_mb: 2048,
      type: 'kvm',
    },
  ])
);

const getVNCTicket = vi.hoisted(() => vi.fn().mockResolvedValue({ vnc_ticket: 'vt-tok' }));
const getVNCWsUrl = vi.hoisted(() =>
  vi.fn((id, ticket, node, hv) => `wss://host/api/vms/${id}/vnc?vt=${ticket}&node=${node}&hv=${hv}`)
);

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: {
    listVMs,
    getVncTicket: vi.fn().mockResolvedValue({ ticket: 't1' }),
    getVNCTicket,
    getVNCWsUrl,
  },
}));

const settle = async () => {
  await new Promise((r) => setTimeout(r, 0));
  flushSync();
};

describe('MultiView accessibility and i18n', () => {
  let target;
  let app;

  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem('webkvm.multiview.selected', JSON.stringify(['vm-1']));
    setLocale('en');
    target = document.createElement('div');
    document.body.appendChild(target);
  });

  afterEach(async () => {
    if (app) {
      await unmount(app);
      app = null;
    }
    target?.remove();
    localStorage.clear();
    setLocale('en');
  });

  it('gives a single station the entire grid without overwriting the preferred columns', async () => {
    localStorage.setItem('webkvm.multiview.cols.v3', '4');
    app = mount(MultiView, { target });
    await settle();
    const grid = target.querySelector('[style*="grid-template-columns"]');
    expect(grid.style.gridTemplateColumns).toContain('repeat(1,');
    expect(localStorage.getItem('webkvm.multiview.cols.v3')).toBe('4');
  });

  it('exposes accessible broadcast trigger, menu, and tile action labels in spacious mode', async () => {
    app = mount(MultiView, { target });
    await settle();

    const broadcastBtn = target.querySelector(`button[aria-label="${t('multiview.broadcast')}"]`);
    expect(broadcastBtn).not.toBeNull();
    expect(broadcastBtn.getAttribute('aria-expanded')).toBe('false');

    broadcastBtn.click();
    flushSync();

    expect(broadcastBtn.getAttribute('aria-expanded')).toBe('true');
    for (const actionKey of [
      'multiview.broadcastStartOff',
      'multiview.broadcastReconnect',
      'multiview.broadcastCtrlAltDel',
    ]) {
      expect(
        [...target.querySelectorAll('button')].some((b) => b.textContent.includes(t(actionKey)))
      ).toBe(true);
    }

    for (const labelKey of [
      'multiview.compactToolbar',
      'multiview.maximizeStation',
      'multiview.popoutTitle',
      'multiview.reconnectTitle',
      'multiview.ctrlAltDelTitle',
      'multiview.powerOnStationTitle',
      'multiview.removeTitle',
    ]) {
      expect(target.querySelector(`button[aria-label="${t(labelKey)}"]`)).not.toBeNull();
    }
  });

  it('uses localized column titles and accessible controls in compact toolbar mode', async () => {
    localStorage.setItem('webkvm.multiview.compact.v1', 'true');
    app = mount(MultiView, { target });
    await settle();

    const col2Btn = target.querySelector(
      `button[aria-label="${t('multiview.colTwoDefaultTitle')}"]`
    );
    expect(col2Btn).not.toBeNull();
    expect(col2Btn.getAttribute('title')).toBe(t('multiview.colTwoDefaultTitle'));
    expect(col2Btn.getAttribute('title')).not.toContain('Defecto');
    expect(col2Btn.getAttribute('aria-pressed')).toBe('true');

    const broadcastBtn = target.querySelector(`button[aria-label="${t('multiview.broadcast')}"]`);
    expect(broadcastBtn).not.toBeNull();
    expect(broadcastBtn.getAttribute('aria-expanded')).toBe('false');

    expect(
      target.querySelector(`button[aria-label="${t('multiview.expandToolbar')}"]`)
    ).not.toBeNull();
    expect(
      target.querySelector(`button[aria-label="${t('multiview.fullscreenTitle')}"]`)
    ).not.toBeNull();
    expect(
      target.querySelector(`input[type="range"][aria-label="${t('multiview.heightTooltip')}"]`)
    ).not.toBeNull();
  });

  it('uses RemoteVncConsole for remote-node VMs and iframe for local VMs', async () => {
    listVMs.mockResolvedValueOnce([
      {
        id: 'vm-local',
        name: 'vm-local',
        state: 'running',
        vcpus: 2,
        ram_mb: 2048,
        type: 'kvm',
      },
      {
        id: 'Ubuntu-Harrnes',
        name: 'Ubuntu-Harrnes',
        state: 'running',
        vcpus: 4,
        ram_mb: 4096,
        type: 'kvm',
        hypervisor: 'kvm',
        node: 'webkvm2',
        node_id: 'node-2',
      },
    ]);

    app = mount(MultiView, { target });
    await settle();
    await settle();

    expect(getVNCTicket).toHaveBeenCalledWith('vm-local', '', '');
    expect(getVNCTicket).toHaveBeenCalledWith('Ubuntu-Harrnes', 'webkvm2', 'kvm');

    // Local VM keeps /console/ iframe
    expect(target.querySelector('iframe[data-vm-id="vm-local"]')).not.toBeNull();
    // Remote VM must NOT use /console/ iframe; it uses RemoteVncConsole
    expect(target.querySelector('iframe[data-vm-id="Ubuntu-Harrnes"]')).toBeNull();
    expect(target.querySelector('[data-testid="remote-vnc-screen"]')).not.toBeNull();
  });
});
