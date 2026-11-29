// Pure helpers for graceful single-node removal from an existing Pacemaker/Corosync
// cluster (HA Phase 3a). Kept separate from the Svelte component so validation,
// request shaping, and step-state derivation are unit-testable in Node.

export const REMOVE_NODE_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;

export const REMOVE_STEPS_ORDER = [
  'preflight_node_online',
  'preflight_no_workloads',
  'preflight_drbd_redundancy',
  'preflight_quorum_retained',
  'preflight_backup',
  'evacuate_node',
  'node_remove',
  'verify_removed',
];

export function validateRemoveForm({ node = '', confirm = '' } = {}) {
  const target = String(node || '').trim();
  const rawConfirm = String(confirm || '');
  const errors = {
    node: REMOVE_NODE_RE.test(target) ? null : 'node_required',
    confirm: !target || rawConfirm !== target ? 'confirm_mismatch' : null,
  };
  return {
    errors,
    valid: !errors.node && !errors.confirm,
  };
}

export function buildNodeRemoveBody({ confirm = '', idempotencyKey = '' } = {}) {
  const body = {
    confirm: String(confirm || ''),
  };
  const key = String(idempotencyKey || '').trim();
  if (key) body.idempotency_key = key;
  return body;
}

export function generateRemoveIdempotencyKey(node) {
  const safeHost = String(node || 'node')
    .trim()
    .replace(/[^A-Za-z0-9._-]/g, '-')
    .slice(0, 32);
  return `remove-${safeHost}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
}

export function deriveRemoveSteps(job) {
  const resultSteps = job?.result?.steps;
  if (Array.isArray(resultSteps) && resultSteps.length > 0) {
    return resultSteps;
  }
  const stage = String(job?.stage || '').trim();
  if (!stage) {
    return REMOVE_STEPS_ORDER.map((id) => ({ id, state: 'pending', detail: '' }));
  }
  if (stage === 'done' || stage === 'move_done' || job?.status === 'done') {
    return REMOVE_STEPS_ORDER.map((id) => ({ id, state: 'done', detail: '' }));
  }
  const activeIdx = REMOVE_STEPS_ORDER.indexOf(stage);
  return REMOVE_STEPS_ORDER.map((id, idx) => {
    if (activeIdx === -1) return { id, state: 'pending', detail: '' };
    if (idx < activeIdx) return { id, state: 'done', detail: '' };
    if (idx === activeIdx) {
      return {
        id,
        state: job?.status === 'error' ? 'failed' : 'running',
        detail: job?.status === 'error' ? job?.error || '' : job?.message || '',
      };
    }
    return { id, state: 'pending', detail: '' };
  });
}
