import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({ createToken: vi.fn(), listTokens: vi.fn(), auditForward: vi.fn() }));

vi.mock('$lib/stores/auth.svelte.js', () => ({
  api: new Proxy(
    {
      createToken: (...args) => fx.createToken(...args),
      listTokens: (...args) => fx.listTokens(...args),
      auditForward: (...args) => fx.auditForward(...args),
      me: () => Promise.resolve({ username: 'ana', role: 'admin' }),
      listAudit: () => Promise.resolve({ entries: [], total: 0 }),
      verifyAudit: () => Promise.resolve({ ok: true }),
    },
    {
      get(target, prop) {
        if (prop in target) return target[prop];
        if (typeof prop !== 'string') return undefined;
        return () => Promise.resolve({});
      },
    }
  ),
  auth: {
    setMustChange: () => {},
    setAvatar: () => {},
    user: 'ana',
    role: 'admin',
    isAdmin: () => true,
    isLoggedIn: true,
    status: 'in',
  },
}));
vi.mock('$lib/router.svelte.js', () => ({
  navigate: vi.fn(),
  getRoute: () => ({ name: 'account', path: '/account', params: {}, query: {} }),
}));

import Account from '../routes/Account.svelte';
import AuditLog from '../routes/AuditLog.svelte';

let app;
const settle = async () => {
  for (let i = 0; i < 8; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
};
const button = (text) =>
  [...document.querySelectorAll('button')].find((b) => b.textContent.trim().startsWith(text));

beforeEach(() => {
  localStorage.setItem('webkvm.locale', 'en');
  for (const fn of Object.values(fx)) fn.mockReset();
  fx.createToken.mockResolvedValue({ plain: 'wvmb_x', token: {} });
  fx.listTokens.mockResolvedValue({
    tokens: [
      { id: '1', name: 'ci', prefix: 'wvmb_1', scopes: ['read', 'power'] },
      { id: '2', name: 'old', prefix: 'wvmb_2', scopes: null },
    ],
  });
});
afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  document.body.innerHTML = '';
});

describe('API token scopes', () => {
  it('shows the access of each token and creates a limited one', async () => {
    app = mount(Account, { target: document.body });
    await settle();
    button('API').click();
    await settle();
    expect(document.body.textContent).toContain('View · Power');
    expect(document.body.textContent).toContain('Full access');

    button('New token').click();
    await settle();
    const name = document.querySelector('#tok-name');
    name.value = 'ci2';
    name.dispatchEvent(new Event('input', { bubbles: true }));
    document.querySelectorAll('input[name="tok-access"]')[1].click();
    await settle();
    button('Create').click();
    await settle();
    // Limited to nothing is a mistake, never a full token.
    expect(fx.createToken).not.toHaveBeenCalled();
    document.querySelector('input[type="checkbox"][value="backup"]').click();
    await settle();
    button('Create').click();
    await settle();
    expect(fx.createToken).toHaveBeenCalledWith('ci2', 720, ['backup']);
  });
});

describe('audit forwarding', () => {
  it('shows its state only when it is on', async () => {
    fx.auditForward.mockResolvedValue({ enabled: true, pending: 3, error: 'connection refused' });
    app = mount(AuditLog, { target: document.body });
    await settle();
    expect(document.body.textContent).toContain('not delivering (3 waiting)');
    await unmount(app);
    fx.auditForward.mockResolvedValue({ enabled: false });
    app = mount(AuditLog, { target: document.body });
    await settle();
    expect(document.body.textContent).not.toContain('Syslog');
  });
});
