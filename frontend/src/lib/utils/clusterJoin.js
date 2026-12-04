// Pure helpers for adding a node to an existing Pacemaker/Corosync cluster.
// Kept separate from the Svelte component so validation, request shaping,
// and step-state derivation are unit-testable in Node without a DOM.
import { isIP } from './clusterWizard.js';

export const JOIN_HOST_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;
export const AUTH_USERNAME_RE = /^[A-Za-z_][A-Za-z0-9._-]{0,63}$/;

// Normalizes a pcsd certificate SHA-256 fingerprint the way the server does:
// accepts `openssl x509 -fingerprint -sha256` output, colon-separated or bare
// hex. Returns 64 lowercase hex digits, '' for empty input, or null if invalid.
export function normalizePcsdFingerprint(raw) {
  let s = String(raw || '').trim();
  if (!s) return '';
  const eq = s.lastIndexOf('=');
  if (eq >= 0) s = s.slice(eq + 1);
  s = s
    .toLowerCase()
    .replace(/^sha256:/, '')
    .replace(/[:\s]/g, '');
  return /^[0-9a-f]{64}$/.test(s) ? s : null;
}

export const JOIN_STEPS_ORDER = [
  'preflight_host_not_in_cluster',
  'preflight_dns',
  'preflight_time_sync',
  'preflight_versions',
  'preflight_joiner_clean',
  'preflight_cluster_healthy',
  'preflight_reachability',
  'preflight_backup',
  'auth_check',
  'node_add',
  'verify_online',
];

export function validateJoinForm({
  host,
  address = '',
  username = 'hacluster',
  password = '',
  pcsdFingerprint = '',
} = {}) {
  const h = String(host || '').trim();
  const a = String(address || '').trim();
  const u = String(username || '').trim() || 'hacluster';
  const p = String(password || '');

  const errors = {
    host: JOIN_HOST_RE.test(h) ? null : 'host_invalid',
    address: !a || isIP(a) ? null : 'address_invalid',
    username: AUTH_USERNAME_RE.test(u) ? null : 'username_invalid',
    password: !p ? 'password_required' : /[\r\n\0]/.test(p) ? 'password_invalid' : null,
    // Optional when the server already holds an approved identity for the
    // host; the server answers pcsd_pin_missing otherwise.
    pcsdFingerprint:
      normalizePcsdFingerprint(pcsdFingerprint) === null ? 'fingerprint_invalid' : null,
  };

  return {
    errors,
    valid:
      !errors.host &&
      !errors.address &&
      !errors.username &&
      !errors.password &&
      !errors.pcsdFingerprint,
  };
}

export function buildAuthBody({
  host,
  address = '',
  username = 'hacluster',
  password = '',
  pcsdFingerprint = '',
  rotatePcsdPin = false,
} = {}) {
  const body = {
    host: String(host || '').trim(),
    username: String(username || '').trim() || 'hacluster',
    password: String(password || ''),
  };
  const a = String(address || '').trim();
  if (a) body.address = a;
  const fp = normalizePcsdFingerprint(pcsdFingerprint);
  if (fp) {
    body.pcsd_fingerprint = fp;
    if (rotatePcsdPin) body.rotate_pcsd_pin = true;
  }
  return body;
}

// Node join request never carries credentials; pcs host auth already stored
// the pcsd token in known-hosts on the server.
export function buildNodeJoinBody({ host, address = '', idempotencyKey = '' } = {}) {
  const body = {
    host: String(host || '').trim(),
  };
  const a = String(address || '').trim();
  if (a) body.address = a;
  const k = String(idempotencyKey || '').trim();
  if (k) body.idempotency_key = k;
  return body;
}

export function generateJoinIdempotencyKey(host) {
  const safeHost = String(host || 'node')
    .trim()
    .replace(/[^A-Za-z0-9._-]/g, '-')
    .slice(0, 32);
  return `join-${safeHost}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
}

export function deriveJoinSteps(job) {
  const resultSteps = job?.result?.steps;
  if (Array.isArray(resultSteps) && resultSteps.length > 0) {
    return resultSteps;
  }
  const stage = String(job?.stage || '').trim();
  if (!stage) {
    return JOIN_STEPS_ORDER.map((id) => ({ id, state: 'pending', detail: '' }));
  }
  if (stage === 'done' || stage === 'move_done' || job?.status === 'done') {
    return JOIN_STEPS_ORDER.map((id) => ({ id, state: 'done', detail: '' }));
  }
  const activeIdx = JOIN_STEPS_ORDER.indexOf(stage);
  return JOIN_STEPS_ORDER.map((id, idx) => {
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
