import { afterEach, expect, it, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import SnippetsTab from './components/SnippetsTab.svelte';

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: {
    listCloudInitSnippets: vi.fn().mockResolvedValue([
      {
        id: 'p',
        name: 'WireGuard',
        type: 'user-data',
        content: '#cloud-config',
        is_preset: true,
      },
    ]),
    previewCloudInit: vi.fn().mockResolvedValue({ user_data: '#cloud-config' }),
  },
  auth: { canMutate: () => true },
}));

let app;
afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  document.body.innerHTML = '';
});

it('opens and closes the preset drawer with its close button', async () => {
  const target = document.createElement('div');
  document.body.append(target);
  app = mount(SnippetsTab, { target });
  await vi.waitFor(() => expect(target.textContent).toContain('WireGuard'));
  const opener = target.querySelector('button[title="View recipe"]');
  expect(opener).not.toBeNull();
  flushSync(() => opener.click());
  await vi.waitFor(() =>
    expect(document.querySelector('[data-slot="sheet-content"]')).not.toBeNull()
  );
  const close = document.querySelector('[data-slot="sheet-content"] button[aria-label="Close"]');
  expect(close).not.toBeNull();
  flushSync(() => close.click());
  await vi.waitFor(() => expect(document.querySelector('[data-slot="sheet-content"]')).toBeNull());
});
