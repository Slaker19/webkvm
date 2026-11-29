import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  removeCalls: [],
  removeError: null,
  removeNoJob: false,
  jobQueue: [],
  jobError: null,
  jobLog: '',
  clusterStatus: { state: 'idle', steps: [] },
  readiness: null,
  registered: [],
}));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = {
    listNodes: () => Promise.resolve({ nodes: fx.registered }),
    getHAReadiness: () =>
      fx.readiness ? Promise.resolve(fx.readiness) : Promise.reject(new Error('404')),
    haClusterStatus: () => Promise.resolve(fx.clusterStatus),
    haClusterRemoveNode: (name, body) => {
      fx.removeCalls.push({ name, body });
      if (fx.removeError) return Promise.reject(fx.removeError);
      if (fx.removeNoJob) return Promise.resolve({});
      return Promise.resolve({
        id: 'job_remove_1',
        job_id: 'job_remove_1',
        host: name,
        status: 'running',
        progress: 0,
      });
    },
    getJob: async () => {
      if (fx.jobError) throw fx.jobError;
      return fx.jobQueue.length > 1
        ? fx.jobQueue.shift()
        : fx.jobQueue[0] || { id: 'job_remove_1', status: 'running', progress: 10 };
    },
    getJobLogText: async () => fx.jobLog,
  };
  return { api, auth: { isAdmin: () => true } };
});

import ClusterNodeRemove from './components/ClusterNodeRemove.svelte';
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

const selectVal = (el, v) => {
  el.value = v;
  el.dispatchEvent(new Event('change', { bubbles: true }));
};

let mounted = null;

async function mountComp(Comp, props = {}) {
  const target = document.createElement('div');
  document.body.appendChild(target);
  const app = mount(Comp, { target, props });
  mounted = { app, target };
  await settle(10);
  return target;
}

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem('webkvm.locale', 'en');
  fx.removeCalls = [];
  fx.removeError = null;
  fx.removeNoJob = false;
  fx.jobQueue = [];
  fx.jobError = null;
  fx.jobLog = '';
  fx.clusterStatus = { state: 'idle', steps: [] };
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

describe('ClusterNodeRemove (Phase 3a)', () => {
  it('enables remove submit only when allowed AND exact node name is typed', async () => {
    const t = await mountComp(ClusterNodeRemove, {
      existingNodes: ['webkvm-node-a', 'webkvm-node-b', 'webkvm-node-c'],
      disabled: false,
      pollMs: 5,
    });

    const submit = t.querySelector('[data-testid=cnr-submit]');
    expect(submit.disabled).toBe(true);

    selectVal(t.querySelector('#cnr-node'), 'webkvm-node-c');
    flushSync();
    expect(submit.disabled).toBe(true);

    // Partial / mismatched name keeps submit disabled
    setVal(t.querySelector('#cnr-confirm'), 'webkvm-node-b');
    flushSync();
    expect(submit.disabled).toBe(true);

    // Exact node name enables submit
    setVal(t.querySelector('#cnr-confirm'), 'webkvm-node-c');
    flushSync();
    expect(submit.disabled).toBe(false);
  });

  it('stays disabled when remove_node is not allowed even if confirmation is typed', async () => {
    const t = await mountComp(ClusterNodeRemove, {
      existingNodes: ['n1', 'n2', 'n3'],
      disabled: true,
      pollMs: 5,
    });

    expect(t.querySelector('[data-testid=remove-disabled-notice]')).toBeTruthy();
    expect(t.querySelector('#cnr-node').disabled).toBe(true);
    expect(t.querySelector('#cnr-confirm').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cnr-submit]').disabled).toBe(true);
  });

  it('disables remove action in ClusterWizard when cluster_state omits remove_node', async () => {
    fx.clusterStatus = {
      state: 'idle',
      steps: [],
      cluster_state: {
        state: 'degraded',
        cluster_name: 'webkvm-ha',
        nodes_configured: 3,
        nodes_online: 2,
        node_names: ['n1', 'n2', 'n3'],
        reasons: [{ code: 'node_offline', text: 'offline: n3' }],
        allowed_actions: ['view_diagnostics'],
      },
    };
    const t = await mountComp(ClusterWizard, { pollMs: 5 });
    expect(t.querySelector('[data-testid=cluster-action-remove]').disabled).toBe(true);
  });

  it('renders job progress, preflights, log, final state and rejoin guidance on removal', async () => {
    fx.clusterStatus = {
      state: 'idle',
      steps: [],
      cluster_state: {
        state: 'formed',
        cluster_name: 'webkvm-ha',
        nodes_configured: 3,
        nodes_online: 3,
        node_names: ['webkvm-node-a', 'webkvm-node-b', 'webkvm-node-c'],
        reasons: [],
        allowed_actions: ['auth_hosts', 'join_node', 'remove_node', 'view_diagnostics'],
      },
    };
    fx.jobQueue = [
      {
        id: 'job_remove_1',
        status: 'running',
        progress: 46,
        stage: 'preflight_quorum_retained',
        message: 'checking surviving cluster quorum after removing webkvm-node-c',
      },
      {
        id: 'job_remove_1',
        status: 'done',
        progress: 100,
        stage: 'done',
        result: {
          host: 'webkvm-node-c',
          state: 'done',
          nodes_online: 2,
          nodes_configured: 2,
          backup_path: '/opt/webkvm/ha-backups/pre-remove-webkvm-node-c-1',
          rejoin_guidance: [
            'sudo pcs host auth -u hacluster webkvm-node-c',
            'sudo pcs cluster node add webkvm-node-c --start --enable',
          ],
          steps: [
            { id: 'preflight_node_online', state: 'done', detail: 'online' },
            { id: 'preflight_no_workloads', state: 'done', detail: 'no workloads' },
            { id: 'preflight_drbd_redundancy', state: 'done', detail: '>=2 UpToDate' },
            { id: 'preflight_quorum_retained', state: 'done', detail: '2/2 online' },
            {
              id: 'preflight_backup',
              state: 'done',
              detail: '/opt/webkvm/ha-backups/pre-remove-1',
            },
            { id: 'evacuate_node', state: 'done', detail: 'target clear' },
            { id: 'node_remove', state: 'done', detail: 'removed' },
            { id: 'verify_removed', state: 'done', detail: '2/2 online, target clean' },
          ],
        },
      },
    ];
    fx.jobLog = '08:00:01 $ pcs cluster node remove webkvm-node-c\n08:00:04 node removed cleanly';

    const t = await mountComp(ClusterWizard, { pollMs: 5 });
    t.querySelector('[data-testid=cluster-action-remove]').click();
    await settle(2);

    expect(t.querySelector('[data-testid=cluster-node-remove]')).toBeTruthy();
    selectVal(t.querySelector('#cnr-node'), 'webkvm-node-c');
    setVal(t.querySelector('#cnr-confirm'), 'webkvm-node-c');
    flushSync();

    t.querySelector('[data-testid=cnr-submit]').click();
    await settle(10);

    expect(fx.removeCalls.length).toBe(1);
    expect(fx.removeCalls[0].name).toBe('webkvm-node-c');
    expect(fx.removeCalls[0].body.confirm).toBe('webkvm-node-c');
    expect(fx.removeCalls[0].body.idempotency_key).toMatch(/^remove-webkvm-node-c-/);

    const progress = t.querySelector('[data-testid=remove-progress]');
    expect(progress).toBeTruthy();
    expect(progress.textContent).toContain('%');
    expect(
      t.querySelectorAll('[data-testid=remove-steps] li, [data-testid=remove-steps] > *').length
    ).toBeGreaterThan(0);

    await settle(12);
    expect(t.querySelector('[data-testid=remove-success]')).toBeTruthy();
    expect(t.textContent).toContain('100%');
    expect(t.textContent).toContain('2/2 nodes online');
    expect(t.querySelector('[data-testid=remove-rejoin-guidance]').textContent).toContain(
      'pcs cluster node add webkvm-node-c'
    );
    expect(t.querySelector('[data-testid=remove-log]').textContent).toContain(
      'pcs cluster node remove webkvm-node-c'
    );
  });

  it('renders preflight error code and remaining commands on failure', async () => {
    fx.jobQueue = [
      {
        id: 'job_remove_1',
        status: 'error',
        progress: 34,
        error_code: 'storage_redundancy_risk',
        error: 'removing n3 would leave only 1 surviving UpToDate replica(s) for linstor_db',
        result: {
          host: 'n3',
          state: 'failed',
          failed_step: 'preflight_drbd_redundancy',
          error_code: 'storage_redundancy_risk',
          error: 'removing n3 would leave only 1 surviving UpToDate replica(s) for linstor_db',
          steps: [
            { id: 'preflight_node_online', state: 'done', detail: 'online' },
            { id: 'preflight_no_workloads', state: 'done', detail: 'clear' },
            { id: 'preflight_drbd_redundancy', state: 'failed', detail: '1 surviving UpToDate' },
          ],
          commands_remaining: ['sudo pcs status'],
        },
      },
    ];
    fx.jobLog = '08:00:02 FAILED preflight_drbd_redundancy (storage_redundancy_risk)';

    const t = await mountComp(ClusterNodeRemove, {
      existingNodes: ['n1', 'n2', 'n3'],
      disabled: false,
      pollMs: 5,
    });
    selectVal(t.querySelector('#cnr-node'), 'n3');
    setVal(t.querySelector('#cnr-confirm'), 'n3');
    flushSync();

    t.querySelector('[data-testid=cnr-submit]').click();
    await settle(10);

    const errBox = t.querySelector('[data-testid=remove-error]');
    expect(errBox).toBeTruthy();
    expect(errBox.textContent).toContain('fewer than 2 surviving UpToDate DRBD replicas');
    expect(t.querySelector('[data-testid=remove-commands-remaining]').textContent).toContain(
      'sudo pcs status'
    );
  });

  it('never reports success when the API accepts without a job id', async () => {
    fx.removeNoJob = true;
    const t = await mountComp(ClusterNodeRemove, {
      existingNodes: ['n1', 'n2', 'n3'],
      disabled: false,
      pollMs: 5,
    });
    selectVal(t.querySelector('#cnr-node'), 'n3');
    setVal(t.querySelector('#cnr-confirm'), 'n3');
    flushSync();
    t.querySelector('[data-testid=cnr-submit]').click();
    await settle(12);

    expect(t.querySelector('[data-testid=remove-success]')).toBeFalsy();
    expect(t.querySelector('[data-testid=remove-error]')).toBeTruthy();
  });

  it('reuses the same idempotency key when retrying after a network error', async () => {
    const t = await mountComp(ClusterNodeRemove, {
      existingNodes: ['n1', 'n2', 'n3'],
      disabled: false,
      pollMs: 5,
    });
    selectVal(t.querySelector('#cnr-node'), 'n3');
    setVal(t.querySelector('#cnr-confirm'), 'n3');
    flushSync();

    // Accepted on the server but the response never arrives.
    fx.removeError = new Error('network down');
    t.querySelector('[data-testid=cnr-submit]').click();
    await settle(6);
    expect(t.querySelector('[data-testid=remove-error]')).toBeTruthy();

    // Retry: back to the form, same node, same key.
    fx.removeError = null;
    const retry = [...t.querySelectorAll('button')].find((b) =>
      (b.textContent || '').toLowerCase().includes('try again')
    );
    retry.click();
    await settle(4);
    // The form comes back empty: the confirmation must be retyped.
    selectVal(t.querySelector('#cnr-node'), 'n3');
    setVal(t.querySelector('#cnr-confirm'), 'n3');
    flushSync();
    t.querySelector('[data-testid=cnr-submit]').click();
    await settle(6);

    expect(fx.removeCalls.length).toBe(2);
    expect(fx.removeCalls[1].body.idempotency_key).toBe(fx.removeCalls[0].body.idempotency_key);
  });
});
