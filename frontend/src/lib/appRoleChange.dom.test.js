import { it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import App from '../App.svelte';
import { auth } from './stores/auth.svelte.js';

// The server ends the event stream when an account changes. The open app must
// react to that by itself, with the real stores and no reload.
let role;
let sources;
let app;

class Source {
  constructor() {
    this.handlers = {};
    sources.push(this);
  }
  addEventListener(type, fn) {
    this.handlers[type] = fn;
  }
  close() {}
}

beforeEach(() => {
  role = 'admin';
  sources = [];
  localStorage.clear();
  localStorage.setItem('webkvm.locale', 'en');
  window.location.hash = '#/users';
  vi.stubGlobal('EventSource', Source);
  vi.stubGlobal(
    'fetch',
    vi.fn((url) =>
      Promise.resolve(
        new Response(
          JSON.stringify(String(url).endsWith('/auth/me') ? { username: 'ana', role } : []),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        )
      )
    )
  );
});

afterEach(async () => {
  if (app) await unmount(app);
  app = null;
  document.body.innerHTML = '';
  vi.unstubAllGlobals();
});

it('drops admin pages when the server ends the stream after a demotion', async () => {
  app = mount(App, { target: document.body });
  const denied = () => document.body.textContent.includes('Access denied');
  await vi.waitFor(
    () => {
      flushSync();
      expect(sources.length).toBe(1);
      expect(document.querySelector('main h1')?.textContent).toContain('Users');
    },
    { timeout: 10000 }
  );
  expect(auth.role).toBe('admin');
  expect(denied()).toBe(false);

  role = 'viewer';
  sources[0].handlers.error();
  await vi.waitFor(() => {
    flushSync();
    expect(auth.role).toBe('viewer');
    expect(denied()).toBe(true);
  });
}, 20000);
