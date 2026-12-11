import { afterEach, describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import { setLocale, t } from '$lib/i18n.svelte.js';
import KeyboardShortcuts from '$lib/components/KeyboardShortcuts.svelte';

const settle = async () => {
  for (let i = 0; i < 4; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
};

describe('locale side effects', () => {
  afterEach(() => setLocale('en'));

  it.each(['en', 'es', 'ca'])(
    'renders alert, CPU flag, Incus delete, vCPU notice, and MultiView strings in %s without placeholders',
    (locale) => {
      setLocale(locale);
      for (const n of [0, 1, 3]) {
        const alerts = t('status.alertsCount', { n });
        const flags = t('vmDetail.cpuFlagsCustomActiveNotice', { n });
        expect(alerts).not.toContain('{');
        expect(alerts).toContain(String(n));
        expect(flags).not.toContain('{');
        expect(flags).toContain(String(n));
      }
      const vcpuNotice = t('vmDetail.cpuSavedWhileRunning');
      expect(vcpuNotice).not.toContain('{');
      expect(vcpuNotice).not.toMatch(/was saved|se guardó|es va desar|persisted/i);
      expect(t('vmDetail.deleteCtDescRunning')).not.toContain('{');
      for (const key of [
        'multiview.colOneTitle',
        'multiview.colTwoDefaultTitle',
        'multiview.colThreeTitle',
        'multiview.colFourTitle',
        'multiview.timerResetTitle',
      ]) {
        expect(t(key)).not.toContain('{');
        expect(t(key)).not.toBe(key);
      }
      const preset = t('multiview.heightPresetTitle', { height: 480 });
      expect(preset).not.toContain('{');
      expect(preset).toContain('480');
    }
  );

  it('keeps <html lang> in sync with the selected locale', () => {
    setLocale('es');
    expect(document.documentElement.lang).toBe('es');
    setLocale('ca');
    expect(document.documentElement.lang).toBe('ca');
  });

  it('renders the shortcuts cheatsheet in the selected locale', async () => {
    setLocale('es');
    const target = document.createElement('div');
    document.body.appendChild(target);
    const app = mount(KeyboardShortcuts, { target });
    await settle();
    window.dispatchEvent(new KeyboardEvent('keydown', { key: '?' }));
    await settle();

    const dialog = document.querySelector('[role=dialog]');
    expect(dialog?.textContent).toContain('Atajos de teclado');
    expect(dialog?.textContent).toContain('Ir a Máquinas Virtuales');

    await unmount(app);
    target.remove();
  });
});
