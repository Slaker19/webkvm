import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({ created: [] }));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = new Proxy(
    {
      listPools: () =>
        Promise.resolve([
          { name: 'default', purpose: 'container', state: 'active', hypervisor: 'incus' },
        ]),
      listNetworks: () => Promise.resolve([{ name: 'casa', kind: 'nat', bridge: 'casa' }]),
      listIncusImages: () =>
        Promise.resolve({
          incus_enabled: true,
          images: [
            {
              ref: 'images:alpine/3.24/cloud',
              label: 'Alpine Linux 3.24',
              distro: 'alpine',
              category: 'popular',
              arch: 'x86_64',
              description: '',
            },
          ],
        }),
      createVM: (payload) => {
        fx.created.push(payload);
        return Promise.resolve({ id: 'incus:ct', name: payload.name, password: 'Secreta-1' });
      },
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

vi.mock('$lib/router.svelte.js', () => ({
  getRoute: () => ({ query: {} }),
  navigate: () => {},
}));

import VmCreate from '../routes/VmCreate.svelte';

const settle = async () => {
  for (let i = 0; i < 10; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};

describe('Container wizard', () => {
  let target, app;
  const button = (re) => [...target.querySelectorAll('button')].find((b) => re.test(b.textContent));
  const type = async (sel, value) => {
    const el = target.querySelector(sel);
    el.value = value;
    el.dispatchEvent(new Event('input', { bubbles: true }));
    await settle();
  };

  beforeEach(() => {
    fx.created = [];
    target = document.createElement('div');
    document.body.appendChild(target);
  });

  afterEach(() => {
    if (app) unmount(app);
    app = null;
    target.remove();
  });

  // It used to make a user "ubuntu" that nobody had asked for, on Alpine too.
  it('gives the password to root when there is no user', async () => {
    app = mount(VmCreate, { target });
    await settle();
    button(/Container \(Incus/).click();
    await settle();
    button(/Alpine Linux 3\.24/).click();
    await settle();
    button(/Identity/).click();
    await settle();
    await type('input[name="name"], #vm-name, input[type="text"]', 'ct-1');
    await type('#lxc-ci-pass', 'Secreta-1');
    button(/Review/).click();
    await settle();
    expect(target.textContent).toMatch(/Network\s*casa/);
    button(/Create Container/).click();
    await settle();
    expect(fx.created).toHaveLength(1);
    expect(fx.created[0].cloud_init.password).toBe('Secreta-1');
    expect(fx.created[0].cloud_init.user).toBeUndefined();
    const dialog = document.querySelector('[role="dialog"]');
    expect(dialog.textContent).toContain('root');
    expect(document.body.textContent).not.toContain('ubuntu');
  });
});
