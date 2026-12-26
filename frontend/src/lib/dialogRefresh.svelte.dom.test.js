/* global $state */
// The page behind a dialog refreshes its lists every few seconds. What the user
// has chosen or typed in the dialog must stay.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import { api } from './stores/auth.svelte.js';
import InitDiskDialog from './components/storage/InitDiskDialog.svelte';
import MoveVolumeDialog from './components/storage/MoveVolumeDialog.svelte';
import MigrateVmDialog from './components/MigrateVmDialog.svelte';
import MoveMemberDialog from './components/MoveMemberDialog.svelte';
import VmImportLxcModal from './components/vm-list/VmImportLxcModal.svelte';
import VmImportModal from './components/vm-list/VmImportModal.svelte';
import VmInstantiateModal from './components/vm-list/VmInstantiateModal.svelte';

let app;
let target;
const settle = async () => {
  for (let i = 0; i < 5; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
};
async function open(Component, initial) {
  const props = $state({ open: true, ...initial });
  target = document.createElement('div');
  document.body.appendChild(target);
  app = mount(Component, { target, props });
  await settle();
  // The same lists, read again.
  const refresh = async () => {
    for (const [key, value] of Object.entries(initial)) {
      if (value && typeof value === 'object') props[key] = structuredClone(value);
    }
    await settle();
  };
  return { props, refresh };
}
const el = (id) => document.getElementById(id);
async function set(id, value, event = 'input') {
  const input = el(id);
  input.value = value;
  // happy-dom has no :checked for options, and Svelte then takes the first one
  // that is not disabled.
  const others = [...(input.options || [])].filter((o) => o.value !== value && !o.disabled);
  others.forEach((o) => (o.disabled = true));
  input.dispatchEvent(new Event(event, { bubbles: true }));
  others.forEach((o) => (o.disabled = false));
  await settle();
}
async function check(id) {
  el(id).click();
  await settle();
}

afterEach(async () => {
  if (app) await unmount(app);
  target?.remove();
  document.body.innerHTML = '';
  vi.restoreAllMocks();
});

describe('a refresh of the page keeps what the dialog has', () => {
  it('the disk to format', async () => {
    vi.spyOn(api, 'listFilesystems').mockResolvedValue([
      { id: 'ext4', label: 'ext4', available: true },
      { id: 'xfs', label: 'XFS', available: true },
    ]);
    const { refresh } = await open(InitDiskDialog, {
      disk: null,
      hostDisks: [
        { path: '/dev/sda', is_system: true, size_human: '1T' },
        { path: '/dev/sdb', size_human: '2T' },
        { path: '/dev/sdc', size_human: '4T', children: [{ path: '/dev/sdc1', fstype: 'xfs' }] },
      ],
    });
    expect(el('init-disk-select').value).toBe('/dev/sdb');
    await set('init-disk-select', '/dev/sdc', 'change');
    expect(el('init-disk-select').value).toBe('/dev/sdc');
    expect(el('init-vol-name').value).toBe('storage-sdc');
    await set('init-vol-name', 'films');
    await refresh();
    expect(el('init-disk-select').value).toBe('/dev/sdc');
    expect(el('init-vol-name').value).toBe('films');
    expect(el('init-mount-point').value).toBe('/mnt/films');
  });

  it('the name and the options of a new VM', async () => {
    const { refresh, props } = await open(VmInstantiateModal, {
      templates: [
        { id: 'a', name: 'A', hypervisor: 'kvm' },
        { id: 'b', name: 'B', hypervisor: 'kvm' },
      ],
      netOptions: [{ name: 'vmbr0' }, { name: 'vmbr1' }],
      poolOptions: [],
    });
    await set('inst-template-comp', 'b', 'change');
    await set('inst-net-comp', 'vmbr1', 'change');
    await set('inst-name-comp', 'web');
    await refresh();
    expect(el('inst-template-comp').value).toBe('b');
    expect(el('inst-net-comp').value).toBe('vmbr1');
    expect(el('inst-name-comp').value).toBe('web');
    props.templates = [{ id: 'a', name: 'A', hypervisor: 'kvm' }];
    await settle();
    expect(el('inst-template-comp').value).toBe('a');
  });

  it('the name of an import, whose lists can come late', async () => {
    const lists = {
      pools: [{ name: 'p1' }, { name: 'p2' }],
      networks: [{ name: 'vmbr0' }, { name: 'vmbr1' }],
    };
    const { refresh, props } = await open(VmImportLxcModal, { pools: [], networks: [] });
    await set('import-lxc-name-comp', 'dns');
    Object.assign(props, lists);
    await settle();
    expect(el('import-lxc-name-comp').value).toBe('dns');
    expect(el('import-lxc-pool-comp').value).toBe('p1');
    await set('import-lxc-pool-comp', 'p2', 'change');
    expect(el('import-lxc-net-comp').value).toBe('vmbr0');
    await set('import-lxc-net-comp', '', 'change'); // the one that the file says
    props.networks = structuredClone(lists.networks);
    await settle();
    expect(el('import-lxc-net-comp').value).toBe('');
    props.pools = structuredClone(lists.pools);
    await refresh();
    expect(el('import-lxc-name-comp').value).toBe('dns');
  });

  it('the pool of an imported VM', async () => {
    const { refresh } = await open(VmImportModal, { pools: [{ name: 'p1' }, { name: 'p2' }] });
    await set('import-name-comp', 'web');
    await set('import-pool-comp', 'p2', 'change');
    await refresh();
    expect(el('import-name-comp').value).toBe('web');
    expect(el('import-pool-comp').value).toBe('p2');
  });

  it('where a volume goes', async () => {
    const { refresh } = await open(MoveVolumeDialog, {
      name: 'a.qcow2',
      srcPool: 'p1',
      kind: 'disk',
      pools: ['p1', 'p2', 'p3'].map((name) => ({ name, purpose: 'disk', state: 'active' })),
    });
    const id = document.querySelector('select').id;
    expect(el(id).value).toBe('p2');
    await set(id, 'p3', 'change');
    await refresh();
    expect(el(id).value).toBe('p3');
  });

  it('the choices and the error of a migration', async () => {
    vi.spyOn(api, 'preflightMigrateVM').mockResolvedValue({ ok: true });
    vi.spyOn(api, 'moveVMStorage').mockRejectedValue(new Error('no space on nas'));
    const { refresh } = await open(MigrateVmDialog, {
      vm: { id: 'v', name: 'v', state: 'shutoff', disks: [{ source: '/pool/v.qcow2' }] },
      nodes: [
        { id: 'local', name: 'n1', type: 'local', backend: 'libvirt' },
        { id: 'n_2', name: 'n2', type: 'remote', backend: 'libvirt' },
        { id: 'n_3', name: 'n3', type: 'remote', backend: 'libvirt' },
      ],
      pools: [
        { name: 'local', type: 'dir', path: '/pool' },
        { name: 'nas', type: 'netfs', path: '/mnt/nas' },
      ],
    });
    await set('migrate-node', 'n3', 'change');
    [...document.querySelectorAll('button')]
      .find((b) => b.textContent.trim() === 'Migrate')
      .click();
    await settle();
    expect(document.body.textContent).toContain('no space on nas');
    await refresh();
    expect(document.body.textContent).toContain('no space on nas');
    expect(api.preflightMigrateVM).toHaveBeenCalledTimes(2);
    await check('migrate-move-shared');
    expect(el('migrate-move-shared').checked).toBe(false);
    await refresh();
    expect(el('migrate-move-shared').checked).toBe(false);
    expect(el('migrate-node').value).toBe('n3');
  });

  it('that the container may be stopped to move it', async () => {
    const { refresh } = await open(MoveMemberDialog, {
      vm: {
        id: 'c',
        name: 'c',
        type: 'container',
        hypervisor: 'incus',
        state: 'running',
        node: 'm1',
      },
      members: ['m1', 'm2'].map((name) => ({ name, status: 'Online' })),
      pools: [],
    });
    const box = document.querySelector('input[type=checkbox]');
    box.click();
    await settle();
    expect(box.checked).toBe(true);
    await refresh();
    expect(document.querySelector('input[type=checkbox]').checked).toBe(true);
  });
});
