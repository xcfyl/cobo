import assert from 'node:assert/strict';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import stringWidth from 'string-width';
import {computeEditDiff, formatDiffRows, styleDiffLine} from '../dist/diff.js';

test('computeEditDiff tracks added/removed lines and splits distant hunks', () => {
  const oldText = ['line1', 'line2', 'line3', 'line4', 'line5', 'line6', 'line7', 'line8', 'line9', 'line10'].join('\n');
  const newText = ['line1', 'LINE2', 'line3', 'line4', 'line5', 'line6', 'line7', 'line8', 'LINE9', 'line10', 'line11'].join('\n');
  const diff = computeEditDiff(oldText, newText, false);
  assert.equal(diff.added, 3);
  assert.equal(diff.removed, 2);
  assert.equal(diff.hunks.length, 2);

  const full = formatDiffRows(diff, 40);
  const plain = full.rows.map(stripAnsi);
  assert.ok(plain.some(row => row.includes('···')));
  assert.ok(plain.some(row => row.includes('- line2')));
  assert.ok(plain.some(row => row.includes('+ LINE2')));
  assert.ok(plain.every(row => stringWidth(row) <= 40));

  const preview = formatDiffRows(diff, 40, 4);
  assert.ok(preview.omitted > 0);
  assert.ok(preview.rows.length <= 4);
});

test('computeEditDiff handles file creation mode', () => {
  const diff = computeEditDiff('', 'export const x = 1;\nexport const y = 2;\n', true);
  assert.equal(diff.added, 2);
  assert.equal(diff.removed, 0);
  assert.equal(diff.hunks.length, 1);
  const {rows} = formatDiffRows(diff, 50);
  assert.equal(rows.length, 2);
  assert.match(stripAnsi(rows[0]), /^1 \+ export const x = 1;/);
});

test('styleDiffLine preserves content for all diff headers and changes', () => {
  const lines = ['diff --git a/foo b/foo', '--- a/foo', '+++ b/foo', '@@ -1,2 +1,2 @@', '-old', '+new', ' ctx'];
  for (const line of lines) {
    assert.equal(stripAnsi(styleDiffLine(line)), line);
  }
});
