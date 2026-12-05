import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import {activeRun, applySessionEvent, formatApprovalPreview, formatUsageBadge, pendingApproval} from '../dist/sessionEvents.js';
import {buildTranscript, renderTranscript} from '../dist/transcript.js';

test('shared Go/TS protocol fixture replays full run lifecycle consistently', async () => {
  const raw = await readFile(new URL('../../../protocol/fixtures/session_events.json', import.meta.url), 'utf8');
  const fixture = JSON.parse(raw);

  assert.equal(fixture.partials.length, 4);
  assert.equal(fixture.partials[0].phase, 'requesting');
  assert.equal(fixture.partials[1].phase, 'retrying');
  assert.equal(fixture.partials[2].phase, 'streaming');
  assert.equal(fixture.partials[3].phase, 'compacting');
  assert.equal(fixture.snapshot.session.mode, 'workspace-write');

  let snapshot = {...fixture.snapshot, partial: fixture.partials[2]};
  let sawWaitingApproval = false;
  let sawUsageEvent = false;
  for (const event of fixture.events) {
    snapshot = applySessionEvent(snapshot, event);
    if (event.type === 'run.usage') {
      assert.ok(snapshot.runs[0]?.usage?.inputTokens > 0);
      sawUsageEvent = true;
    }
    if (event.type === 'run.waiting') {
      const waiting = pendingApproval(snapshot);
      assert.ok(waiting);
      assert.equal(waiting.id, 'appr_1');
      assert.equal(waiting.tool, 'edit_file');
      assert.equal(waiting.suggestedRule, 'edit_file');
      const preview = formatApprovalPreview(waiting, 80).map(stripAnsi).join('\n');
      assert.match(preview, /修改 main\.go/);
      assert.match(preview, /a \+ b/);
      assert.equal(activeRun(snapshot)?.id, 'run_1');
      sawWaitingApproval = true;
    }
    if (event.type === 'run.resumed') {
      assert.equal(pendingApproval(snapshot), undefined);
      assert.equal(activeRun(snapshot)?.state, 'queued');
    }
  }
  assert.ok(sawWaitingApproval);
  assert.ok(sawUsageEvent);
  assert.equal(snapshot.after, 27);
  assert.equal(activeRun(snapshot), undefined);
  assert.equal(snapshot.runs[0].state, 'completed');
  assert.equal(snapshot.runs[0].usage?.inputTokens, 10000);
  assert.equal(snapshot.runs[0].usage?.cacheReadTokens, 4920);
  assert.equal(formatUsageBadge(snapshot), '18% ctx · 82% cache');
  assert.equal(snapshot.tools.length, 2);
  assert.equal(snapshot.tools[0].state, 'completed');
  assert.equal(snapshot.tools[1].state, 'completed');
  assert.equal(snapshot.tools[1].execution?.sandbox, 'workspace-write');
  assert.equal(snapshot.approvals?.length, 1);
  assert.equal(snapshot.approvals?.[0].approve, true);
  assert.equal(snapshot.approvals?.[0].scope, 'allow_once');
  assert.equal(snapshot.compactions?.length, 1);
  assert.equal(snapshot.compactions?.[0].through, 4);
  assert.equal(snapshot.compactions?.[0].stats?.reason, 'budget');
  assert.equal(snapshot.undone?.length, 1);
  assert.deepEqual(snapshot.undone?.[0].result.restored, ['main.go']);
  assert.equal(snapshot.subagents?.length, 1);
  assert.equal(snapshot.subagents?.[0].phase, 'completed');
  assert.equal(snapshot.subagents?.[0].role, 'explore');
  assert.equal(snapshot.subagents?.[0].usage?.inputTokens, 1200);
  assert.match(snapshot.subagents?.[0].summary ?? '', /middleware\.go/);

  const blocks = buildTranscript(snapshot.messages, snapshot.tools, snapshot.compactions ?? [], snapshot.runs, snapshot.undone ?? []);
  const rendered = renderTranscript(blocks, 100, new Set(['tool:call_1']), undefined).map(row => stripAnsi(row.text)).join('\n');
  assert.match(rendered, /\[图片: screen\.png\]/);
  assert.match(rendered, /列出文件/);
  assert.match(rendered, /修改 main\.go/);
  assert.match(rendered, /上下文已压缩/);
  assert.match(rendered, /Fixed and verified\./);
  assert.match(rendered, /已回滚：恢复 1 个文件（main\.go）/);
});
