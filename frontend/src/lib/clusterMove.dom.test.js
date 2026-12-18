import { it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
const fx = vi.hoisted(() => ({
  vms: [],
  fails: {},
  pools: {},
  members: [],
  calls: [],
  ok: [],
  fail: [],
}));
vi.mock('$lib/stores/auth.svelte.js', () => {
  const cmd =
    (name) =>
    async (...args) => {
      fx.calls.push([name, ...args]);
      if (fx.fails[name]) throw new Error('simulated ' + name + ' failure');
      return { status: 'ok' };
    };
  return {
    api: {
      listVMs: async () => {
        if (fx.fails.inventory) throw new Error('inventory unavailable');
        return fx.vms;
      },
      listNodes: async () =>
        [
          {
            id: 'local',
            type: 'local',
            name: 'alpha',
            enabled: true,
            status: 'online',
            backend: 'libvirt',
          },
          {
            id: 'n_b',
            type: 'remote',
            name: 'beta',
            enabled: true,
            status: 'online',
            backend: 'libvirt',
          },
        ].sort((a, b) => Number(b.name === fx.dest) - Number(a.name === fx.dest)),
      listPools: async (node) => fx.pools[node || 'alpha'] || [],
      listNetworks: async (node) => {
        if (node && fx.fails.network) throw new Error('remote networks unavailable');
        return [{ name: 'br0', active: true }];
      },
      getIncusClusterMembers: async () => ({ members: fx.members }),
      getHAModule: async () => ({ enabled: false }),
      getVM: async () => ({ state: 'shutoff' }),
      shutdownVM: cmd('shutdownVM'),
      moveVM: cmd('moveVM'),
      startVM: cmd('startVM'),
      migrateVM: cmd('migrateVM'),
      moveVMStorage: cmd('moveVMStorage'),
    },
    auth: { isAdmin: () => true, canMutate: () => true, role: 'admin' },
  };
});
vi.mock('$lib/router.svelte.js', () => ({ navigate: vi.fn() }));
vi.mock('$lib/components/ui/toast', () => ({
  toast: {
    success: (msg) => fx.ok.push(msg),
    error: (msg) => fx.fail.push(msg),
  },
}));
import ClusterMove from '../routes/ClusterMove.svelte';
const settle = async () => {
  for (let i = 0; i < 5; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};
const vm = (extra = {}) => ({
  id: 'v1',
  name: 'v1',
  node: 'alpha',
  type: 'vm',
  hypervisor: 'kvm',
  state: 'running',
  disks: [{ device: 'disk', source: '/data/root.qcow2' }],
  networks: [{ name: 'eth0', source: 'br0' }],
  ...extra,
});
const ct = () =>
  vm({
    id: 'ct1',
    name: 'ct1',
    type: 'container',
    hypervisor: 'incus',
    disks: [{ device: 'disk', target: 'root', pool: 'ctpool' }],
  });
const shared = { name: 'common', type: 'netfs', path: '/data' };
let app, root;
async function render(vms, dest = 'beta') {
  fx.vms = vms;
  fx.dest = dest;
  root = document.createElement('div');
  document.body.appendChild(root);
  app = mount(ClusterMove, { target: root });
  await settle();
  const select = root.querySelector('#bulk-dest');
  // Use the component's default selection, with the requested node listed first.
  expect(select.value).toBe(dest);
  if (!fx.fails.inventory) {
    expect(root.querySelector('tbody').textContent.replace(/\s+/g, ' ')).toContain('→ ' + dest);
    expect(root.querySelectorAll('tbody input[type=checkbox]').length).toBe(vms.length);
    root.querySelector('thead input[type=checkbox]').click();
    await settle();
    expect(root.querySelectorAll('tbody input[type=checkbox]:checked').length).toBe(vms.length);
  }
}
async function run(label = 'Move selected') {
  const btn = [...root.querySelectorAll('button')].find((b) => b.textContent.includes(label));
  if (btn && !btn.disabled) btn.click();
  await settle();
}
beforeEach(() => {
  localStorage.setItem('webkvm.locale', 'en');
  Object.assign(fx, { vms: [], fails: {}, pools: {}, members: [], calls: [], ok: [], fail: [] });
});
afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  root?.remove();
});
it('control - a valid live migration sends one request', async () => {
  await render([vm()]);
  await run();
  expect(fx.calls).toEqual([['migrateVM', 'v1', '', 'beta', true, false]]);
  expect(fx.ok).toEqual(['1 instance(s) moved to beta']);
});
it('M2 - never stop a CT for a KVM-only target', async () => {
  fx.members = [{ name: 'alpha', status: 'Online' }];
  fx.fails.moveVM = true;
  await render([ct()]);
  await run();
  if (fx.calls.some((c) => c[0] === 'shutdownVM')) await new Promise((r) => setTimeout(r, 1100));
  expect(fx.calls).toEqual([]);
});
it('M3 - the source node pool type used by the plan matches the request', async () => {
  fx.pools = { alpha: [shared], beta: [{ ...shared, type: 'dir' }] };
  await render([vm({ node: 'beta', node_id: 'n_b' })], 'alpha');
  expect(root.textContent).toContain('Live migrate (block copy)');
  await run();
  expect(fx.calls).toEqual([['migrateVM', 'v1', 'beta', 'local', true, false]]);
});
it('M4a - an already-local VM must not count as a migration', async () => {
  await render([vm()], 'alpha');
  await run();
  expect(fx.calls).toEqual([]);
  expect(fx.ok).not.toContain('1 instance(s) moved to alpha');
});
it('M4b - report one disk move when a remote VM is ineligible', async () => {
  fx.pools = { alpha: [{ ...shared, path: '/other' }] };
  await render([
    vm({ state: 'shutoff' }),
    vm({ id: 'remote', name: 'remote', node: 'beta', node_id: 'n_b', state: 'shutoff' }),
  ]);
  await run('Move local disks');
  expect(fx.calls).toEqual([['moveVMStorage', 'v1', 'common']]);
  expect(fx.ok).not.toContain('2 VM(s) moved to common');
});
it('M5a - inventory errors cannot be reported as an empty filter', async () => {
  fx.fails.inventory = true;
  await render([]);
  expect(root.querySelector('tbody').textContent.trim()).not.toBe(
    'No instances match the current filters.'
  );
});
it('M5b - network lookup failure is not proof of connectivity', async () => {
  fx.fails.network = true;
  await render([vm()]);
  expect(root.querySelector('tbody').textContent).not.toContain('OK on target');
});
it('M6 - disabling live migration must not request cold migration of a running VM', async () => {
  await render([vm()]);
  const box = [...root.querySelectorAll('label')]
    .find((l) => l.textContent.includes('KVM: live migration'))
    .querySelector('input');
  box.click();
  await settle();
  expect(box.checked).toBe(false);
  await run();
  expect(fx.calls).toEqual([]);
});
it('M7 - an attached ISO marked as blocking must prevent submission', async () => {
  await render([vm({ disks: [...vm().disks, { device: 'cdrom', source: '/local/os.iso' }] })]);
  expect(root.textContent).toContain('Local ISO attached');
  await run();
  expect(fx.calls).toEqual([]);
});
it('storage moves require explicit permission before stopping a running VM', async () => {
  fx.pools = { alpha: [{ ...shared, path: '/other' }] };
  await render([vm()]);
  await run('Move local disks');
  expect(fx.calls).toEqual([]);
});
it('does not blindly restart when the Incus move response is lost', async () => {
  fx.members = ['alpha', 'beta'].map((name) => ({ name, status: 'Online' }));
  fx.fails.moveVM = true;
  await render([ct()]);
  const opt = [...root.querySelectorAll('label')]
    .find((l) => l.textContent.includes('Incus: auto-stop'))
    .querySelector('input');
  expect(opt.checked).toBe(false);
  opt.click();
  await settle();
  await run();
  await new Promise((r) => setTimeout(r, 1150));
  await settle();
  expect(fx.calls.map((c) => c[0])).toEqual(['shutdownVM', 'moveVM']);
  expect(root.textContent).toContain('Check the instance location');
});
