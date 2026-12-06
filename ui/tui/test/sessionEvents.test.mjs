import assert from 'node:assert/strict';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import {applyOpenLog, applySessionEvent, formatApprovalPreview, formatUndoSummary, formatUsageBadge, hydrateOpenLog, isSubagentRunning, modeLabel, nextMode} from '../dist/sessionEvents.js';
import {readSubagentHistory} from '../dist/useSubagentHistory.js';
import {matchCommands} from '../dist/commands.js';
import {anchorAt, buildTranscript, commandOutputLines, renderTranscript, transcriptTop} from '../dist/transcript.js';

const command = {id:'call',name:'run_command',args:{program:'go',args:['test','./...']}};
const tool = {id:'call',name:'run_command',runId:'run',state:'running'};
const stdout = text => ({stream:'stdout',text});
const stderr = text => ({stream:'stderr',text});
const output = (id,chunks,truncated=false)=>({id,runId:'run',type:'tool.output',data:{callId:'call',chunks,truncated}});
const initial = {session:{id:'s'},messages:[],runs:[],tools:[],after:0,partial:{revision:1,runId:'run',text:'正在测试'}};

test('session events update the tool that owns the output and ignore duplicate cursors',()=>{
  let snapshot=applySessionEvent(initial,{id:1,runId:'run',type:'message.added',data:{seq:1,role:'assistant',text:'',calls:[command]}});
  assert.equal(snapshot.partial.text,undefined);
  snapshot=applySessionEvent(snapshot,{id:2,runId:'run',type:'tool.started',data:tool});
  const event=output(3,[stdout('a'.repeat(4096)),stderr('失败\n')],true);
  snapshot=applySessionEvent(snapshot,event);
  assert.equal(snapshot.tools[0].preview.at(-1).text,'失败\n');
  assert.equal(snapshot.tools[0].outputTruncated,true);
  assert.equal(snapshot.tools[0].preview.map(batch=>Buffer.byteLength(batch.text)).reduce((a,b)=>a+b),4096);
  assert.strictEqual(applySessionEvent(snapshot,event),snapshot);
  const finished={...snapshot.tools[0],state:'failed',execution:{exitCode:7,durationMs:412,outcome:'exited',truncated:true}};
  snapshot=applySessionEvent(snapshot,{id:4,type:'tool.finished',data:finished});
  const blocks=buildTranscript(snapshot.messages,snapshot.tools);
  const summary=renderTranscript(blocks,120,new Set(),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(summary,/退出码 7/);
  assert.doesNotMatch(summary,/stderr/);
  const view=renderTranscript(blocks,120,new Set(['tool:call','call:call']),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(view,/退出码 7/);
  assert.match(view,/412ms/);
  assert.match(view,/输出已截断/);
  assert.match(view,/stderr 失败/);
});

test('opening an active log merges output arriving during fetch with no duplicates',()=>{
  const request=Symbol();
  let view={state:'loading',request,pending:[]};
  view=applyOpenLog(view,3,output(3,[stdout('first\n')]).data);
  view=applyOpenLog(view,4,output(4,[stderr('second\n')]).data);
  const old={after:3,chunks:[stdout('first\n')],truncated:false};
  view=hydrateOpenLog(view,request,old);
  view=applyOpenLog(view,4,output(4,[stderr('second\n')]).data);
  assert.deepEqual(view,{state:'ready',log:{after:4,chunks:[stdout('first\n'),stderr('second\n')],truncated:false}});
});

test('the first compaction updates a session whose snapshot has no compaction history', () => {
  const first = {id: 1, runId: 'run', type: 'context.compacted', data: {through: 10}};
  const second = {id: 2, runId: 'run', type: 'context.compacted', data: {through: 20}};
  const expected = [{event: 1, runId: 'run', through: 10}, {event: 2, runId: 'run', through: 20}];
  for (const before of [initial, {...initial, compactions: null}, {...initial, compactions: []}]) {
    const live = applySessionEvent(before, first);
    assert.deepEqual(live.compactions, expected.slice(0, 1));
    assert.strictEqual(applySessionEvent(live, first), live);
    assert.deepEqual(applySessionEvent(live, second).compactions, expected);
  }
});

test('stream chunk splits preserve command lines and channel labels',()=>{
  assert.deepEqual(commandOutputLines([stdout('st'),stderr('warning\n'),stdout('art\nend')]),[
    stdout('start'),stderr('warning'),stdout('end'),
  ]);
});

test('twenty calls share one stable group through streaming, failures and reconnect', () => {
  let snapshot = {...initial, runs: [{id: 'run', state: 'running'}]};
  let eventId = 0;
  let seq = 0;
  const apply = (type, data) => {
    snapshot = applySessionEvent(snapshot, {id: ++eventId, runId: 'run', type, data});
  };
  const message = (role, fields) => apply('message.added', {seq: ++seq, role, text: '', ...fields});
  const calls = Array.from({length: 20}, (_, i) => ({
    id: 'fixture-' + (i + 1), name: 'run_command', args: {program: 'echo', args: ['step-' + (i + 1)]},
  }));
  const grouped = 'tool:fixture-1';
  const view = (expanded, logs, source = snapshot) => renderTranscript(
    buildTranscript(source.messages, source.tools, source.compactions, source.runs),
    90, new Set(expanded), undefined, logs,
  );
  message('user', {text: '验证命令分组'});
  message('assistant', {text: '先检查当前状态。', calls: calls.slice(0, 10)});
  const opening = view([grouped]);
  const headerIndex = opening.findIndex(row => row.block === grouped);
  const headerAnchor = anchorAt(opening, headerIndex);
  assert.ok(opening.some(row => row.block === 'call:fixture-10'));

  for (const [index, call] of calls.entries()) {
    if (index === 10) message('assistant', {reasoning: '继续检查剩下的命令。', calls: calls.slice(10)});
    const running = {id: call.id, name: call.name, runId: 'run', state: 'running'};
    apply('tool.started', running);
    const summary = view([]).filter(row => row.block === grouped);
    assert.equal(summary.length, 1);
    assert.match(stripAnsi(summary[0].text), new RegExp('执行中.*step-' + (index + 1) + '\\b'));
    if (index > 3) assert.match(stripAnsi(summary[0].text), /1 项失败/);
    const failed = index === 3;
    const chunk = failed ? stderr('fixture assertion failed\n') : stdout('ok\n');
    apply('tool.output', {callId: call.id, chunks: [chunk], truncated: false});
    message('tool', {callId: call.id, text: chunk.text, failed});
    apply('tool.finished', {
      ...running, state: failed ? 'failed' : 'completed', preview: [chunk],
      execution: {exitCode: failed ? 7 : 0, durationMs: 20, outcome: 'exited', truncated: false},
    });
  }

  message('assistant', {text: '进入验证阶段。', calls: [{...calls[0], id: 'verification'}]});
  apply('tool.started', {id: 'verification', name: 'run_command', runId: 'run', state: 'running'});
  const reopened = view([grouped]);
  assert.equal(reopened.filter(row => row.parent === grouped && row.block.startsWith('call:')).length, 20);
  assert.equal(transcriptTop(reopened, 5, headerAnchor), headerIndex);
  const summary = stripAnsi(reopened.find(row => row.block === grouped).text);
  assert.match(summary, /1 项失败.*step-20/);
  assert.doesNotMatch(summary, /退出码 7|step-4\b/);
  assert.ok(reopened.some(row => row.block === 'tool:verification'));
  const childAnchor = anchorAt(reopened, reopened.findIndex(row => row.block === 'call:fixture-4'));
  assert.equal(transcriptTop(view([]), 1, childAnchor), headerIndex);

  const log = {state: 'ready', log: {after: eventId, truncated: false, chunks: [stderr('fixture assertion failed\n')]}};
  const expanded = [grouped, 'call:fixture-4'];
  const logs = new Map([['fixture-4', log]]);
  const live = view(expanded, logs);
  assert.deepEqual(view(expanded, logs, JSON.parse(JSON.stringify(snapshot))), live);
  assert.match(stripAnsi(live.find(row => row.block === 'call:fixture-4' && row.line === 0).text), /step-4.*退出码 7/);
  assert.match(stripAnsi(live.find(row => row.block === 'call:fixture-4' && row.line === 1).text), /stderr fixture assertion failed/);
});

test('interrupted groups distinguish uncertain execution from calls that never started', () => {
  const messages = [
    {seq: 1, role: 'user', text: '检查'},
    {seq: 2, role: 'assistant', text: '', calls: [command, {...command, id: 'next'}]},
  ];
  const blocks = buildTranscript(messages, [{...tool, state: 'unknown'}], [], [{id: 'run', state: 'interrupted'}]);
  const rows = renderTranscript(blocks, 80, new Set(), undefined);
  assert.match(stripAnsi(rows.at(-1).text), /1 项结果未知 · 1 项未执行/);
});

test('approval, pending and denied tool events update snapshot and transcript states', () => {
  let snapshot = {...initial, runs: [{id: 'run', state: 'running'}]};
  snapshot = applySessionEvent(snapshot, {id: 1, runId: 'run', type: 'message.added', data: {
    seq: 1, role: 'assistant', text: '', calls: [
      {id: 'c1', name: 'edit_file', args: {path: '.git/config', old: 'a', new: 'b'}},
      {id: 'c2', name: 'list_files', args: {}},
    ],
  }});
  snapshot = applySessionEvent(snapshot, {id: 2, runId: 'run', type: 'tool.pending', data: {id: 'c1', name: 'edit_file', runId: 'run', state: 'pending'}});
  snapshot = applySessionEvent(snapshot, {id: 3, runId: 'run', type: 'tool.pending', data: {id: 'c2', name: 'list_files', runId: 'run', state: 'pending'}});
  snapshot = applySessionEvent(snapshot, {id: 4, runId: 'run', type: 'tool.finished', data: {id: 'c1', name: 'edit_file', runId: 'run', state: 'denied'}});
  snapshot = applySessionEvent(snapshot, {id: 5, runId: 'run', type: 'approval.requested', data: {id: 'a1', runId: 'run', callId: 'c2', tool: 'list_files', reason: 'confirm'}});
  snapshot = applySessionEvent(snapshot, {id: 6, runId: 'run', type: 'run.waiting', data: {id: 'run', state: 'waiting'}});
  assert.equal(snapshot.runs[0].state, 'waiting');
  assert.equal(snapshot.approvals?.length, 1);
  assert.equal(snapshot.partial.text, undefined);
  snapshot = applySessionEvent(snapshot, {id: 7, runId: 'run', type: 'approval.resolved', data: {id: 'a1', runId: 'run', callId: 'c2', tool: 'list_files', reason: 'confirm', approve: true}});
  snapshot = applySessionEvent(snapshot, {id: 8, runId: 'run', type: 'run.resumed', data: {id: 'run', state: 'queued'}});
  assert.equal(snapshot.runs[0].state, 'queued');
  assert.equal(snapshot.approvals?.[0].approve, true);
  const blocks = buildTranscript(snapshot.messages, snapshot.tools, snapshot.compactions ?? [], snapshot.runs);
  const rows = renderTranscript(blocks, 100, new Set(['tool:c1']), undefined).map(row => stripAnsi(row.text)).join('\n');
  assert.match(rows, /已拒绝/);
  assert.match(rows, /列出文件/);
});

test('run.usage events, usage badge formatting, and /compact command matching', () => {
  assert.ok(matchCommands('/comp').some(item => item.name === '/compact'));
  let snapshot = {
    ...initial,
    messages: [{seq: 1, role: 'user', text: 'hi'}, {seq: 2, role: 'assistant', text: 'ok'}],
    runs: [{id: 'run', state: 'running', provider: 'p', model: 'm', created: ''}],
  };
  snapshot = applySessionEvent(snapshot, {
    id: 1, runId: 'run', type: 'run.usage',
    data: {inputTokens: 8000, outputTokens: 200, cacheReadTokens: 6560, lastInputTokens: 6000, lastCacheReadTokens: 4920, contextWindow: 32768},
  });
  assert.equal(formatUsageBadge(snapshot), '18% ctx · 82% cache');
  // Manual compaction at seq 2 marks context as compacted until a newer reply arrives.
  snapshot = applySessionEvent(snapshot, {
    id: 2, runId: 'run', type: 'context.compacted',
    data: {through: 2, reason: 'manual', estimate: 6000, budget: 28000},
  });
  assert.equal(formatUsageBadge(snapshot), '已压缩 · 82% cache');
  const blocks = buildTranscript(snapshot.messages, snapshot.tools, snapshot.compactions, snapshot.runs);
  const rendered = renderTranscript(blocks, 100, new Set(), undefined).map(row => stripAnsi(row.text)).join('\n');
  assert.match(rendered, /上下文已压缩（手动）/);
});

test('approval preview, mode cycling, sandbox denial label, and undo event updates', () => {
  assert.equal(nextMode('workspace-write'), 'read-only');
  assert.equal(nextMode('read-only'), 'full-access');
  assert.equal(nextMode('full-access'), 'workspace-write');
  assert.equal(modeLabel('read-only'), 'Plan 只读');

  const cmdPreview = formatApprovalPreview({
    id: 'a1', runId: 'r1', callId: 'c1', tool: 'run_command', reason: 'policy',
    args: {program: 'git', args: ['status', '--short']},
  }, 80).map(stripAnsi).join('\n');
  assert.match(cmdPreview, /\$ git status --short/);

  let snapshot = {
    ...initial,
    undo: [{id: 1, runId: 'r1', turn: 1, seq: 2, created: ''}, {id: 2, runId: 'r1', turn: 2, seq: 4, created: ''}],
  };
  snapshot = applySessionEvent(snapshot, {
    id: 10, runId: 'r1', type: 'workspace.undone',
    data: {checkpointId: 2, runId: 'r1', scope: 'turn', restored: ['a.txt'], removed: ['b.txt']},
  });
  assert.equal(snapshot.undo?.length, 1);
  assert.equal(snapshot.undo?.[0].id, 1);
  assert.match(formatUndoSummary(snapshot.undone[0].result), /恢复 1 个文件，移除 1 个文件/);
});

test('subagent.updated events track live subagent progress and completion', () => {
  let snapshot = {...initial};
  snapshot = applySessionEvent(snapshot, {
    id: 1, runId: 'run', type: 'subagent.updated',
    data: {id: 'sub_1', callId: 'c1', runId: 'run', role: 'explore', model: 'mini', phase: 'started', detail: 'Find auth routes'},
  });
  assert.equal(snapshot.subagents?.find(isSubagentRunning)?.id, 'sub_1');
  snapshot = applySessionEvent(snapshot, {
    id: 2, runId: 'run', type: 'subagent.updated',
    data: {id: 'sub_1', callId: 'c1', runId: 'run', role: 'explore', model: 'mini', phase: 'running', turn: 2, detail: 'Turn 2'},
  });
  assert.equal(snapshot.subagents?.find(isSubagentRunning)?.turn, 2);
  snapshot = applySessionEvent(snapshot, {
    id: 3, runId: 'run', type: 'subagent.updated',
    data: {id: 'sub_1', callId: 'c1', runId: 'run', role: 'explore', model: 'mini', phase: 'completed', turn: 2, summary: 'Found 3 routes'},
  });
  assert.equal(snapshot.subagents?.find(isSubagentRunning), undefined);
  assert.equal(snapshot.subagents?.length, 1);
  assert.equal(snapshot.subagents?.[0].summary, 'Found 3 routes');
});

test('child history shows committed tool results and clears stale running badges', () => {
  const call = {id: 'read', name: 'read_file', args: {path:'example.txt'}};
  const events = [
    {id:1, type:'message.added', data:{seq:1, role:'assistant', text:'Looking at the file', calls:[call]}},
    {id:2, type:'tool.started', data:{id:call.id, name:call.name, runId:'child', state:'running'}},
  ];
  assert.equal(readSubagentHistory(events, 'running').tools[0].state, 'running');
  assert.equal(readSubagentHistory(events, 'interrupted').tools[0].state, 'unknown');
  assert.equal(readSubagentHistory(events, 'cancelled').tools[0].state, 'cancelled');
  const {messages, tools} = readSubagentHistory([
    ...events, {id:3, type:'message.added', data:{seq:2, role:'tool', callId:call.id, text:'contents'}},
  ], 'completed');
  const tool = buildTranscript(messages, tools).find(block => block.kind === 'tool').entries[0];
  assert.equal(tool.state, 'completed');
  assert.equal(tool.result, 'contents');
});

test('child command output and status survive reopening an expanded call', () => {
  const events = [
    {id:1, type:'message.added', data:{seq:1, role:'assistant', text:'', calls:[command]}},
    {id:2, type:'tool.started', data:{id:'call', name:'run_command', state:'running'}},
    {id:3, type:'tool.output', data:{callId:'call', chunks:[{stream:'stdout', text:'inside child\n'}], truncated:false}},
  ];
  const render = (history, phase) => {
    const {messages, tools, logs} = readSubagentHistory(history, phase);
    return renderTranscript(buildTranscript(messages, tools), 120, new Set(['tool:call','call:call']),
      undefined, logs).map(row => stripAnsi(row.text)).join('\n');
  };
  assert.match(render(events, 'running'), /inside child/);
  const finished = [
    ...events,
    {id:4, type:'message.added', data:{seq:2, role:'tool', callId:'call', text:'failed', failed:true}},
    {id:5, type:'tool.finished', data:{id:'call', name:'run_command', state:'failed',
      execution:{outcome:'exited', exitCode:7, durationMs:250}}},
  ];
  const replay = render(finished, 'completed');
  assert.match(replay, /inside child/);
  assert.match(replay, /退出码 7/);
});
