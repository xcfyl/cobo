import assert from 'node:assert/strict';
import test from 'node:test';
import * as api from './index.mjs';

test('exports loadAccount with retryLimit option', () => {
  assert.equal(typeof api.loadAccount, 'function');
  assert.equal(api.fetchUser, undefined);
  assert.deepEqual(api.loadAccount('u1', {retryLimit: 5}), {id: 'u1', retries: 5});
  assert.deepEqual(api.getProfile('u2', 3), {id: 'u2', retries: 3});
});
