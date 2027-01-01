import { expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import VmHardwareTab from './components/vm-detail/VmHardwareTab.svelte';

const updateVM = vi.hoisted(() => vi.fn().mockResolvedValue({}));
vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: { updateVM, listIncusProfiles: () => Promise.resolve({ profiles: ['default'] }) },
  auth: { isAdmin: () => true, canMutate: () => true },
}));

it.each([{}, { secure_boot: false, tpm_enabled: false, serial_port: false }])(
  'saves a running container CPU change with only the changed field',
  async (hardwareFlags) => {
    updateVM.mockClear();
    const target = document.createElement('div');
    document.body.appendChild(target);
    const app = mount(VmHardwareTab, {
      target,
      props: {
        vm: {
          ...hardwareFlags,
          name: 'web',
          state: 'running',
          vcpus: 1,
          ram_mb: 1024,
          privileged: false,
          nesting: false,
          profiles: ['default'],
        },
        vmId: 'web',
        isContainerVm: true,
      },
    });
    try {
      app.openEdit('cpu');
      flushSync();
      const input = target.querySelector('#edit-vcpus');
      input.value = '4';
      input.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
      [...target.querySelectorAll('button')]
        .find((button) => /Save/.test(button.textContent))
        .click();
      expect(updateVM).toHaveBeenCalledExactlyOnceWith('web', { vcpus: 4 });
    } finally {
      await unmount(app);
      target.remove();
    }
  }
);

it('warns after saving a running KVM CPU change', async () => {
  updateVM.mockClear();
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(VmHardwareTab, {
    target,
    props: { vm: { name: 'web', state: 'running', vcpus: 1, ram_mb: 1024 }, vmId: 'web' },
  });
  try {
    app.openEdit('cpu');
    flushSync();
    const input = target.querySelector('#edit-vcpus');
    input.value = '2';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    [...target.querySelectorAll('button')]
      .find((button) => /Save/.test(button.textContent))
      .click();
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
    expect(target.textContent).toMatch(/shut down and start/i);
    expect(target.textContent).not.toMatch(/was saved|persisted/i);
  } finally {
    await unmount(app);
    target.remove();
  }
});

it('does not show the running-VM vCPU restart notice when the KVM VM is shut off', async () => {
  updateVM.mockClear();
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(VmHardwareTab, {
    target,
    props: { vm: { name: 'web', state: 'shutoff', vcpus: 1, ram_mb: 1024 }, vmId: 'web' },
  });
  try {
    app.openEdit('cpu');
    flushSync();
    const input = target.querySelector('#edit-vcpus');
    input.value = '2';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    [...target.querySelectorAll('button')]
      .find((button) => /Save/.test(button.textContent))
      .click();
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
    expect(target.textContent).not.toMatch(/shut down and start/i);
  } finally {
    await unmount(app);
    target.remove();
  }
});

it.each(['running', 'paused', 'shutoff'])(
  'lets the firmware change only on a VM that is off: %s',
  async (state) => {
    updateVM.mockClear();
    const target = document.createElement('div');
    document.body.appendChild(target);
    const app = mount(VmHardwareTab, {
      target,
      props: {
        vm: { name: 'web', state, vcpus: 1, ram_mb: 1024, chipset: 'q35', firmware: 'uefi' },
        vmId: 'web',
      },
    });
    try {
      app.openEdit('boot');
      flushSync();
      const firmware = target.querySelector('#edit-firmware');
      const secureBoot = target.querySelector('[role="switch"][aria-label="Secure Boot"]');
      const off = state === 'shutoff';
      expect(firmware.disabled).toBe(!off);
      expect(secureBoot.disabled).toBe(!off);
      expect(target.textContent.includes('Turn the VM off to change its firmware.')).toBe(!off);
      if (!off) return;
      secureBoot.click();
      flushSync();
      [...target.querySelectorAll('button')]
        .find((button) => /Save/.test(button.textContent))
        .click();
      expect(updateVM).toHaveBeenCalledExactlyOnceWith('web', { secure_boot: true });
    } finally {
      await unmount(app);
      target.remove();
    }
  }
);

async function save(props, tab, field, value) {
  updateVM.mockClear();
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(VmHardwareTab, { target, props: { vmId: 'web', ...props } });
  try {
    app.openEdit(tab);
    flushSync();
    const input = target.querySelector(field);
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    [...target.querySelectorAll('button')].find((b) => /Save/.test(b.textContent)).click();
    return updateVM.mock.calls[0]?.[1];
  } finally {
    await unmount(app);
    target.remove();
  }
}

it('does not make up limits for a container that has none', async () => {
  const vm = {
    name: 'web',
    state: 'running',
    vcpus: 0,
    ram_mb: 0,
    privileged: false,
    nesting: false,
  };
  expect(await save({ vm, isContainerVm: true }, 'cpu', '#edit-vcpus', '3')).toEqual({ vcpus: 3 });
  expect(await save({ vm, isContainerVm: true }, 'cpu', '#edit-ram', '1024')).toEqual({
    ram_mb: 1024,
  });
});

it('lets the RAM go down when no floor was set, and keeps one that was', async () => {
  const vm = { name: 'web', state: 'shutoff', vcpus: 1, ram_mb: 2048, min_ram_mb: 2048 };
  expect(await save({ vm }, 'cpu', '#edit-ram', '768')).toEqual({ ram_mb: 768 });
  expect(await save({ vm: { ...vm, min_ram_mb: 1024 } }, 'cpu', '#edit-ram', '4096')).toEqual({
    ram_mb: 4096,
    min_ram_mb: 1024,
  });
});
