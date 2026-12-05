import assert from 'node:assert/strict';
import test from 'node:test';
import {contextLabel, shortenPath} from '../dist/welcomeInfo.js';

test('context labels use compact units', () => {
  assert.equal(contextLabel(65536), '64K');
  assert.equal(contextLabel(1048576), '1M');
  assert.equal(contextLabel(200000), '200000');
  assert.equal(contextLabel(0), '');
  assert.equal(contextLabel(Number.NaN), '');
});

test('workspace paths collapse the home directory', () => {
  assert.equal(shortenPath('/Users/me/projects/cobo', '/Users/me'), '~/projects/cobo');
  assert.equal(shortenPath('/Users/me', '/Users/me'), '~');
  assert.equal(shortenPath('/Users/meow/cobo', '/Users/me'), '/Users/meow/cobo');
  assert.equal(shortenPath('/tmp/cobo', '/Users/me'), '/tmp/cobo');
});
