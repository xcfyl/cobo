import assert from 'node:assert/strict';
import test from 'node:test';
import {batchRun} from './batch.mjs';

test('preserves input order and error messages', async () => {
  const delay = (ms, val) => () => new Promise(r => setTimeout(() => r(val), ms));
  const fail = () => Promise.reject(new Error('boom'));
  const got = await batchRun([delay(30, 'slow'), fail, delay(5, 'fast')]);
  assert.deepEqual(got, [
    {ok: true, value: 'slow'},
    {ok: false, error: 'boom'},
    {ok: true, value: 'fast'},
  ]);
});
