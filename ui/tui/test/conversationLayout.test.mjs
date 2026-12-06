import assert from 'node:assert/strict';
import test from 'node:test';
import {containsRow, conversationLayout, menuWindowStart} from '../dist/conversationLayout.js';

const conversation = {
  rows: 24, expandedHeaderRows: 6, wantsWelcome: false, setupRequired: false, connectionRows: 0,
  approvalRows: 0, subagentRows: 0, noticeRows: 0, unsentRows: 0, attachmentRows: 0, menuRows: 0, composerRows: 3,
};

test('the logo has space in a normal conversation, and makes room for commands in short terminals', () => {
  const tall = conversationLayout(conversation);
  assert.equal(tall.expandedHeader, true);
  assert.equal(tall.dividerRow, 6);
  assert.equal(tall.transcript.start, 7);

  const short = conversationLayout({...conversation, rows: 14, menuRows: 5});
  assert.equal(short.expandedHeader, false);
  assert.equal(short.dividerRow, 2);
  assert.equal(short.menu.height, 5);
  assert.equal(short.composer.start, short.menu.start + 5);
  assert.equal(containsRow(short.transcript, short.menu.start), false);
  assert.equal(containsRow(short.menu, short.menu.start), true);
  assert.equal(containsRow(short.menu, short.composer.start), false);
  assert.equal(short.composer.start + short.composer.height + short.footerRows - 1, 14);
});

test('short layouts reserve rows for approvals, input and the selected menu item', () => {
  const short = conversationLayout({...conversation, rows: 9, approvalRows: 7, menuRows: 5, composerRows: 6});
  assert.equal(short.expandedHeader, false);
  assert.equal(short.approvalRows, 2);
  assert.equal(short.composer.height, 3);
  assert.equal(short.menu.height, 1);
  assert.equal(menuWindowStart(4, short.menu.height), 4);
  assert.equal(short.composer.start + short.composer.height + short.footerRows - 1, 9);
});

test('the subagent status line has its own hit target below approvals', () => {
  const layout = conversationLayout({...conversation, approvalRows: 4, subagentRows: 1, menuRows: 2});
  const row = layout.transcript.start + layout.transcript.height + layout.approvalRows;
  assert.equal(containsRow(layout.subagents, row), true);
  assert.equal(containsRow(layout.transcript, row), false);
  assert.equal(containsRow(layout.menu, row), false);
  assert.equal(layout.menu.start, row + 1);
});
