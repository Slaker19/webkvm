import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';

// A container (Incus) pool created as a local directory must offer the same
// folder picker as a KVM/ISO pool: typing /var/lib/incus/... by hand is where
// a typo sends the pool somewhere it should not live. The picker was missing
// on that branch once; this keeps it from silently disappearing again.
const src = readFileSync(
  new URL('./components/storage/CreatePoolDialog.svelte', import.meta.url),
  'utf8'
);

describe('storage pool dialog', () => {
  it('shows the local folder picker for an Incus dir pool, only for dir', () => {
    const start = src.indexOf('id="create-pool-path"');
    const end = src.indexOf("{:else if poolKind === 'dir'}", start);
    expect(start).toBeGreaterThan(-1);
    expect(end).toBeGreaterThan(start);
    const containerBranch = src.slice(start, end);
    expect(containerBranch).toContain("{#if poolKind === 'dir'}");
    expect(containerBranch).toContain('<LocalFolderBrowser');
    expect(containerBranch).toContain('onSelect={(p) => (poolPath = p)}');
  });
});
