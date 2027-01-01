import { expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import VmSnapshotsTab from './components/vm-detail/VmSnapshotsTab.svelte';

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: {},
  auth: { isAdmin: () => true, canMutate: () => true },
}));

// libvirt calls "current" the last snapshot taken: with only one, that one.
it.each([
  ['shutoff', false],
  ['running', true],
])('offers to go back to the current snapshot (%s)', async (vmState, disabled) => {
  const revertSnapshot = vi.fn();
  const target = document.createElement('div');
  const app = mount(VmSnapshotsTab, {
    target,
    props: {
      vmState,
      snapshots: [{ id: 's1', name: 's1', current: true, creation_time: 1 }],
      revertSnapshot,
    },
  });
  try {
    flushSync();
    const button = [...target.querySelectorAll('button')].find((b) => /Revert/.test(b.textContent));
    expect(button.disabled).toBe(disabled);
    button.click();
    expect(revertSnapshot).toHaveBeenCalledTimes(disabled ? 0 : 1);
    expect(/Shut it off first/.test(target.textContent)).toBe(disabled);
  } finally {
    await unmount(app);
  }
});
