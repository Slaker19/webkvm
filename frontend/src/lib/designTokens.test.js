import { describe, it, expect } from 'vitest';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

// The design tokens carry two jobs that pull in opposite directions: accent
// used as TEXT on a dark surface needs a light shade, while a FILLED button
// with white text needs a dark one. Collapsing them broke 383 `text-accent`
// usages once. These two guards keep that from happening silently again.

const css = readFileSync(new URL('../app.css', import.meta.url), 'utf8');

function declarations(selector) {
  const at = css.indexOf(selector);
  if (at < 0) return {};
  const start = css.indexOf('{', at);
  let depth = 0;
  for (let i = start; i < css.length; i++) {
    if (css[i] === '{') depth++;
    else if (css[i] === '}' && --depth === 0) {
      const out = {};
      for (const m of css.slice(start + 1, i).matchAll(/(--[a-z-]+)\s*:\s*([^;]+);/g)) {
        out[m[1]] = m[2].trim();
      }
      return out;
    }
  }
  return {};
}

function luminance(hex) {
  const h = hex.replace('#', '');
  if (h.length !== 6) return null;
  const [r, g, b] = [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16) / 255);
  const f = (c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}

function contrast(fg, bg) {
  const a = luminance(fg);
  const b = luminance(bg);
  if (a === null || b === null) return null;
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

const base = declarations(':root {');
const themes = {
  zinc: { ...base },
  oled: { ...base, ...declarations("html[data-theme='oled']") },
  light: { ...base, ...declarations("html[data-theme='light']") },
};
const accents = ['emerald', 'blue', 'violet', 'amber', 'rose'];

function resolved(theme, accent) {
  const variant = declarations(`html[data-accent='${accent}']`);
  const lightVariant = declarations(`html[data-theme='light'][data-accent='${accent}']`);
  return { ...themes[theme], ...variant, ...(theme === 'light' ? lightVariant : {}) };
}

describe('design tokens keep their two jobs apart', () => {
  for (const theme of Object.keys(themes)) {
    for (const accent of accents) {
      const t = resolved(theme, accent);

      it(`${theme}/${accent}: a filled button passes AA with white text`, () => {
        const ratio = contrast(t['--primary-strong'], '#ffffff');
        expect(ratio, `${t['--primary-strong']} on white`).toBeGreaterThanOrEqual(4.5);
      });

      it(`${theme}/${accent}: accent text is readable on the card`, () => {
        const ratio = contrast(t['--accent'], t['--card']);
        expect(ratio, `${t['--accent']} on ${t['--card']}`).toBeGreaterThanOrEqual(4.5);
      });

      it(`${theme}/${accent}: the focus ring is visible`, () => {
        const ratio = contrast(t['--ring'], t['--card']);
        expect(ratio, `${t['--ring']} on ${t['--card']}`).toBeGreaterThanOrEqual(3);
      });
    }
  }
});

describe('no component paints white text on the bright accent', () => {
  function walk(dir, out = []) {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name);
      if (statSync(p).isDirectory()) walk(p, out);
      else if (p.endsWith('.svelte')) out.push(p);
    }
    return out;
  }

  it('finds no bg-accent + text-accent-foreground', () => {
    const offenders = [];
    for (const file of walk(new URL('.', import.meta.url).pathname)) {
      readFileSync(file, 'utf8')
        .split('\n')
        .forEach((line, n) => {
          if (/bg-accent(?![\w/-])/.test(line) && /text-(accent-foreground|white)\b/.test(line)) {
            offenders.push(`${file}:${n + 1}`);
          }
        });
    }
    expect(offenders, offenders.join('\n')).toEqual([]);
  });
});
