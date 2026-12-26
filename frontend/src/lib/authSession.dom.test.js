import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

// Which 401s mean "your session expired"? Only those hitting a user who
// actually had a session. A wrong password, a first visit, or requests
// straggling in after a deliberate logout must NOT land on
// /login?reason=session_expired (the amber "Tu sesión ha caducado").
const nav = vi.hoisted(() => ({ calls: [] }));
vi.mock('$lib/router.svelte.js', () => ({
  navigate: (path, opts) => nav.calls.push({ path, opts }),
}));

const json = (status, body) =>
  Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    })
  );

const settle = async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
};

let auth, api;
beforeEach(async () => {
  vi.resetModules();
  localStorage.clear();
  nav.calls = [];
  ({ auth, api } = await import('./stores/auth.svelte.js'));
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const lastReason = () => nav.calls.at(-1)?.opts?.query?.reason ?? null;

describe('request time limit', () => {
  afterEach(() => vi.useRealTimers());

  // A server that accepts the connection and never answers.
  const hang = () =>
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_url, { signal }) =>
          new Promise((_resolve, reject) => {
            signal.addEventListener('abort', () => reject(new DOMException('x', 'AbortError')));
          })
      )
    );

  it('gives up on a read, and leaves a long change alone', async () => {
    vi.useFakeTimers();
    hang();
    const outcome = (promise) => {
      const state = { error: null };
      promise.catch((err) => (state.error = err));
      return state;
    };
    const read = outcome(api.listNodes());
    const change = outcome(api.createToken('x', 1));
    const slowRead = outcome(api.verifyBackup('t', 'f'));
    const disks = [
      api.deleteSnapshot('vm', 's'),
      api.migrateVM('vm', 'a', 'b'),
      api.restoreAsVM('t', {}),
      api.exportToPveSource({}),
      api.systemBackup(),
    ].map(outcome);
    await vi.advanceTimersByTimeAsync(121_000);
    expect(read.error).toMatchObject({ code: 'timeout', status: 0 });
    expect(change.error).toBeNull();
    expect(slowRead.error).toBeNull();
    await vi.advanceTimersByTimeAsync(31 * 60_000);
    expect(change.error).toMatchObject({ code: 'timeout' });
    expect(slowRead.error).toMatchObject({ code: 'timeout' });
    await vi.advanceTimersByTimeAsync(12 * 60 * 60_000);
    expect(disks.map((d) => d.error)).toEqual(disks.map(() => null));
  });

  it('follows a job for as long as it runs', async () => {
    vi.useFakeTimers();
    const started = Date.now();
    vi.stubGlobal(
      'fetch',
      vi.fn(() =>
        json(200, { id: 'j', status: Date.now() - started < 5 * 60 * 60_000 ? 'running' : 'done' })
      )
    );
    let ended = false;
    const job = api.waitJob('j', { delay: 60_000 }).then(() => (ended = true));
    await vi.advanceTimersByTimeAsync(4 * 60 * 60_000);
    expect(ended).toBe(false);
    await vi.advanceTimersByTimeAsync(2 * 60 * 60_000);
    await job;
  });

  it('clears its timer once the server answers', async () => {
    vi.useFakeTimers();
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(200, { nodes: [] }))
    );
    await api.listNodes();
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe('401 handling', () => {
  it('routes VM detail requests to the node in the current detail URL', async () => {
    window.location.hash = '#/vms/vm-1?tab=history&node=arch';
    let requestedURL = '';
    vi.stubGlobal(
      'fetch',
      vi.fn((url) => {
        requestedURL = String(url);
        return json(200, { logs: 'remote log' });
      })
    );

    await api.getVMLogs('vm-1');
    expect(requestedURL).toContain('/vms/vm-1/logs?lines=200&node=arch');

    window.location.hash = '#/vms/another-vm?node=arch';
    await api.getVMLogs('vm-1');
    expect(requestedURL).not.toContain('node=arch');
  });

  it('wrong password is an invalid-credentials error, not an expired session', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'invalid credentials' }))
    );
    await expect(api.login('admin', 'nope')).rejects.toMatchObject({
      status: 401,
      code: 'invalid_credentials',
    });
    await settle();
    expect(nav.calls).toEqual([]);
  });

  it('a wrong 2FA code does not log the user out either', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'código de verificación 2FA inválido' }))
    );
    await expect(api.login2FA('tok', '000000')).rejects.toMatchObject({
      code: 'invalid_credentials',
    });
    await settle();
    expect(nav.calls).toEqual([]);
  });

  it('first visit (/auth/me 401, nothing remembered) shows no expired banner', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'missing token' }))
    );
    expect(await auth.bootstrap()).toBe(false);
    await settle();
    expect(auth.status).toBe('out');
    expect(lastReason()).toBe(null);
  });

  it('an active session that gets a 401 is reported as expired', async () => {
    auth.setSession('admin', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'invalid or expired token' }))
    );
    await expect(api.listVMs()).rejects.toMatchObject({ status: 401 });
    await settle();
    expect(auth.status).toBe('out');
    expect(lastReason()).toBe('session_expired');
  });

  it('a reload whose remembered session lapsed is reported as expired', async () => {
    localStorage.setItem('user', 'admin');
    vi.resetModules();
    ({ auth, api } = await import('./stores/auth.svelte.js'));
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'invalid or expired token' }))
    );
    await auth.bootstrap();
    await settle();
    expect(lastReason()).toBe('session_expired');
  });

  it('normal logout (and 401s racing it) shows no banner', async () => {
    auth.setSession('admin', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn((url) =>
        String(url).endsWith('/auth/logout')
          ? json(401, { error: 'missing token' })
          : json(401, { error: 'invalid or expired token' })
      )
    );
    auth.logout();
    await api.listVMs().catch(() => {});
    await settle();
    expect(auth.status).toBe('out');
    expect(lastReason()).toBe(null);
  });

  it('revalidate picks up a role changed on the server', async () => {
    auth.setSession('ana', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(200, { username: 'ana', role: 'viewer', avatar: '' }))
    );
    await auth.revalidate();
    expect(auth.role).toBe('viewer');
    expect(auth.isAdmin()).toBe(false);
    expect(localStorage.getItem('role')).toBe('viewer');
    expect(auth.status).toBe('in');
  });

  it('revalidate keeps the session when the server is unreachable', async () => {
    auth.setSession('ana', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.reject(new TypeError('network down')))
    );
    await auth.revalidate();
    expect(auth.role).toBe('admin');
    expect(auth.status).toBe('in');
  });

  it('revalidate signs out a revoked session', async () => {
    auth.setSession('ana', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(401, { error: 'session revoked, please log in again' }))
    );
    await auth.revalidate();
    await settle();
    expect(auth.status).toBe('out');
    expect(lastReason()).toBe('session_expired');
  });

  it('a late revalidate answer does not bring back a closed session', async () => {
    auth.setSession('ana', 'admin');
    let answer;
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise((resolve) => (answer = resolve)))
    );
    const pending = auth.revalidate();
    auth.onUnauthorized();
    answer(await json(200, { username: 'ana', role: 'admin' }));
    await pending;
    expect(auth.status).toBe('out');
    expect(auth.user).toBe('');
  });

  it('waitJob resolves on both done and completed status', async () => {
    auth.setSession('admin', 'admin');
    let call = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(() => {
        call++;
        if (call === 1) return json(200, { id: 'job-1', status: 'running' });
        return json(200, { id: 'job-1', status: 'completed', result: { ok: true } });
      })
    );
    const res = await api.waitJob('job-1', { delay: 1 });
    expect(res).toEqual({ ok: true });
  });

  it('waitJob throws on job error status', async () => {
    auth.setSession('admin', 'admin');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => json(200, { id: 'job-2', status: 'error', error: 'storage error' }))
    );
    await expect(api.waitJob('job-2', { delay: 1 })).rejects.toThrow('storage error');
  });
});
