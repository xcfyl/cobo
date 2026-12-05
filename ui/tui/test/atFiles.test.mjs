import assert from 'node:assert/strict';
import test from 'node:test';
import {activeAtQuery, applyAtCompletion, extractImageAttachments, fuzzyMatchFiles} from '../dist/atFiles.js';

test('activeAtQuery detects @file tokens without matching email addresses', () => {
  assert.deepEqual(activeAtQuery('check @src/in', 13), {start: 6, end: 13, query: 'src/in'});
  assert.deepEqual(activeAtQuery('@', 1), {start: 0, end: 1, query: ''});
  assert.equal(activeAtQuery('email test@example.com', 22), undefined);
  assert.equal(activeAtQuery('plain prompt', 12), undefined);
});

test('applyAtCompletion replaces active @query and inserts trailing space', () => {
  const match = activeAtQuery('inspect @idx please', 12);
  assert.ok(match);
  assert.deepEqual(
    applyAtCompletion({text: 'inspect @idx please', position: 12}, match, 'ui/tui/src/index.tsx'),
    {text: 'inspect @ui/tui/src/index.tsx please', position: 29},
  );
  const atEnd = activeAtQuery('open @main', 10);
  assert.ok(atEnd);
  assert.deepEqual(
    applyAtCompletion({text: 'open @main', position: 10}, atEnd, 'cmd/cobod/main.go'),
    {text: 'open @cmd/cobod/main.go ', position: 24},
  );
});

test('fuzzyMatchFiles ranks exact/prefix basename matches first and extracts image paths', () => {
  const files = ['README.md', 'internal/app/run/run.go', 'ui/tui/src/index.tsx', 'docs/screen.png'];
  assert.equal(fuzzyMatchFiles(files, 'run.go')[0], 'internal/app/run/run.go');
  assert.equal(fuzzyMatchFiles(files, 'itsx')[0], 'ui/tui/src/index.tsx');
  assert.deepEqual(
    extractImageAttachments('check @docs/screen.png, @main.go and @shot.JPG!'),
    ['docs/screen.png', 'shot.JPG'],
  );
});
