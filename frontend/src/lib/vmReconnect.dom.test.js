import { beforeEach, afterEach, describe, it, expect, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  list: [],
  vm: null,
  meta: {},
  calls: [],
  hold: false,
  release: null,
}));
vi.mock('$lib/stores/auth.svelte.js', () => ({
  auth: {
    isLoggedIn: true,
    mustChangePassword: false,
    role: 'viewer',
    isAdmin: () => false,
    isOperator: () => false,
    isViewer: () => true,
    canMutate: () => false,
  },
  api: new Proxy(
    {
      listVMs: (opts) => {
        fx.calls.push(['listVMs', opts]);
        if (opts?.scope === 'local') return Promise.resolve(fx.list);
        const data = fx.list;
        return fx.hold
          ? new Promise((resolve) => {
              fx.release = () => resolve(data);
            })
          : Promise.resolve(data);
      },
      getVM: (...args) => {
        fx.calls.push(['getVM', ...args]);
        const data = fx.vm;
        return fx.hold
          ? new Promise((resolve) => {
              fx.release = () => resolve(data);
            })
          : Promise.resolve(data);
      },
      listNodes: () => Promise.resolve({ nodes: [] }),
      listGroups: () => Promise.resolve({ groups: [] }),
      getBootDevice: () => Promise.resolve({ boot_device: 'hd' }),
      getVMMeta: () => Promise.resolve(fx.meta),
      me: () => Promise.resolve({ allowed_networks: [] }),
    },
    {
      get: (target, key) => (key in target ? target[key] : () => Promise.resolve([])),
    }
  ),
}));
vi.mock('$lib/router.svelte.js', () => ({
  navigate: vi.fn(),
  getRoute: () => ({ name: 'vms', params: {}, query: {} }),
}));
vi.mock('@novnc/novnc', () => ({
  default: class {
    addEventListener() {}
    disconnect() {}
  },
}));

import VmList from '../routes/VmList.svelte';
import VmDetail from '../routes/VmDetail.svelte';
import { events } from './stores/events.svelte.js';

class Source {
  static instances = [];
  listeners = {};
  closed = false;
  constructor() {
    Source.instances.push(this);
  }
  addEventListener(type, fn) {
    this.listeners[type] = fn;
  }
  close() {
    this.closed = true;
  }
  emit(type, data) {
    this.listeners[type]?.({ data: JSON.stringify(data) });
  }
}
const settle = async () => {
  for (let i = 0; i < 12; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};
let app, target;
beforeEach(() => {
  vi.stubGlobal('EventSource', Source);
  Source.instances = [];
  fx.calls = [];
  fx.meta = {};
  fx.hold = false;
  fx.release = null;
  fx.vm = {
    id: 'v1',
    name: 'before',
    type: 'vm',
    hypervisor: 'kvm',
    state: 'shutoff',
    vcpus: 1,
    ram_mb: 512,
    disks: [],
    networks: [],
    node: 'remote',
    node_id: 'n1',
  };
  fx.list = [fx.vm];
  localStorage.setItem('webkvm.locale', 'en');
  target = document.createElement('div');
  document.body.appendChild(target);
});
afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  events.disconnect();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  target.remove();
});
async function reconnect() {
  vi.useFakeTimers();
  Source.instances.at(-1).emit('error');
  await vi.advanceTimersByTimeAsync(1000);
  Source.instances.at(-1).emit('open');
  vi.useRealTimers();
  await settle();
}

describe.each([
  ['list', VmList, {}, 'listVMs'],
  ['detail', VmDetail, { vmId: 'v1', node: 'remote', hv: 'kvm' }, 'getVM'],
])('SSE reconnect: %s', (_name, Component, props, method) => {
  const reads = () => fx.calls.filter(([name, opts]) => name === method && opts?.scope !== 'local');
  async function open() {
    app = mount(Component, { target, props });
    await settle();
    events.connect();
    events.connect();
    expect(Source.instances).toHaveLength(1);
    Source.instances[0].emit('open');
    await settle();
  }
  it('recovers missed snapshots once, using the existing connection and preserving viewer/node context', async () => {
    await open();
    expect(reads()).toHaveLength(1);
    if (method === 'listVMs') {
      [...target.querySelectorAll('button[aria-pressed]')]
        .find((button) => button.textContent.trim().startsWith('remote'))
        .click();
      await settle();
    }
    fx.vm = { ...fx.vm, name: 'after', state: 'crashed' };
    fx.list = [fx.vm];
    await reconnect();
    expect(target.textContent).toContain('after');
    expect(target.textContent).toContain('crashed');
    expect(reads()).toHaveLength(2);
    expect(Source.instances).toHaveLength(2);
    expect(Source.instances[0].closed).toBe(true);
    Source.instances[1].emit('open');
    Source.instances[1].emit('connected');
    await settle();
    expect(reads()).toHaveLength(2);
    if (method === 'getVM') expect(reads()[1]).toEqual(['getVM', 'v1', 'remote', 'kvm']);
    else
      expect(
        [...target.querySelectorAll('button[aria-pressed=true]')].some((button) =>
          button.textContent.trim().startsWith('remote')
        )
      ).toBe(true);
    expect(target.textContent).not.toContain('Force stop');
  });
  it('queues one fresh snapshot behind an in-flight load and drops queued work on unmount', async () => {
    fx.hold = true;
    await open();
    const releaseOld = fx.release;
    fx.vm = { ...fx.vm, name: 'after' };
    fx.list = [fx.vm];
    await reconnect();
    await reconnect();
    expect(reads()).toHaveLength(1);
    fx.hold = false;
    releaseOld();
    await settle();
    expect(reads()).toHaveLength(2);
    expect(target.textContent).toContain('after');
    fx.hold = true;
    await reconnect();
    const releasePending = fx.release;
    await reconnect();
    const count = reads().length;
    await unmount(app);
    app = null;
    fx.hold = false;
    releasePending();
    await settle();
    await reconnect();
    expect(reads()).toHaveLength(count);
  });

  it('does not let an older reconnect snapshot overwrite a newer live state event', async () => {
    await open();
    fx.hold = true;
    await reconnect();
    const releaseSnapshot = fx.release;
    fx.vm = { ...fx.vm, name: 'after', state: 'crashed' };
    fx.list = [fx.vm];
    Source.instances.at(-1).emit('vm.state', { vm_id: 'v1', name: 'after', state: 'crashed' });
    await settle();
    expect(reads()).toHaveLength(2);
    fx.hold = false;
    releaseSnapshot();
    await settle();
    expect(reads()).toHaveLength(3);
    expect(target.textContent).toContain('after');
    expect(target.textContent).toContain('crashed');
  });
});

it('preserves an unsaved schedule and the active detail tab across reconnect', async () => {
  fx.vm = { ...fx.vm, node: 'local', node_id: '' };
  fx.meta = { alias: 'my saved alias', cover: '', groups: ['production'] };
  app = mount(VmDetail, { target, props: { vmId: 'v1' } });
  await settle();
  Source.instances[0].emit('open');
  const schedule = target.querySelector('#schedule [role=switch]');
  expect(schedule.getAttribute('aria-checked')).toBe('false');
  schedule.click();
  const tab = [...target.querySelectorAll('[role=tab]')].find((tab) =>
    tab.textContent.includes('Snapshots')
  );
  tab.click();
  await settle();
  fx.vm = { ...fx.vm, name: 'after' };
  await reconnect();
  expect(target.textContent).toContain('after');
  expect(target.querySelector('h1').textContent).toBe('my saved alias');
  expect(target.querySelector('#schedule [role=switch]').getAttribute('aria-checked')).toBe('true');
  expect(tab.getAttribute('aria-selected')).toBe('true');
});

it('cancels the shared reconnect timer on disconnect and ignores obsolete opens', async () => {
  events.connect();
  const old = Source.instances[0];
  old.emit('open');
  vi.useFakeTimers();
  old.emit('error');
  expect(old.closed).toBe(true);
  events.disconnect();
  old.emit('open');
  old.emit('connected');
  await vi.advanceTimersByTimeAsync(60000);
  expect(Source.instances).toHaveLength(1);
  expect(events.connected).toBe(false);
  vi.useRealTimers();
});

it('keeps an autostart action completed after the reconnect snapshot was requested', async () => {
  fx.vm = { ...fx.vm, node: 'local', node_id: '', autostart: false };
  app = mount(VmDetail, { target, props: { vmId: 'v1' } });
  await settle();
  Source.instances[0].emit('open');
  fx.hold = true;
  await reconnect();
  const releaseSnapshot = fx.release;
  const autostart = target.querySelector('[role=switch][aria-label="Start on host boot"]');
  expect(autostart.getAttribute('aria-checked')).toBe('false');
  autostart.click();
  await settle();
  expect(autostart.getAttribute('aria-checked')).toBe('true');
  releaseSnapshot();
  await settle();
  expect(autostart.getAttribute('aria-checked')).toBe('true');
});
