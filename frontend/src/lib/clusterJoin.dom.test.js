import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  authCalls: [],
  authError: null,
  addCalls: [],
  addError: null,
  addNoJob: false,
  jobQueue: [],
  jobError: null,
  jobLog: '',
  readiness: null,
  registered: [],
}));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = {
    listNodes: () => Promise.resolve({ nodes: fx.registered }),
    getHAReadiness: () =>
      fx.readiness ? Promise.resolve(fx.readiness) : Promise.reject(new Error('404')),
    haClusterStatus: () => Promise.resolve({ state: 'idle', steps: [] }),
    haClusterAuth: (body) => {
      fx.authCalls.push(body);
      if (fx.authError) return Promise.reject(fx.authError);
      return Promise.resolve({
        ok: true,
        hosts: [body.host],
        authenticated: [body.host],
      });
    },
    haClusterAddNode: (body) => {
      fx.addCalls.push(body);
      if (fx.addError) return Promise.reject(fx.addError);
      if (fx.addNoJob) return Promise.resolve({});
      return Promise.resolve({
        id: 'job_join_1',
        job_id: 'job_join_1',
        host: body.host,
        status: 'running',
        progress: 0,
      });
    },
    getJob: async () => {
      if (fx.jobError) throw fx.jobError;
      return fx.jobQueue.length > 1
        ? fx.jobQueue.shift()
        : fx.jobQueue[0] || { id: 'job_join_1', status: 'running', progress: 10 };
    },
    getJobLogText: async () => fx.jobLog,
  };
  return { api, auth: { isAdmin: () => true } };
});

import ClusterNodeJoin from './components/ClusterNodeJoin.svelte';
import ClusterWizard from './components/ClusterWizard.svelte';
import { clusterModule } from './stores/clusterModule.svelte.js';

const settle = async (n = 8) => {
  for (let i = 0; i < n; i++) {
    await new Promise((r) => setTimeout(r, 3));
    flushSync();
  }
};

const setVal = (el, v) => {
  el.value = v;
  el.dispatchEvent(new Event('input', { bubbles: true }));
};

const btn = (root, text) =>
  [...root.querySelectorAll('button')].find((b) => (b.textContent || '').trim().includes(text));

let mounted = null;

async function mountJoin(props = {}) {
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(ClusterNodeJoin, {
    target,
    props: { existingNodes: ['node-a', 'node-b'], pollMs: 5, ...props },
  });
  mounted = { app, target };
  await settle();
  return target;
}

async function mountWizardWithCluster() {
  fx.readiness = {
    pacemaker: {
      state: 'observed',
      cluster_name: 'webkvm-ha',
      node_names: ['webkvm-node-a', 'webkvm-node-b'],
    },
  };
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(ClusterWizard, { target, props: { pollMs: 5 } });
  mounted = { app, target };
  await settle(10);
  return target;
}

beforeEach(() => {
  fx.addNoJob = false;
  localStorage.clear();
  localStorage.setItem('webkvm.locale', 'en');
  fx.authCalls = [];
  fx.authError = null;
  fx.addCalls = [];
  fx.addError = null;
  fx.jobQueue = [];
  fx.jobError = null;
  fx.jobLog = '';
  fx.readiness = null;
  fx.registered = [];
  clusterModule.proxmoxManaged = false;
  clusterModule.status = null;
  clusterModule.error = '';
});

afterEach(() => {
  if (mounted) {
    unmount(mounted.app);
    mounted.target.remove();
    mounted = null;
  }
  document.body.innerHTML = '';
});

describe('ClusterNodeJoin', () => {
  it('renders join form inside ClusterWizard for an existing cluster', async () => {
    const t = await mountWizardWithCluster();
    expect(t.querySelector('[data-testid=cw-existing-cluster]')).toBeTruthy();
    expect(t.querySelector('[data-testid=join-form]')).toBeTruthy();
    expect(t.querySelector('#cnj-host')).toBeTruthy();
    expect(t.querySelector('#cnj-address')).toBeTruthy();
    expect(t.querySelector('#cnj-username').value).toBe('hacluster');
    expect(t.querySelector('#cnj-password').type).toBe('password');
  });

  it('submits password only to auth, polls job progress and clears password on completion', async () => {
    const secret = 'JoinSecret#99';
    fx.jobQueue = [
      {
        id: 'job_join_1',
        status: 'running',
        progress: 42,
        stage: 'preflight_joiner_clean',
        message: 'verifying joiner has never been clustered',
      },
      {
        id: 'job_join_1',
        status: 'done',
        progress: 100,
        stage: 'done',
        result: {
          host: 'webkvm-node-c',
          state: 'done',
          backup_path: '/opt/webkvm/ha-backups/pre-join-1',
          steps: [
            { id: 'preflight_host_not_in_cluster', state: 'done', detail: 'ok' },
            { id: 'preflight_dns', state: 'done', detail: 'resolved' },
            { id: 'node_add', state: 'done', detail: 'node added and started' },
            { id: 'verify_online', state: 'done', detail: '3/3 nodes online' },
          ],
        },
      },
    ];
    fx.jobLog = '10:00:01 checking DNS\n10:00:05 node webkvm-node-c joined and online';

    const onJoined = vi.fn();
    const t = await mountJoin({ onJoined });

    setVal(t.querySelector('#cnj-host'), 'webkvm-node-c');
    setVal(t.querySelector('#cnj-address'), '10.0.0.13');
    setVal(t.querySelector('#cnj-password'), secret);
    flushSync();

    btn(t, 'Authenticate').click();
    await settle(2);

    // Password was sent only in /auth, never in /nodes or localStorage/store.
    expect(fx.authCalls).toEqual([
      {
        host: 'webkvm-node-c',
        address: '10.0.0.13',
        username: 'hacluster',
        password: secret,
      },
    ]);
    expect(fx.addCalls.length).toBe(1);
    expect(JSON.stringify(fx.addCalls[0])).not.toContain(secret);
    expect(fx.addCalls[0]).not.toHaveProperty('password');
    expect(JSON.stringify({ ...localStorage })).not.toContain(secret);
    expect(JSON.stringify(clusterModule)).not.toContain(secret);

    // Progress renders during polling. The intermediate value only lives one
    // 5 ms poll cycle before the next poll reports done, so wait for it
    // instead of relying on a fixed settle count that races on slow runners.
    const progress = t.querySelector('[data-testid=join-progress]');
    expect(progress).toBeTruthy();
    await vi.waitFor(() => {
      expect(progress.textContent).toContain('%');
    });

    // Wait for completion.
    await settle(12);
    expect(t.querySelector('[data-testid=join-success]')).toBeTruthy();
    expect(t.textContent).toContain('100%');
    expect(t.textContent).toContain('3/3 nodes online');
    expect(t.querySelector('[data-testid=join-log]').textContent).toContain(
      'node webkvm-node-c joined and online'
    );
    expect(onJoined).toHaveBeenCalled();

    // Return to form ("Add another node") and confirm password field is empty.
    btn(t, 'Add another node').click();
    await settle(2);
    expect(t.querySelector('#cnj-password').value).toBe('');
  });

  it('shows preflight failure code reason, failed step, job log, and clears password', async () => {
    const secret = 'JoinSecret#99';
    fx.jobQueue = [
      {
        id: 'job_join_1',
        status: 'error',
        progress: 42,
        error_code: 'joiner_already_clustered',
        error: 'joiner node3 already has cluster configuration or active cluster services',
        result: {
          host: 'node3',
          state: 'failed',
          failed_step: 'preflight_joiner_clean',
          error_code: 'joiner_already_clustered',
          error: 'joiner node3 already has cluster configuration or active cluster services',
          steps: [
            { id: 'preflight_host_not_in_cluster', state: 'done' },
            {
              id: 'preflight_joiner_clean',
              state: 'failed',
              detail: 'joiner node3 already has cluster configuration',
            },
          ],
          commands_remaining: ['sudo pcs status'],
        },
      },
    ];
    fx.jobLog = '10:00:02 FAILED preflight_joiner_clean (joiner_already_clustered)';

    const t = await mountJoin();
    setVal(t.querySelector('#cnj-host'), 'node3');
    setVal(t.querySelector('#cnj-password'), secret);
    flushSync();

    btn(t, 'Authenticate').click();
    await settle(10);

    const errAlert = t.querySelector('[data-testid=join-error]');
    expect(errAlert).toBeTruthy();
    expect(errAlert.textContent).toContain('already belongs to a cluster');
    expect(errAlert.textContent).toContain('Joiner has no prior cluster');
    expect(t.querySelector('[data-testid=join-log]').textContent).toContain(
      'joiner_already_clustered'
    );
    expect(t.querySelector('[data-testid=join-commands-remaining]').textContent).toContain(
      'sudo pcs status'
    );

    btn(t, 'Try again').click();
    await settle(2);
    expect(t.querySelector('#cnj-password').value).toBe('');
  });

  it('handles PROXMOX_MANAGED and PACEMAKER_RUNNING error codes and clears password', async () => {
    fx.authError = Object.assign(new Error('pve'), { code: 'PROXMOX_MANAGED', status: 409 });
    const t = await mountJoin();
    setVal(t.querySelector('#cnj-host'), 'node3');
    setVal(t.querySelector('#cnj-password'), 'Secret123!');
    flushSync();

    btn(t, 'Authenticate').click();
    await settle(4);

    expect(clusterModule.proxmoxManaged).toBe(true);
    expect(t.querySelector('#cnj-password').value).toBe('');
    expect(btn(t, 'Authenticate').disabled).toBe(true);

    // Reset PVE flag and verify PACEMAKER_RUNNING translation on /nodes error.
    clusterModule.proxmoxManaged = false;
    fx.authError = null;
    fx.addError = Object.assign(new Error('pm running'), {
      code: 'PACEMAKER_RUNNING',
      status: 409,
    });
    setVal(t.querySelector('#cnj-password'), 'Secret123!');
    flushSync();
    btn(t, 'Authenticate').click();
    await settle(4);

    const errBox = t.querySelector('[data-testid=join-error]');
    expect(errBox).toBeTruthy();
    expect(errBox.textContent).toContain('Pacemaker is running');
  });

  it('never reports success when the API accepts without a job id', async () => {
    fx.addNoJob = true;
    const t = await mountJoin({});
    setVal(t.querySelector('#cnj-host'), 'n3');
    setVal(t.querySelector('#cnj-password'), 'JoinSecret#99');
    flushSync();
    btn(t, 'Authenticate').click();
    await settle(14);

    expect(t.querySelector('[data-testid=join-success]')).toBeFalsy();
    expect(t.querySelector('[data-testid=join-error]')).toBeTruthy();
  });
});
