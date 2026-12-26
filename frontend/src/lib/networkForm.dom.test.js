import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({ networks: [] }));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const nic = { name: 'eth0', type: 'ethernet', state: 'up', ipv4: '192.0.2.10/24' };
  const api = new Proxy(
    {
      listNetworks: () => Promise.resolve(fx.networks),
      listHostInterfaces: () => Promise.resolve([nic]),
    },
    {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (typeof prop !== 'string') return undefined;
        return () => Promise.resolve([]);
      },
    }
  );
  return {
    api,
    auth: { user: { role: 'admin' }, role: 'admin', isAdmin: () => true, canManageVMs: () => true },
  };
});

import Networks from '../routes/Networks.svelte';

const settle = async () => {
  for (let i = 0; i < 8; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};

describe('New network form', () => {
  let target, app;

  const button = (label) =>
    [...target.querySelectorAll('button')].find((b) => b.textContent.trim() === label);

  async function open(label) {
    app = mount(Networks, { target });
    await settle();
    button(label).click();
    await settle();
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
  });

  afterEach(() => {
    unmount(app);
    target.remove();
  });

  it('proposes NAT with addresses for the first network', async () => {
    fx.networks = [];
    await open('Create Network');
    expect(target.querySelector('#net-mode').value).toBe('nat');
    expect(target.querySelector('#net-cidr').value).toMatch(/\/24$/);
  });

  it('proposes a pure switch when there is a network already', async () => {
    fx.networks = [{ name: 'lan', kind: 'nat', active: true, cidr: '10.20.0.0/24', dhcp: true }];
    await open('Create Network');
    expect(target.querySelector('#net-mode').value).toBe('l2');
  });

  it('opens a direct bridge with the chosen interface and its warning', async () => {
    fx.networks = [];
    await open('Create Direct Bridge');
    expect(target.querySelector('#net-mode').value).toBe('direct');
    expect(target.querySelector('#net-direct-iface').value).toBe('eth0');
    // eth0 has the address of the server: the bridge is not made again at boot.
    expect(target.querySelector('#net-autostart').disabled).toBe(true);
  });
});
