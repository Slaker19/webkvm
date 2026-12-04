import { describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import SettingsTab from './components/SettingsTab.svelte';
import { getLocale, setLocale } from './i18n.svelte.js';

const fields = [
  { key: 'auth.token_ttl', type: 'duration', default: '24h' },
  { key: 'terminal.idle_timeout_min', type: 'int', default: 0 },
  { key: 'firewall.confirm_window_secs', type: 'int', default: 30 },
];

describe('settings editors', () => {
  it('updates schema labels and tooltips when the locale changes and falls back to English', async () => {
    const target = document.createElement('div');
    const locale = getLocale();
    const component = mount(SettingsTab, {
      target,
      props: {
        fields: [
          {
            key: 'server.port',
            type: 'int',
            label: 'Port',
            label_es: 'Puerto',
            label_ca: 'Port TCP',
            description: 'TCP port.',
            description_es: 'Puerto TCP.',
            description_ca: 'Port TCP del servidor.',
          },
          { key: 'future', type: 'string', label: 'Future setting', description: 'Future help.' },
        ],
        values: {},
        editing: {},
        onChange: vi.fn(),
      },
    });
    try {
      for (const [language, label, help] of [
        ['en', 'Port', 'TCP port.'],
        ['es', 'Puerto', 'Puerto TCP.'],
        ['ca', 'Port TCP', 'Port TCP del servidor.'],
      ]) {
        flushSync(() => setLocale(language));
        expect(target.querySelector('label[for="server.port"]').textContent).toBe(label);
        expect(target.querySelector(`[title="${help}"]`)).toBeTruthy();
        expect(target.querySelector('label[for="future"]').textContent).toBe('Future setting');
        expect(target.querySelector('[title="Future help."]')).toBeTruthy();
      }
    } finally {
      await unmount(component);
      setLocale(locale);
    }
  });

  it.each([
    ['missing values', {}, {}, ['24h', '0', '30']],
    [
      'empty stored values',
      {
        'auth.token_ttl': '',
        'terminal.idle_timeout_min': null,
        'firewall.confirm_window_secs': '',
      },
      {},
      ['24h', '0', '30'],
    ],
    [
      'configured values',
      {
        'auth.token_ttl': '2h',
        'terminal.idle_timeout_min': 0,
        'firewall.confirm_window_secs': 45,
      },
      {},
      ['2h', '0', '45'],
    ],
    [
      'pending edits',
      { 'auth.token_ttl': '2h' },
      { 'auth.token_ttl': '', 'terminal.idle_timeout_min': 5 },
      ['', '5', '30'],
    ],
  ])('displays %s without creating an edit', async (_, values, editing, expected) => {
    const target = document.createElement('div');
    const onChange = vi.fn();
    const component = mount(SettingsTab, { target, props: { fields, values, editing, onChange } });
    try {
      flushSync();
      expect(Array.from(target.querySelectorAll('input'), (input) => input.value)).toEqual(
        expected
      );
      expect(onChange).not.toHaveBeenCalled();
    } finally {
      await unmount(component);
    }
  });
});
