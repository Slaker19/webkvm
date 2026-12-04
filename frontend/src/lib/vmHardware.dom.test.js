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
