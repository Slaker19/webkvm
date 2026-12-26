import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

// WebKVM makes no network on its own, so a new host has none: the wizard says
// it on the Network step instead of failing when the VM is created.
const fx = vi.hoisted(() => ({ networks: [], admin: true }));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = new Proxy(
    {
      listPools: () =>
        Promise.resolve([{ name: 'webkvm-disks', purpose: 'disk', state: 'active' }]),
      listNetworks: () =>
        fx.networks ? Promise.resolve(fx.networks) : Promise.reject(new Error('no answer')),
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
    auth: {
      user: { role: 'admin' },
      role: 'admin',
      isAdmin: () => fx.admin,
      canManageVMs: () => true,
    },
  };
});

vi.mock('$lib/router.svelte.js', () => ({
  getRoute: () => ({ query: {} }),
  navigate: () => {},
}));

import VmCreate from '../routes/VmCreate.svelte';

const settle = async () => {
  for (let i = 0; i < 8; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};

describe('Network step of the wizard', () => {
  let target, app;

  const tab = (label) =>
    [...target.querySelectorAll('button')].find((b) =>
      new RegExp(`\\b${label}\\b`).test(b.textContent)
    );

  async function openNetworkStep() {
    app = mount(VmCreate, { target });
    await settle();
    tab('Identity').click();
    await settle();
    const name = target.querySelector('input[name="name"], #vm-name, input');
    name.value = 'vm-1';
    name.dispatchEvent(new Event('input', { bubbles: true }));
    await settle();
    tab('Network').click();
    await settle();
  }

  beforeEach(() => {
    fx.admin = true;
    target = document.createElement('div');
    document.body.appendChild(target);
  });

  afterEach(() => {
    if (app) unmount(app);
    app = null;
    target.remove();
  });

  it('says that there is no network and where to make one', async () => {
    fx.networks = [];
    await openNetworkStep();
    expect(target.querySelector('[data-testid="no-networks"]')).not.toBeNull();
    expect(target.querySelector('a[href="#/networks"]')).not.toBeNull();
    tab('Review').click();
    await settle();
    expect(target.querySelector('[data-testid="no-networks"]')).not.toBeNull();
  });

  it('sends who cannot make networks to an administrator', async () => {
    fx.networks = [];
    fx.admin = false;
    await openNetworkStep();
    expect(target.querySelector('a[href="#/networks"]')).toBeNull();
    expect(target.textContent).toContain('Ask an administrator');
  });

  it('asks for one when none is on the LAN', async () => {
    fx.networks = [{ name: 'incusbr0', kind: 'nat', bridge: 'incusbr0' }];
    await openNetworkStep();
    expect(target.querySelector('[data-testid="no-networks"]')).toBeNull();
    expect(target.textContent).toContain('Choose a network');
  });

  it('takes the bridge of the host', async () => {
    fx.networks = [{ name: 'br0', kind: 'direct', bridge: 'br0' }];
    await openNetworkStep();
    expect(target.textContent).not.toContain('Choose a network');
    tab('Review').click();
    await settle();
    expect(target.textContent).not.toContain('Choose a network');
  });

  it('does not say that there are none when it does not know', async () => {
    fx.networks = null;
    await openNetworkStep();
    expect(target.querySelector('[data-testid="no-networks"]')).toBeNull();
  });
});
