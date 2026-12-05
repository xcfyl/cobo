import assert from 'node:assert/strict';
import test from 'node:test';
import {parseCsvLine} from './csv.mjs';

test('parses commas and escaped quotes inside quoted CSV fields', () => {
  assert.deepEqual(parseCsvLine('a,"b,c","say ""hi""",d'), ['a', 'b,c', 'say "hi"', 'd']);
  assert.deepEqual(parseCsvLine('1,2,3'), ['1', '2', '3']);
});
