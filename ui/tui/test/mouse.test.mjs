import assert from 'node:assert/strict';
import test from 'node:test';
import {isClickWithinTolerance, isMouseInput, parseMouseEvent} from '../dist/mouse.js';

test('parseMouseEvent parses SGR clicks, modifiers, and scroll wheel events', () => {
  assert.deepEqual(parseMouseEvent('\x1b[<0;15;12M'), {
    kind: 'press', button: 'left', col: 15, row: 12, shift: false, meta: false, ctrl: false,
  });
  assert.deepEqual(parseMouseEvent('\x1b[<0;15;12m'), {
    kind: 'release', button: 'left', col: 15, row: 12, shift: false, meta: false, ctrl: false,
  });
  assert.deepEqual(parseMouseEvent('\x1b[<64;30;8M'), {
    kind: 'wheel', button: 'wheelUp', col: 30, row: 8, shift: false, meta: false, ctrl: false,
  });
  assert.deepEqual(parseMouseEvent('\x1b[<65;30;8M'), {
    kind: 'wheel', button: 'wheelDown', col: 30, row: 8, shift: false, meta: false, ctrl: false,
  });
  assert.deepEqual(parseMouseEvent('\x1b[<20;5;5M'), {
    kind: 'press', button: 'left', col: 5, row: 5, shift: true, meta: false, ctrl: true,
  });
  // Motion events are ignored so dragging does not mis-fire clicks.
  assert.equal(parseMouseEvent('\x1b[<32;10;10M'), undefined);
});

test('isMouseInput filters raw and Ink-stripped SGR mouse packets without affecting normal text', () => {
  assert.equal(isMouseInput('\x1b[<0;12;8M'), true);
  assert.equal(isMouseInput('[<0;12;8M'), true);
  assert.equal(isMouseInput('[<64;12;8m'), true);
  assert.equal(isMouseInput('[hello]'), false);
  assert.equal(isMouseInput('a'), false);
});

test('isClickWithinTolerance distinguishes clicks from drags', () => {
  assert.equal(isClickWithinTolerance({col: 10, row: 5}, {col: 10, row: 5}), true);
  assert.equal(isClickWithinTolerance({col: 10, row: 5}, {col: 11, row: 5}), true);
  assert.equal(isClickWithinTolerance({col: 10, row: 5}, {col: 15, row: 5}), false);
  assert.equal(isClickWithinTolerance(undefined, {col: 10, row: 5}), false);
});
