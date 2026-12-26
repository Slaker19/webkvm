// An icon name that Icon.svelte does not know shows as an empty box, without any error.
import { test, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';

const src = path.resolve(import.meta.dirname, '..');
const read = (file) => fs.readFileSync(path.join(src, file), 'utf8');

test('every icon named in the interface exists', () => {
  const icon = read('lib/components/Icon.svelte');
  const registry = icon.slice(icon.indexOf('const registry = {'));
  const known = new Set(
    [...registry.matchAll(/^ {4}(?:'([\w-]+)'|(\w+)): \w+,$/gm)].map((m) => m[1] || m[2])
  );
  expect(known.size, 'the icon registry could not be read').toBeGreaterThan(50);

  const missing = [];
  for (const file of fs.readdirSync(src, { recursive: true })) {
    // lib/components/ui has its own names for sizes (icon: 'size-8').
    if (!/\.(svelte|js)$/.test(file) || /\.test\.js$|components\/ui\//.test(file)) continue;
    const names = read(file).matchAll(
      /<Icon\s+name="([\w-]+)"|\bicon="([\w-]+)"|\bicon: '([\w-]+)'|hwRow\(\s*'([\w-]+)'/g
    );
    for (const m of names) {
      const name = m[1] || m[2] || m[3] || m[4];
      if (!known.has(name)) missing.push(`${file}: ${name}`);
    }
  }
  expect(missing).toEqual([]);
});
