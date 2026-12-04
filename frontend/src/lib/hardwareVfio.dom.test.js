import { expect, it, vi } from 'vitest';
import { mount, unmount } from 'svelte';
import HardwareVfioTab from './components/HardwareVfioTab.svelte';
import { getLocale, setLocale } from './i18n.svelte.js';

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: {
    getHostPCIPreflight: () => Promise.resolve(null),
    listHostPCIDevices: () => Promise.resolve([{ group: 1, devices: [] }]),
  },
}));

it('explains when both PCI inventory and preflight are missing', async () => {
  const locale = getLocale();
  setLocale('en');
  const target = document.createElement('div');
  const app = mount(HardwareVfioTab, { target });
  try {
    await vi.waitFor(() => {
      expect(target.textContent).toContain('No PCI or IOMMU diagnostic data is available.');
      expect(target.textContent).toContain('No PCI devices or IOMMU groups were detected.');
      expect(target.querySelector('button').textContent.trim()).toBe('Refresh');
    });
  } finally {
    await unmount(app);
    setLocale(locale);
  }
});
