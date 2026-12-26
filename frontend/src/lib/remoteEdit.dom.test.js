import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({ calls: [], failWith: null }));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const ok =
    (name) =>
    (...args) => {
      fx.calls.push([name, ...args]);
      return fx.failWith ? Promise.reject(fx.failWith) : Promise.resolve({ status: 'ok' });
    };
  const api = {
    moveVM: ok('moveVM'),
    migrateVM: ok('migrateVM'),
    preflightMigrateVM: vi.fn(() => Promise.resolve({ ok: true })),
    moveVMStorage: ok('moveVMStorage'),
    waitJob: ok('waitJob'),
    shutdownVM: ok('shutdownVM'),
    startVM: ok('startVM'),
    getVM: vi.fn().mockResolvedValue({ state: 'shutoff' }),
    evacuateIncusMember: ok('evacuate'),
    restoreIncusMember: ok('restore'),
    listVMs: vi.fn().mockResolvedValue([]),
    listNodes: vi.fn().mockResolvedValue([]),
    listPools: vi.fn().mockResolvedValue([]),
    listNetworks: vi.fn().mockResolvedValue([]),
    getIncusClusterMembers: vi.fn().mockResolvedValue({ members: [] }),
    getHAModule: vi.fn().mockResolvedValue({ enabled: false }),
    moveHAWorkload: ok('moveHAWorkload'),
  };
  return { api, auth: { isAdmin: () => true, canMutate: () => true, role: 'admin' } };
});
vi.mock('$lib/router.svelte.js', () => ({ navigate: vi.fn(), getRoute: () => ({ query: {} }) }));

import NodeHealthBanner from './components/NodeHealthBanner.svelte';
import RemoteNodeBanner from './components/RemoteNodeBanner.svelte';
import RemoteUnsupportedNotice from './components/RemoteUnsupportedNotice.svelte';
import ClusterOverviewStrip from './components/ClusterOverviewStrip.svelte';
import MoveMemberDialog from './components/MoveMemberDialog.svelte';
import MigrateVmDialog from './components/MigrateVmDialog.svelte';
import ClusterMove from '../routes/ClusterMove.svelte';
import IncusMemberOps from './components/IncusMemberOps.svelte';
import VmNodeCell from './components/vm-list/VmNodeCell.svelte';
import { api } from '$lib/stores/auth.svelte.js';
import { navigate } from '$lib/router.svelte.js';

const settle = async () => {
  for (let i = 0; i < 6; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};
const btn = (root, text) =>
  [...root.querySelectorAll('button')].find((b) => (b.textContent || '').trim().includes(text));

let mounted = null;
async function render(Comp, props) {
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(Comp, { target, props });
  mounted = { app, target };
  await settle();
  return target;
}

beforeEach(() => {
  localStorage.setItem('webkvm.locale', 'en');
  fx.calls = [];
  fx.failWith = null;
  api.preflightMigrateVM.mockReset();
  api.preflightMigrateVM.mockResolvedValue({ ok: true });
  navigate.mockClear?.();
});
afterEach(() => {
  if (mounted) unmount(mounted.app);
  mounted?.target.remove();
  mounted = null;
  document.body.innerHTML = '';
});

describe('NodeHealthBanner', () => {
  const issues = [
    { id: 'a', name: 'kvm-a', kind: 'stale', code: 'host_key_changed', access: true },
    { id: 'b', name: 'kvm-b', kind: 'offline', code: 'node_unreachable', access: false },
  ];
  it('lists nodes with translated codes and links to Cluster access', async () => {
    const root = await render(NodeHealthBanner, { issues });
    expect(root.textContent).toContain('kvm-a: showing last known data');
    expect(root.textContent).toContain('identity of the node changed');
    expect(root.textContent).toContain('kvm-b: offline');
    btn(root, 'Fix in Cluster access').click();
    expect(navigate).toHaveBeenCalledWith('/nodes', { query: { focus: 'access' } });
  });
  it('is dismissible and renders nothing without issues', async () => {
    const root = await render(NodeHealthBanner, { issues });
    btn(root, 'Dismiss').click();
    await settle();
    expect(root.querySelector('[data-testid=node-health-banner]')).toBeNull();
    unmount(mounted.app);
    const empty = await render(NodeHealthBanner, { issues: [] });
    expect(empty.querySelector('[data-testid=node-health-banner]')).toBeNull();
  });
});

describe('RemoteNodeBanner', () => {
  const vm = { id: 'v', name: 'web', node: 'kvm-a', node_id: 'n1', hypervisor: 'kvm' };
  it('shows the node, its state and the access shortcut on ssh errors', async () => {
    const root = await render(RemoteNodeBanner, {
      vm,
      node: { id: 'n1', name: 'kvm-a', status: 'online', enabled: true },
      error: { code: 'ssh_auth_denied', data: { node: 'kvm-a' } },
    });
    expect(root.textContent).toContain('This VM lives on node kvm-a');
    expect(root.textContent).toContain('refused WebKVM');
    btn(root, 'Open Cluster access').click();
    expect(navigate).toHaveBeenCalled();
  });
  it('has no access button for unrelated errors', async () => {
    const root = await render(RemoteNodeBanner, { vm, error: { code: 'node_timeout' } });
    expect(btn(root, 'Open Cluster access')).toBeUndefined();
  });
});

describe('RemoteUnsupportedNotice', () => {
  it('shows the translated notice with a link when the node UI is derivable', async () => {
    const root = await render(RemoteUnsupportedNotice, {
      node: { name: 'kvm-a', uri: 'qemu+ssh://root@node9.example/system' },
    });
    expect(root.textContent).toContain("only available from that node's own WebKVM");
    expect(root.querySelector('a').getAttribute('href')).toBe('https://node9.example:8080/');
  });
  it('has no link without a node address', async () => {
    const root = await render(RemoteUnsupportedNotice, { nodeName: 'x' });
    expect(root.querySelector('a')).toBeNull();
  });
});

describe('ClusterOverviewStrip', () => {
  it('shows the counts and the effect of disabling', async () => {
    const root = await render(ClusterOverviewStrip, {
      nodes: [
        { enabled: true, status: 'online' },
        { enabled: false, status: 'offline' },
      ],
      vms: [{ managed: false }],
    });
    expect(root.querySelector('[data-testid=overview-enabled]').textContent.trim()).toBe('1');
    expect(root.querySelector('[data-testid=overview-disabled]').textContent.trim()).toBe('1');
    expect(root.querySelector('[data-testid=overview-unmanaged]').textContent.trim()).toBe('1');
    expect(root.textContent).toContain('hidden from lists and refuse operations');
  });
});

describe('VmNodeCell', () => {
  it('offline member and stale badges, managed toggle calls back', async () => {
    const onToggle = vi.fn();
    const vm = {
      id: 'v',
      name: 'c1',
      node: 'm2',
      member_online: false,
      stale: true,
      managed: true,
    };
    const root = await render(VmNodeCell, {
      vm,
      nodeLabel: 'm2',
      health: 'stale',
      onToggleManaged: onToggle,
    });
    expect(root.querySelector('[data-testid=vm-member-offline]').textContent).toContain(
      'Member offline'
    );
    expect(root.querySelector('[data-testid=vm-stale-badge]')).not.toBeNull();
    const sw = root.querySelector('[data-testid=vm-managed-toggle]');
    expect(sw.getAttribute('aria-checked')).toBe('true');
    sw.click();
    expect(onToggle).toHaveBeenCalledWith(vm, false);
  });
});

describe('MoveMemberDialog', () => {
  const members = [
    { name: 'm1', status: 'Online' },
    { name: 'm2', status: 'Online' },
    { name: 'm3', status: 'Offline' },
  ];
  it('offers only other online members and explains a running non-live move', async () => {
    await render(MoveMemberDialog, {
      open: true,
      vm: {
        id: 'c1',
        name: 'c1',
        node: 'm1',
        type: 'container',
        state: 'running',
        hypervisor: 'incus',
      },
      members,
    });
    const opts = [...document.querySelectorAll('#move-member option')].map((o) => o.value);
    expect(opts).toEqual(['m2']);
    expect(document.body.textContent).toContain('Stop it first');
    expect(document.querySelector('#move-live')).toBeNull(); // containers: no live
  });
  it('moves a stopped VM with live=false and translates 409 codes', async () => {
    const vm = {
      id: 'v1',
      name: 'v1',
      node: 'm1',
      type: 'vm',
      state: 'shutoff',
      hypervisor: 'incus',
    };
    await render(MoveMemberDialog, { open: true, vm, members });
    fx.failWith = { code: 'member_offline', message: 'raw', status: 409 };
    btn(document.body, 'Move').click();
    await settle();
    expect(fx.calls[0]).toEqual(['moveVM', 'v1', 'm2', false, 'm1', 'incus']);
    expect(document.querySelector('[data-testid=move-error]').textContent).toContain('offline');
  });
  it('disables live toggle for VMs on a local pool', async () => {
    await render(MoveMemberDialog, {
      open: true,
      vm: {
        id: 'v1',
        name: 'v1',
        node: 'm1',
        type: 'vm',
        state: 'running',
        hypervisor: 'incus',
        disks: [{ target: 'root', pool: 'default' }],
      },
      members,
      pools: [{ name: 'default', type: 'dir' }],
    });
    const live = document.querySelector('#move-live');
    expect(live.disabled).toBe(true);
    expect(document.body.textContent).toContain('shared storage pool');
    expect(document.querySelector('[data-testid=move-must-stop]').textContent).toContain(
      'Stop it first'
    );
  });
  it('enables live toggle for VMs on a shared pool', async () => {
    await render(MoveMemberDialog, {
      open: true,
      vm: {
        id: 'v1',
        name: 'v1',
        node: 'm1',
        type: 'vm',
        state: 'running',
        hypervisor: 'incus',
        disks: [{ target: 'root', pool: 'ha-shared' }],
      },
      members,
      pools: [{ name: 'ha-shared', type: 'linstor' }],
    });
    expect(document.body.textContent).toContain('turn on live migration');
    const live = document.querySelector('#move-live');
    expect(live.disabled).toBe(false);
    live.click();
    await settle();
    expect(document.querySelector('[data-testid=move-must-stop]')).toBeNull();
    btn(document.body, 'Move').click();
    await settle();
    expect(fx.calls[0]).toEqual(['moveVM', 'v1', 'm2', true, 'm1', 'incus']);
  });
  it('can stop, move, and restart a running container with autoStopRestart', async () => {
    await render(MoveMemberDialog, {
      open: true,
      vm: {
        id: 'c1',
        name: 'c1',
        node: 'm1',
        type: 'container',
        state: 'running',
        hypervisor: 'incus',
      },
      members,
    });
    const autoBox = document.querySelector('#move-auto-stop');
    expect(autoBox).not.toBeNull();
    autoBox.click();
    await settle();
    expect(document.querySelector('[data-testid=move-must-stop]')).toBeNull();
    btn(document.body, 'Move').click();
    await new Promise((r) => setTimeout(r, 1100));
    await settle();
    expect(fx.calls).toEqual([
      ['shutdownVM', 'c1', 'm1', 'incus'],
      ['moveVM', 'c1', 'm2', false, 'm1', 'incus'],
      ['startVM', 'c1', 'm2', 'incus'],
    ]);
  });
});

describe('IncusMemberOps', () => {
  it('disables both actions with a reason when offline', async () => {
    const root = await render(IncusMemberOps, { member: { name: 'm3', status: 'Offline' } });
    expect(btn(root, 'Evacuate').disabled).toBe(true);
    expect(btn(root, 'Restore').disabled).toBe(true);
    expect(root.textContent).toContain('member is offline');
  });
  it('evacuate asks for confirmation, advanced mode picks the mode', async () => {
    const root = await render(IncusMemberOps, { member: { name: 'm1', status: 'Online' } });
    expect(btn(root, 'Restore').disabled).toBe(true);
    btn(root, 'Evacuate').click();
    await settle();
    expect(document.body.textContent).toContain('Evacuate member m1?');
    document.querySelector('[data-testid=member-advanced]').click();
    await settle();
    const sel = document.querySelector('#evac-mode-m1');
    [...sel.options].find((o) => o.value === 'stop').selected = true;
    sel.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
    const confirm = [...document.querySelectorAll('button')].filter(
      (b) => (b.textContent || '').trim() === 'Evacuate'
    );
    confirm[confirm.length - 1].click();
    await settle();
    expect(fx.calls[0]).toEqual(['evacuate', 'm1', 'stop', false]);
  });
  it('shows the Pacemaker conflict and offers force only in advanced mode', async () => {
    const root = await render(IncusMemberOps, { member: { name: 'm1', status: 'Online' } });
    btn(root, 'Evacuate').click();
    await settle();
    fx.failWith = {
      code: 'healing_managed_by_pacemaker',
      status: 409,
      data: { workloads: ['incus:default/web'] },
    };
    document.querySelector('[data-testid=member-advanced]').click();
    await settle();
    const confirm = [...document.querySelectorAll('button')].filter(
      (b) => (b.textContent || '').trim() === 'Evacuate'
    );
    confirm[confirm.length - 1].click();
    await settle();
    expect(document.querySelector('[data-testid=member-error]').textContent).toContain('Pacemaker');
    expect(document.body.textContent).toContain('incus:default/web');
    expect(document.body.textContent).toContain('Force anyway');
  });
});

describe('MigrateVmDialog', () => {
  const nodes = [
    {
      id: 'local',
      name: 'webkvm2',
      type: 'local',
      backend: 'libvirt',
      enabled: true,
      status: 'online',
    },
    {
      id: 'n_1',
      name: 'webkvm',
      type: 'remote',
      backend: 'libvirt',
      enabled: true,
      status: 'online',
    },
  ];
  it('auto-detects shared storage and live-migrates a running VM', async () => {
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-1',
        name: 'vm-1',
        state: 'running',
        hypervisor: 'kvm',
        disks: [{ source: '/mnt/kvm-shared/vm-1.qcow2' }],
      },
      nodes,
      pools: [{ name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' }],
    });
    expect(document.querySelector('#migrate-live').checked).toBe(true);
    expect(document.querySelector('#migrate-shared').checked).toBe(true);
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls[0]).toEqual(['migrateVM', 'vm-1', '', 'webkvm', true, true]);
  });
  it('blocks offline migration when shared storage is unchecked', async () => {
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-2',
        name: 'vm-2',
        state: 'shutoff',
        hypervisor: 'kvm',
        disks: [{ source: '/opt/webkvm/pools/disks/vm-2.qcow2' }],
      },
      nodes,
      pools: [{ name: 'webkvm-disks', type: 'dir', path: '/opt/webkvm/pools/disks' }],
    });
    expect(document.querySelector('#migrate-live').disabled).toBe(true);
    expect(document.querySelector('#migrate-shared').checked).toBe(false);
    expect(document.querySelector('[data-testid=migrate-offline-blocked]')).not.toBeNull();
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls).toEqual([]);
  });
  it('offers moving local disks to detected shared NFS pool before offline migration', async () => {
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-3',
        name: 'vm-3',
        state: 'shutoff',
        hypervisor: 'kvm',
        disks: [{ source: '/opt/webkvm/pools/disks/vm-3.qcow2' }],
      },
      nodes,
      pools: [
        { name: 'webkvm-disks', type: 'dir', path: '/opt/webkvm/pools/disks' },
        { name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' },
      ],
    });
    expect(document.querySelector('#migrate-move-shared').checked).toBe(true);
    expect(document.querySelector('[data-testid=migrate-offline-blocked]')).toBeNull();
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls[0]).toEqual(['moveVMStorage', 'vm-3', 'kvm-shared']);
    expect(fx.calls[1]).toEqual(['migrateVM', 'vm-3', '', 'webkvm', false, true]);
  });
  it('warns and refuses live migration when 3D acceleration is enabled', async () => {
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-4',
        name: 'vm-4',
        state: 'running',
        hypervisor: 'kvm',
        accel_3d: true,
        disks: [{ source: '/mnt/kvm-shared/vm-4.qcow2' }],
      },
      nodes,
      pools: [{ name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' }],
    });
    expect(document.querySelector('[data-testid=migrate-3d-warning]')).not.toBeNull();
    btn(document.body, 'Migrate').click();
    await settle();
    expect(document.querySelector('[data-testid=migrate-error]').textContent).toContain('3D');
    expect(fx.calls).toEqual([]);
  });
  it('blocks live migration before submit when the destination CPU is incompatible', async () => {
    api.preflightMigrateVM.mockRejectedValue({
      code: 'migration_dest_cpu_incompatible',
      message: 'cpu incompatible',
    });
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-cpu',
        name: 'vm-cpu',
        state: 'running',
        hypervisor: 'kvm',
        disks: [{ source: '/mnt/kvm-shared/vm-cpu.qcow2' }],
      },
      nodes,
      pools: [{ name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' }],
    });
    expect(document.querySelector('[data-testid=migrate-cpu-warning]')).not.toBeNull();
    expect(document.querySelector('[data-testid=migrate-cpu-warning]').textContent).toContain(
      'CPU'
    );
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls).toEqual([]);
  });
  it('names the network that the destination does not have, also with the VM off', async () => {
    api.preflightMigrateVM.mockRejectedValue({
      code: 'migration_dest_network_missing',
      message: 'raw',
      data: { subject: 'dmz' },
    });
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-net',
        name: 'vm-net',
        state: 'shutoff',
        hypervisor: 'kvm',
        disks: [{ source: '/mnt/kvm-shared/vm-net.qcow2' }],
      },
      nodes,
      pools: [{ name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' }],
    });
    const warning = document.querySelector('[data-testid=migrate-network-warning]');
    expect(warning.textContent).toContain('dmz');
    expect(btn(document.body, 'Migrate').disabled).toBe(true);
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls).toEqual([]);
  });
  it('blocks offline migration while the VM is still running', async () => {
    await render(MigrateVmDialog, {
      open: true,
      vm: {
        id: 'vm-5',
        name: 'vm-5',
        state: 'running',
        hypervisor: 'kvm',
        disks: [{ source: '/mnt/kvm-shared/vm-5.qcow2' }],
      },
      nodes,
      pools: [{ name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' }],
    });
    const live = document.querySelector('#migrate-live');
    live.click();
    flushSync();
    await settle();
    expect(document.querySelector('[data-testid=migrate-offline-needs-stop]')).not.toBeNull();
    btn(document.body, 'Migrate').click();
    await settle();
    expect(fx.calls).toEqual([]);
  });
});

describe('ClusterMove', () => {
  it('shows exact routes, detects missing bridges without false positives on br0, and moves local disks to shared', async () => {
    api.listNodes.mockResolvedValueOnce({
      nodes: [
        {
          id: 'local',
          name: 'webkvm',
          type: 'local',
          backend: 'libvirt',
          enabled: true,
          status: 'online',
        },
        {
          id: 'n_2',
          name: 'webkvm2',
          uri: 'qemu+ssh://root@192.0.2.4/system',
          type: 'remote',
          backend: 'libvirt',
          enabled: true,
          status: 'online',
        },
      ],
    });
    api.listPools.mockImplementation(async (node) =>
      node === 'webkvm2'
        ? [{ name: 'webkvm-disks', type: 'dir', path: '/opt/webkvm/pools/webkvm-disks' }]
        : [
            { name: 'webkvm-disks', type: 'dir', path: '/opt/webkvm/pools/webkvm-disks' },
            { name: 'kvm-shared', type: 'netfs', path: '/mnt/kvm-shared' },
          ]
    );
    api.listNetworks.mockImplementation(async (node) =>
      node === 'webkvm2'
        ? [{ name: 'virbr0', type: 'nat', active: false }]
        : [{ name: 'br0', kind: 'direct', bridge: 'br0', active: true }]
    );
    api.getIncusClusterMembers.mockResolvedValueOnce({
      members: [
        { name: 'webkvm', url: 'https://192.0.2.2:8443', status: 'Online' },
        { name: 'webkvm2', url: 'https://192.0.2.4:8443', status: 'Online' },
      ],
    });
    api.listVMs.mockResolvedValueOnce([
      {
        id: 'vm-local',
        name: 'vm-local',
        type: 'vm',
        hypervisor: 'kvm',
        node: 'webkvm',
        state: 'shutoff',
        disks: [{ device: 'disk', source: '/opt/webkvm/pools/webkvm-disks/vm-local.qcow2' }],
        networks: [{ name: 'nic0', source: 'br0', mac: '52:54:00:00:00:01' }],
      },
      {
        id: 'gw-ct',
        name: 'gw-ct',
        type: 'container',
        hypervisor: 'incus',
        node: 'webkvm2',
        state: 'shutoff',
        disks: [{ device: 'disk', target: 'root', pool: 'webkvm-incus' }],
        networks: [
          { name: 'eth0', source: 'br0' },
          { name: 'eth1', source: 'br1' },
        ],
      },
    ]);

    const root = await render(ClusterMove, {});
    await settle();
    await settle();

    // Destination defaults to webkvm; gw-ct on webkvm2 has br0 OK and br1 Missing
    expect(root.textContent).toContain('OK on target');
    expect(root.textContent).toContain('Missing br1 on webkvm');

    // Select vm-local and click Move local disks to kvm-shared (1)
    const rowCbs = [...root.querySelectorAll('tbody input[type=checkbox]')];
    rowCbs[0].click();
    await settle();
    const sharedBtn = btn(root, 'Move local disks to kvm-shared (1)');
    expect(sharedBtn.disabled).toBe(false);
    sharedBtn.click();
    await settle();
    expect(
      fx.calls.some((c) => c[0] === 'moveVMStorage' && c[1] === 'vm-local' && c[2] === 'kvm-shared')
    ).toBe(true);
  });
});
