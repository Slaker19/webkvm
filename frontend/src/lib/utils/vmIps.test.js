import { describe, it, expect } from 'vitest';
import { appUrl } from './vmIps.js';

describe('appUrl', () => {
  it('builds an address that opens', () => {
    expect(appUrl('10.0.0.5', ':3001/')).toBe('http://10.0.0.5:3001/');
    expect(appUrl('10.0.0.5', '/nextcloud')).toBe('http://10.0.0.5/nextcloud');
    expect(appUrl('10.0.0.5', ':9443')).toBe('https://10.0.0.5:9443/');
    expect(appUrl('fd00::5', '/')).toBe('http://[fd00::5]/');
  });
  it('has none without an IP or a web', () => {
    expect(appUrl('', ':3001/')).toBe('');
    expect(appUrl('10.0.0.5', ':22/')).toBe('');
    expect(appUrl('10.0.0.5', '')).toBe('');
    expect(appUrl('10.0.0.5', '@evil')).toBe('');
  });
});
