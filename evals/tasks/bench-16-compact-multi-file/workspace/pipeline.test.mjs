import assert from 'node:assert/strict';
import test from 'node:test';
import {computeTotal} from './pipeline.mjs';

test('rounds totals to 2 decimals half-up', () => {
  assert.equal(computeTotal([1.005]), 1.01);
  assert.equal(computeTotal([0.1, 0.2]), 0.3);
  assert.equal(computeTotal([10.234, 0.004]), 10.24);
});
