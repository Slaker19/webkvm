import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';

vi.stubGlobal('$state', (v) => v);
const { htmlVar, t, tHtml } = await import('../i18n.svelte.js');

// Two call sites once passed a VM or pool name to {@html} unescaped, so a VM
// named `<img src=x onerror=alert(1)>` ran script in the session of the admin.
const XSS = '<img src=x onerror=alert(1)>';

describe('interpolated values', () => {
  it('are plain text in t()', () => {
    const name = `Tom & "Jerry's" <b> $& $1`;
    expect(t('storage.deleteIsoTitle', { name })).toContain(name);
  });

  it('are escaped in tHtml(), unless the code wrote them', () => {
    expect(tHtml('storage.hostDisksDesc', { code: XSS })).not.toContain('<img');
    expect(tHtml('storage.hostDisksDesc', { code: '" onclick="x' })).not.toContain('"');
    expect(tHtml('storage.hostDisksDesc', { code: '&lt;' })).toContain('&amp;lt;');
    expect(tHtml('storage.hostDisksDesc', { code: htmlVar('<code>x</code>') })).toContain(
      '<code>x</code>'
    );
  });

  it('reach {@html} only through tHtml(), and htmlVar() has only literals', () => {
    const files = readdirSync('src', { recursive: true }).filter((f) => f.endsWith('.svelte'));
    for (const f of files) {
      const s = readFileSync(join('src', f), 'utf8').replace(/<!--[\s\S]*?-->|^\s*\/\/.*$/gm, '');
      for (const [use] of s.matchAll(/\{@html\s+\S{0,6}/g))
        expect(use, f).toMatch(/^\{@html tHtml\(/);
      for (const [, arg] of s.matchAll(/htmlVar\(\s*(\S)/g)) expect(arg, f).toBe("'");
    }
  });
});
