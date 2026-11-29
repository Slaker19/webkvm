import { describe, it, expect } from 'vitest';
import {
  validateRemoveForm,
  buildNodeRemoveBody,
  generateRemoveIdempotencyKey,
  deriveRemoveSteps,
  REMOVE_STEPS_ORDER,
} from './clusterRemove.js';

describe('clusterRemove helpers', () => {
  it('requires valid node selection and exact confirmation match', () => {
    expect(validateRemoveForm({ node: 'webkvm-node-c', confirm: 'webkvm-node-c' }).valid).toBe(
      true
    );
    expect(validateRemoveForm({ node: 'webkvm-node-c', confirm: '' }).valid).toBe(false);
    expect(validateRemoveForm({ node: 'webkvm-node-c', confirm: 'webkvm-node-b' }).valid).toBe(
      false
    );
    expect(
      validateRemoveForm({ node: 'webkvm-node-c', confirm: ' webkvm-node-c ' }).errors.confirm
    ).toBe('confirm_mismatch');
    expect(validateRemoveForm({ node: '', confirm: '' }).errors.node).toBe('node_required');
  });

  it('builds request body and idempotency key', () => {
    expect(buildNodeRemoveBody({ confirm: 'n3', idempotencyKey: ' rem-1 ' })).toEqual({
      confirm: 'n3',
      idempotency_key: 'rem-1',
    });
    expect(buildNodeRemoveBody({ confirm: 'n3' })).toEqual({ confirm: 'n3' });
    expect(generateRemoveIdempotencyKey('n3')).toMatch(/^remove-n3-/);
  });

  it('derives step progress from job stage and prefers result.steps', () => {
    const running = deriveRemoveSteps({
      status: 'running',
      stage: 'preflight_drbd_redundancy',
      message: 'checking DRBD',
    });
    expect(running.length).toBe(REMOVE_STEPS_ORDER.length);
    expect(running[0]).toEqual({ id: 'preflight_node_online', state: 'done', detail: '' });
    expect(running[2]).toEqual({
      id: 'preflight_drbd_redundancy',
      state: 'running',
      detail: 'checking DRBD',
    });
    expect(running[3]).toEqual({ id: 'preflight_quorum_retained', state: 'pending', detail: '' });

    const finalSteps = [{ id: 'preflight_drbd_redundancy', state: 'failed', detail: '1 replica' }];
    expect(deriveRemoveSteps({ status: 'error', result: { steps: finalSteps } })).toEqual(
      finalSteps
    );
  });
});
