import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

vi.mock('$lib/platform.js', () => ({ zimaOS: true }));

const fx = vi.hoisted(() => ({
  vm: null,
  calls: [],
  ticketError: null,
  nics: [],
  guestError: null,
}));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = new Proxy(
    {
      getVM: (...a) => {
        fx.calls.push(['getVM', ...a]);
        return Promise.resolve(fx.vm);
      },
      listNodes: () =>
        Promise.resolve({
          nodes: [
            {
              id: 'n1',
              name: 'kvm-b',
              type: 'remote',
              enabled: true,
              status: 'online',
              uri: 'qemu+ssh://root@10.0.0.9/system',
              ui_url: 'https://192.168.1.9:8080',
            },
          ],
        }),
      getIncusClusterMembers: () =>
        Promise.resolve({
          members: [
            { name: 'm1', status: 'Online' },
            { name: 'm2', status: 'Online' },
          ],
        }),
      getVNCTicket: () =>
        fx.ticketError ? Promise.reject(fx.ticketError) : Promise.resolve({ vnc_ticket: 'T' }),
      getConsoleTicket: () => Promise.resolve({ ticket: 'S' }),
      createNetIface: (id, payload) => {
        fx.nics.push(payload);
        return Promise.resolve({ status: 'attached' });
      },
      getVMMetrics: (...a) => {
        fx.calls.push(['getVMMetrics', ...a]);
        return Promise.reject(new Error('x'));
      },
      getGuestInfo: () =>
        fx.guestError ? Promise.reject(fx.guestError) : Promise.resolve({ available: false }),
      listSnapshots: (...a) => {
        fx.calls.push(['listSnapshots', ...a]);
        return Promise.resolve([]);
      },
      getBootDevice: () => Promise.resolve({ boot_device: 'hd' }),
      getVMMeta: () => Promise.resolve({}),
      getVMFirewall: () => {
        fx.calls.push(['firewall']);
        return Promise.reject(new Error('x'));
      },
      createDisk: (id, payload) => {
        fx.calls.push(['createDisk', id, payload]);
        return Promise.resolve({});
      },
      getVMSchedule: () => Promise.reject(new Error('x')),
      me: () => Promise.resolve({ allowed_networks: [] }),
      getSPICEUrl: () => '/api/vms/v1/spice?node=kvm-b&hv=kvm',
      getVNCWsUrl: () => 'ws://x/vnc',
      getSerialWsUrl: () => 'ws://x/serial',
    },
    {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (typeof prop !== 'string') return undefined;
        return () => Promise.resolve([]);
      },
    }
  );
  const auth = new Proxy(
    { user: 'admin', role: 'admin' },
    {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (typeof prop !== 'string') return undefined;
        return () => true;
      },
    }
  );
  return { api, auth };
});
vi.mock('$lib/router.svelte.js', () => ({
  navigate: vi.fn(),
  getRoute: () => ({ name: 'vm-detail', path: '/vms/v1', params: { id: 'v1' }, query: {} }),
}));
vi.mock('$lib/stores/events.svelte.js', () => ({
  events: { onVmMetrics: () => () => {}, onVmState: () => () => {} },
}));
vi.mock('@novnc/novnc', () => ({
  default: class {
    addEventListener() {}
    disconnect() {}
  },
}));

import VmDetail from '../routes/VmDetail.svelte';

const settle = async () => {
  for (let i = 0; i < 12; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};

let target, app;
async function open(props) {
  target = document.createElement('div');
  document.body.appendChild(target);
  app = mount(VmDetail, { target, props });
  await settle();
}

beforeEach(() => {
  localStorage.setItem('webkvm.locale', 'en');
  fx.calls = [];
  // Incus container on another member of the local Incus cluster: no
  // node_id (not a registered remote endpoint), node = member name.
  fx.vm = {
    id: 'n8n',
    name: 'n8n',
    type: 'container',
    hypervisor: 'incus',
    state: 'running',
    node: 'node-a',
    autostart: true,
    disks: [],
    networks: [],
  };
});
afterEach(async () => {
  if (app) await unmount(app);
  target?.remove();
  app = null;
});

describe('VmDetail for an Incus container on another cluster member', () => {
  it('mounts a pool directory without KVM options and skips host firewall requests', async () => {
    fx.vm.networks = [{ mac: '52:54:00:00:00:01', network: 'lan', link_state: 'up' }];
    await open({ vmId: 'n8n' });
    expect(fx.calls).not.toContainEqual(['firewall']);
    expect(target.textContent).not.toContain('Disconnect cable');
    const buttons = () => [...document.querySelectorAll('button')];
    buttons()
      .find((b) => b.textContent.includes('Mount directory'))
      .click();
    await settle();
    expect(document.querySelector('#adisk-type')).toBeNull();
    for (const [id, value] of [
      ['mount-source', '/pool/data'],
      ['mount-path', '/mnt/data'],
    ]) {
      const input = document.getElementById(id);
      input.value = value;
      input.dispatchEvent(new Event('input', { bubbles: true }));
    }
    flushSync();
    buttons()
      .find((b) => b.closest('[role="dialog"]') && b.textContent.trim() === 'Add')
      .click();
    await settle();
    expect(fx.calls).toContainEqual([
      'createDisk',
      'n8n',
      { device: 'disk', source: '/pool/data', path: '/mnt/data', shift: true },
    ]);
  });
  it('lists snapshots with node + hv=incus', async () => {
    await open({ vmId: 'n8n', node: 'node-a', hv: 'incus' });
    expect(fx.calls).toContainEqual(['getVM', 'n8n', 'node-a', 'incus']);
    expect(fx.calls).toContainEqual(['listSnapshots', 'n8n', 'node-a', 'incus']);
  });

  it('has a snapshots tab and no guest agent tab', async () => {
    await open({ vmId: 'n8n', node: 'node-a', hv: 'incus' });
    const tabs = [...target.querySelectorAll('[role=tab]')].map((b) => b.textContent.trim());
    expect(tabs).toContain('Snapshots');
    expect(tabs).not.toContain('Guest / OS');
    expect(target.querySelector('#guest')).toBeNull();
    expect(target.textContent).not.toContain('Include RAM');
    // The button in the side panel opens the form on its first tab.
    [...target.querySelectorAll('button')]
      .filter((b) => b.textContent.trim() === 'Edit Settings')
      .at(-1)
      .click();
    await settle();
    expect(target.querySelector('#edit-name')).not.toBeNull();
  });

  it('uses container wording for delete and autostart', async () => {
    await open({ vmId: 'n8n', node: 'node-a', hv: 'incus' });
    const text = target.textContent;
    expect(text).toContain('Delete container');
    expect(text).not.toContain('Delete VM');
    expect(text).not.toContain('libvirtd');
    expect(text).toContain('Incus starts this container automatically when the host boots');
  });

  it('keeps VM wording for a KVM VM', async () => {
    fx.vm = { ...fx.vm, id: 'v1', name: 'v1', type: 'vm', hypervisor: 'kvm', node: '' };
    await open({ vmId: 'v1' });
    const text = target.textContent;
    expect(text).toContain('Delete VM');
    expect(text).toContain('libvirtd starts this VM automatically');
  });
});
