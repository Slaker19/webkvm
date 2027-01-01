import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({ networks: [], zimaOS: false }));
vi.mock('$lib/platform.js', () => ({
  get zimaOS() {
    return fx.zimaOS;
  },
}));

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
    auth: { user: { role: 'admin' }, role: 'admin', isAdmin: () => true, canMutate: () => true },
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
    fx.zimaOS = false;
  });

  it('keeps native networks and removes host mutations on ZimaOS', async () => {
    fx.zimaOS = true;
    fx.networks = [];
    await open('Create Network');
    expect([...target.querySelectorAll('#net-backend option')].map((o) => o.value)).toEqual([
      'libvirt',
      'incus',
    ]);
    expect(target.querySelector('#net-mode option[value="direct"]')).toBeNull();
    expect(button('Create Direct Bridge')).toBeUndefined();
  });
  it('proposes NAT with addresses for the first network', async () => {
    fx.networks = [];
    await open('Create Network');
    expect(target.querySelector('#net-mode').value).toBe('nat');
    expect(target.querySelector('#net-cidr').value).toMatch(/\/24$/);
  });

  it('moves the proposed DHCP range with the CIDR, not a range the user wrote', async () => {
    fx.networks = [];
    await open('Create Network');
    const field = (id) => target.querySelector('#' + id);
    const write = async (id, value) => {
      field(id).value = value;
      field(id).dispatchEvent(new Event('input', { bubbles: true }));
      await settle();
    };
    await write('net-cidr', '10.40.0.0/25');
    expect(field('net-dhcp-start').value).toBe('10.40.0.2');
    expect(field('net-dhcp-end').value).toBe('10.40.0.126');
    await write('net-dhcp-start', '10.40.0.50');
    await write('net-cidr', '10.40.0.0/24');
    expect(field('net-dhcp-start').value).toBe('10.40.0.50');
    expect(field('net-dhcp-end').value).toBe('10.40.0.254');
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
