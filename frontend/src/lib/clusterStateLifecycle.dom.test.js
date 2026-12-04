import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';

const fx = vi.hoisted(() => ({
  module: { enabled: true, busy: false, status: { state: 'installed', steps: [] } },
  clusterStatus: { state: 'idle', steps: [] },
  clusterStatusError: null,
  readiness: null,
  job: null,
  registered: [],
}));

vi.mock('$lib/stores/auth.svelte.js', () => {
  const api = {
    getHAModule: () => Promise.resolve(fx.module),
    listNodes: () => Promise.resolve({ nodes: fx.registered }),
    getHAReadiness: () =>
      fx.readiness ? Promise.resolve(fx.readiness) : Promise.reject(new Error('404')),
    haClusterStatus: () =>
      fx.clusterStatusError
        ? Promise.reject(fx.clusterStatusError)
        : Promise.resolve(fx.clusterStatus),
    getJob: () =>
      fx.job
        ? Promise.resolve(fx.job)
        : Promise.resolve({ id: 'job_x', status: 'running', progress: 0 }),
  };
  return { api, auth: { user: { role: 'admin' }, isAdmin: () => true } };
});

import ClusterModuleCard from './components/ClusterModuleCard.svelte';
import ClusterWizard from './components/ClusterWizard.svelte';
import HaNodeOps from './components/HaNodeOps.svelte';
import { clusterModule } from './stores/clusterModule.svelte.js';

const settle = async (n = 8) => {
  for (let i = 0; i < n; i++) {
    await new Promise((r) => setTimeout(r, 4));
    flushSync();
  }
};

const btnByText = (root, text) =>
  [...root.querySelectorAll('button')].find((b) => (b.textContent || '').trim().includes(text));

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
  fx.module = { enabled: true, busy: false, status: { state: 'installed', steps: [] } };
  fx.clusterStatus = { state: 'idle', steps: [] };
  fx.clusterStatusError = null;
  fx.readiness = null;
  fx.job = null;
  fx.registered = [];
  clusterModule.error = '';
  clusterModule.loaded = false;
  clusterModule.loading = false;
  clusterModule.status = null;
  clusterModule.busy = false;
  clusterModule.enabled = false;
  clusterModule.proxmoxManaged = false;
});

afterEach(() => {
  if (mounted) {
    unmount(mounted.app);
    mounted.target.remove();
    mounted = null;
  }
  document.body.innerHTML = '';
});

describe('Cluster lifecycle server-derived state machine (Phase 2)', () => {
  it('formed state enables join, remove and fence-test actions', async () => {
    const formedState = {
      state: 'formed',
      cluster_name: 'webkvm-ha',
      nodes_configured: 3,
      nodes_online: 3,
      node_names: ['n1', 'n2', 'n3'],
      reasons: [],
      allowed_actions: [
        'auth_hosts',
        'join_node',
        'remove_node',
        'standby_node',
        'fence_test',
        'view_diagnostics',
      ],
    };
    fx.clusterStatus = { state: 'idle', steps: [], cluster_state: formedState };
    const onCheckReadiness = vi.fn();
    const t = await mountComp(ClusterWizard, { pollMs: 5, onCheckReadiness });

    const badge = t.querySelector('[data-testid=cluster-state-badge]');
    expect(badge).toBeTruthy();
    expect(badge.textContent).toContain('Formed');
    expect(badge.textContent).toContain('3/3 nodes online');

    expect(btnByText(t, 'Authenticate & add node').disabled).toBe(false);
    expect(t.querySelector('[data-testid=cluster-action-remove]').disabled).toBe(false);
    expect(t.querySelector('[data-testid=cluster-action-fence-test]').disabled).toBe(false);
    expect(t.querySelector('[data-testid=cluster-action-diagnostics]').disabled).toBe(false);
    expect(t.querySelector('[data-testid=cluster-fail-closed]')).toBeNull();
  });

  it('degraded state disables destructive actions and shows localized reasons + diagnostics', async () => {
    const degradedState = {
      state: 'degraded',
      cluster_name: 'webkvm-ha',
      nodes_configured: 3,
      nodes_online: 2,
      node_names: ['n1', 'n2', 'n3'],
      reasons: [
        { code: 'node_offline', text: 'offline cluster node(s): n3' },
        { code: 'quorum_lost', text: 'cluster has lost quorum' },
      ],
      allowed_actions: ['view_diagnostics'],
    };
    fx.clusterStatus = { state: 'idle', steps: [], cluster_state: degradedState };
    const onCheckReadiness = vi.fn();
    const t = await mountComp(ClusterWizard, { pollMs: 5, onCheckReadiness });

    const badge = t.querySelector('[data-testid=cluster-state-badge]');
    expect(badge.textContent).toContain('Degraded');
    expect(badge.textContent).toContain('One or more cluster nodes are offline (n3)');
    expect(badge.textContent).toContain('Cluster has lost quorum');

    expect(t.querySelector('[data-testid=cluster-degraded-notice]')).toBeTruthy();
    expect(btnByText(t, 'Authenticate & add node').disabled).toBe(true);
    expect(t.querySelector('#cnj-host').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cluster-action-remove]').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cluster-action-fence-test]').disabled).toBe(true);

    const diagBtn = t.querySelector('[data-testid=cluster-action-diagnostics]');
    expect(diagBtn.disabled).toBe(false);
    diagBtn.click();
    expect(onCheckReadiness).toHaveBeenCalled();
  });

  it('unknown state disables all mutations and shows fail-closed message', async () => {
    fx.clusterStatus = {
      state: 'idle',
      steps: [],
      cluster_state: {
        state: 'unknown',
        nodes_configured: 0,
        nodes_online: 0,
        node_names: [],
        reasons: [
          { code: 'pcs_unreachable', text: 'pcs/Pacemaker status is unreachable or unreadable' },
        ],
        allowed_actions: ['view_diagnostics'],
      },
    };
    const t = await mountComp(ClusterWizard, { pollMs: 5 });

    const badge = t.querySelector('[data-testid=cluster-state-badge]');
    expect(badge.textContent).toContain('Unknown (fail-closed)');
    expect(badge.textContent).toContain('pcs/Pacemaker status is unreachable or unreadable');

    const failClosed = t.querySelector('[data-testid=cluster-fail-closed]');
    expect(failClosed).toBeTruthy();
    expect(failClosed.textContent).toContain('fail-closed');

    // Never falls back to cluster creation form when state is unknown.
    expect(t.querySelector('#cw-cluster-name')).toBeNull();
    expect(btnByText(t, 'Authenticate & add node').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cluster-action-remove]').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cluster-action-fence-test]').disabled).toBe(true);
    expect(t.querySelector('[data-testid=cluster-action-diagnostics]').disabled).toBe(false);
  });

  it('status endpoint failure fails closed to unknown in ClusterModuleCard', async () => {
    fx.clusterStatusError = new Error('network error');
    const onCheckReadiness = vi.fn();
    const t = await mountComp(ClusterModuleCard, { onCheckReadiness });

    const card = t.querySelector('[data-testid=cluster-module-lifecycle]');
    expect(card).toBeTruthy();
    expect(card.querySelector('[data-testid=cluster-state-badge]').textContent).toContain(
      'Unknown (fail-closed)'
    );
    expect(card.querySelector('[data-testid=cluster-fail-closed]')).toBeTruthy();
    const diagBtn = card.querySelector('[data-testid=cluster-view-diagnostics]');
    expect(diagBtn).toBeTruthy();
    expect(diagBtn.disabled).toBe(false);
    diagBtn.click();
    expect(onCheckReadiness).toHaveBeenCalled();
  });

  it('forming state with job_id displays active job progress in ClusterWizard and ClusterModuleCard', async () => {
    fx.clusterStatus = {
      state: 'idle',
      steps: [],
      cluster_state: {
        state: 'forming',
        job_id: 'job_join_99',
        cluster_name: 'webkvm-ha',
        nodes_configured: 2,
        nodes_online: 2,
        node_names: ['n1', 'n2'],
        reasons: [{ code: 'join_job_running', text: 'a node join job is currently in progress' }],
        allowed_actions: ['view_diagnostics', 'view_job'],
      },
    };
    fx.job = {
      id: 'job_join_99',
      status: 'running',
      progress: 65,
      stage: 'node_add',
      message: 'joining node n3',
    };

    const t = await mountComp(ClusterWizard, { pollMs: 5 });
    const badge = t.querySelector('[data-testid=cluster-state-badge]');
    expect(badge.textContent).toContain('Forming / joining');
    expect(badge.textContent).toContain('job_join_99');

    const jobBox = t.querySelector('[data-testid=cluster-job-progress]');
    expect(jobBox).toBeTruthy();
    expect(jobBox.textContent).toContain('65%');
    expect(jobBox.textContent).toContain('joining node n3');
    // Setup create button disabled while forming.
    expect(btnByText(t, 'Review plan').disabled).toBe(true);
  });

  it('HaNodeOps disables standby and fence-test when allowed_actions omits them', async () => {
    const readiness = {
      state: 'ready',
      blockers: [],
      pacemaker: {
        state: 'observed',
        node_names: ['n1', 'n2', 'n3'],
        node_states: [
          { name: 'n1', online: true, standby: false },
          { name: 'n2', online: true, standby: false },
          { name: 'n3', online: true, standby: false },
        ],
      },
      fencing: { mode: 'device', tested: false },
      control_plane: { node: 'n1' },
    };

    const t = await mountComp(HaNodeOps, {
      readiness,
      clusterState: {
        state: 'degraded',
        allowed_actions: ['view_diagnostics'],
      },
    });

    expect(t.querySelector('[aria-label="Put n2 in standby"]').disabled).toBe(true);
    expect(t.querySelector('#fence-node').disabled).toBe(true);
    expect(btnByText(t, 'Fence this node now').disabled).toBe(true);
  });

  it('shows how many pcsd certificates are pinned and names the ones that are not', async () => {
    fx.clusterStatus = {
      state: 'idle',
      steps: [],
      cluster_state: {
        state: 'formed',
        reasons: [],
        allowed_actions: ['remove_node', 'view_diagnostics'],
        nodes_configured: 3,
        nodes_online: 3,
        node_names: ['n1', 'n2', 'n3'],
        quorum: true,
        pcsd_pins: { n1: true, n2: true, n3: false },
      },
    };
    const t = await mountComp(ClusterWizard, { pollMs: 5 });

    const pins = t.querySelector('[data-testid=cluster-pcsd-pins]');
    expect(pins).toBeTruthy();
    expect(pins.textContent).toContain('2/3');
    expect(pins.getAttribute('title')).toContain('n3');
  });
});
