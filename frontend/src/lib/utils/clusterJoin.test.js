import { describe, it, expect } from 'vitest';
import {
  validateJoinForm,
  buildAuthBody,
  buildNodeJoinBody,
  deriveJoinSteps,
  JOIN_STEPS_ORDER,
} from './clusterJoin.js';

describe('clusterJoin validation', () => {
  it('validates host, optional IP address, username and password', () => {
    expect(
      validateJoinForm({
        host: 'webkvm-node-c',
        address: '10.0.0.13',
        username: 'hacluster',
        password: 'secret',
      }).valid
    ).toBe(true);

    expect(
      validateJoinForm({
        host: 'node3',
        address: '',
        username: '',
        password: 'secret',
      }).valid
    ).toBe(true);

    const bad = validateJoinForm({
      host: '-bad',
      address: 'not-an-ip',
      username: '1bad',
      password: '',
    });
    expect(bad.valid).toBe(false);
    expect(bad.errors).toEqual({
      host: 'host_invalid',
      address: 'address_invalid',
      username: 'username_invalid',
      password: 'password_required',
    });

    expect(validateJoinForm({ host: 'node3', password: 'line\nbreak' }).errors.password).toBe(
      'password_invalid'
    );
  });

  it('sends password only in buildAuthBody, never in buildNodeJoinBody', () => {
    const auth = buildAuthBody({
      host: ' node3 ',
      address: ' 10.0.0.3 ',
      username: '',
      password: 'MySecretPassword',
    });
    expect(auth).toEqual({
      host: 'node3',
      address: '10.0.0.3',
      username: 'hacluster',
      password: 'MySecretPassword',
    });

    const join = buildNodeJoinBody({
      host: ' node3 ',
      address: ' 10.0.0.3 ',
      idempotencyKey: 'k-1',
    });
    expect(join).toEqual({
      host: 'node3',
      address: '10.0.0.3',
      idempotency_key: 'k-1',
    });
    expect(JSON.stringify(join)).not.toContain('MySecretPassword');
    expect(join).not.toHaveProperty('password');
    expect(join).not.toHaveProperty('username');
  });

  it('derives step progress from job stage and prefers result.steps when present', () => {
    const running = deriveJoinSteps({
      status: 'running',
      stage: 'preflight_dns',
      message: 'checking DNS',
    });
    expect(running.length).toBe(JOIN_STEPS_ORDER.length);
    expect(running[0]).toEqual({ id: 'preflight_host_not_in_cluster', state: 'done', detail: '' });
    expect(running[1]).toEqual({ id: 'preflight_dns', state: 'running', detail: 'checking DNS' });
    expect(running[2]).toEqual({ id: 'preflight_time_sync', state: 'pending', detail: '' });

    const finalSteps = [{ id: 'preflight_dns', state: 'failed', detail: 'nxdomain' }];
    expect(deriveJoinSteps({ status: 'error', result: { steps: finalSteps } })).toEqual(finalSteps);
  });
});
