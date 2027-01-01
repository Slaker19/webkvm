import { describe, it, expect } from 'vitest';
import { entryScript, serverHasNewBuild } from './staleBuild.js';

const page = (name) => `<script type="module" crossorigin src="/assets/${name}.js"></script>`;
const doc = (src) => ({ querySelector: () => (src ? { getAttribute: () => src } : null) });
const answer =
  (body, ok = true) =>
  async () => ({ ok, text: async () => body });

describe('serverHasNewBuild', () => {
  it('reads the entry script of the page', () => {
    expect(entryScript(page('index-A'))).toBe('/assets/index-A.js');
    expect(entryScript('<p>nothing</p>')).toBe('');
  });
  it('is true only when the server serves another build', async () => {
    const mine = doc('/assets/index-A.js');
    expect(await serverHasNewBuild(mine, answer(page('index-B')))).toBe(true);
    // Same build: the file failed for another reason, and a reload would loop.
    expect(await serverHasNewBuild(mine, answer(page('index-A')))).toBe(false);
  });
  it('is false when it cannot tell', async () => {
    const mine = doc('/assets/index-A.js');
    expect(await serverHasNewBuild(mine, answer('', false))).toBe(false);
    expect(await serverHasNewBuild(mine, answer('<p>proxy login</p>'))).toBe(false);
    expect(
      await serverHasNewBuild(mine, async () => {
        throw new Error('offline');
      })
    ).toBe(false);
    expect(await serverHasNewBuild(doc(''), answer(page('index-B')))).toBe(false);
  });
});
