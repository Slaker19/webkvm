import { describe, expect, it } from 'vitest';
import { progressLabel } from './progress.js';

describe('progressLabel', () => {
  const t = (key, vars) => key + JSON.stringify(vars || {});
  it('names the stage of copying the disks of a running VM', () => {
    expect(progressLabel('copy_disks', { name: 'web', i: 1, n: 2 }, '', t)).toBe(
      'backup.progress.copyDisks{"name":"web","i":1,"n":2}'
    );
  });
  it('falls back for a stage it does not know', () => {
    expect(progressLabel('new_stage', {}, 'text', t)).toBe('text');
  });
});
