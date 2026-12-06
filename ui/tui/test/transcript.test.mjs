import assert from 'node:assert/strict';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import stringWidth from 'string-width';
import {expandExtensionCommand, matchCommands} from '../dist/commands.js';
import {composerBoxRows, composerCursorPosition, layoutComposer} from '../dist/forms.js';
import {renderMarkdown, renderStreamingMarkdown, stableMarkdownBoundary} from '../dist/markdown.js';
import {anchorAt, blockAtViewportRow, buildTranscript, describeTool, renderLiveReply, renderTranscript, renderTranscriptLine, transcriptTop} from '../dist/transcript.js';

test('slash matching discovers commands without intercepting paths or ordinary prompts', () => {
  assert.deepEqual(matchCommands('/mo').map(item=>item.name), ['/model', '/mode']);
  assert.deepEqual(matchCommands('/com').map(item=>item.name), ['/compact']);
  assert.deepEqual(matchCommands('/un').map(item=>item.name), ['/undo']);
  assert.deepEqual(matchCommands('/po').map(item=>item.name), ['/policy']);
  assert.deepEqual(matchCommands('/at').map(item=>item.name), ['/attach']);
  assert.deepEqual(matchCommands('/fo').map(item=>item.name), ['/fork']);
  assert.deepEqual(matchCommands('/st').map(item=>item.name), ['/steer']);
  assert.deepEqual(matchCommands('/wo').map(item=>item.name), ['/worktree']);
  assert.deepEqual(matchCommands('/ex').map(item=>item.name), ['/extensions']);
  assert.deepEqual(matchCommands('/ag').map(item=>item.name), ['/agents']);
  assert.equal(matchCommands('/').length, 16);
  const extCmds = [{name: '/notes', description: '检索本地笔记', prompt: 'Search notes for: {{args}}'}];
  assert.deepEqual(matchCommands('/no', extCmds).map(item => item.name), ['/notes']);
  assert.equal(expandExtensionCommand('/notes auth flow', extCmds), 'Search notes for: auth flow');
  assert.equal(describeTool({id: 'sub', name: 'run_subagent', args: {role: 'explore', task: 'find auth handler'}}), '委派子 Agent [explore] · find auth handler');
  assert.equal(describeTool({id: 'ext', name: 'ext_local-notes_search_notes', args: {query: 'auth'}}), '扩展 local-notes / search_notes');
  assert.deepEqual(matchCommands('/usr/local/bin'), []);
  assert.deepEqual(matchCommands('查看 /model'), []);
});

test('Markdown uses terminal column widths and removes layout syntax', () => {
  const md = [
    '## 项目结构',
    '',
    '| 路径 | 内容 |',
    '| --- | --- |',
    '| `agent/` | 会话和工具调用 |',
    '',
    '- **执行**现有测试',
    '',
    '~~~sh',
    'go test ./...',
    '~~~',
  ].join('\n');
  const display = renderMarkdown(md,30).map(stripAnsi);
  assert.ok(display.some(row=>row.includes('路径')&&row.includes('│')));
  assert.ok(display.some(row=>row.includes('┼')));
  assert.ok(display.some(row=>row.includes('• 执行')));
  assert.ok(display.some(row=>row.includes('│ go test ./...')));
  assert.ok(display.every(row=>stringWidth(row)<=30));
  assert.ok(!display.join('\n').includes('~~~'));
});

test('streaming renders closed paragraphs and waits for a closing code fence', () => {
  const first = '**准备**好了\n\n';
  const incomplete = first+'~~~sh\ngo test ./...\n\n';
  assert.equal(stableMarkdownBoundary(incomplete),first.length);
  const before = renderStreamingMarkdown(incomplete,60).map(stripAnsi);
  const after = renderStreamingMarkdown(incomplete+'~~~\n正在验证',60).map(stripAnsi);
  assert.deepEqual(before.slice(0,1),after.slice(0,1));
  assert.ok(after.some(row=>row.startsWith('│ go test')));
});

test('a mixed tool group shows a failure summary and opens each result independently', () => {
  const shell = {id:'c',name:'run_command',args:{program:'go',args:['test','./path with spaces']}};
  const blocks = buildTranscript([
    {seq:1,role:'user',text:'检查测试'},
    {seq:2,role:'assistant',text:'',calls:[
      {id:'a',name:'read_file',args:{path:'go.mod'}},
      {id:'b',name:'search',args:{pattern:'Test'}},
      shell,
    ]},
    {seq:3,role:'tool',callId:'a',text:'hidden file'},
    {seq:4,role:'tool',callId:'b',text:'hidden search'},
    {seq:5,role:'tool',callId:'c',text:'exit status 1\nsetup detail\nhidden middle\nstep 1\nstep 2\nFAIL TestFixture',failed:true},
  ],[]);
  assert.equal(describeTool(shell),"go test './path with spaces'");
  assert.equal(blocks.length,2);
  const collapsed = renderTranscript(blocks,74,new Set(),undefined);
  assert.equal(collapsed.filter(row => row.block === 'tool:a').length, 1);
  assert.match(stripAnsi(collapsed.at(-1).text), /1 项失败.*go test/);
  const list = renderTranscript(blocks,74,new Set(['tool:a']),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(list,/读取 go\.mod/);
  assert.match(list,/搜索 Test/);
  assert.doesNotMatch(list,/hidden middle|hidden file|FAIL TestFixture/);
  const open = renderTranscript(blocks,74,new Set(['tool:a','call:c']),'call:c').map(row=>stripAnsi(row.text)).join('\n');
  assert.match(open,/hidden middle[\s\S]*FAIL TestFixture/);
  assert.doesNotMatch(open,/hidden file/);
});

test('chat transcript renders user prompts as cards and agent text without bubbles', () => {
  const blocks = buildTranscript([
    {seq:1,role:'user',text:'你好，帮我看看这个仓库的测试为什么失败。'},
    {seq:2,role:'assistant',text:'**收到**，我先看一下测试输出。'},
  ],[]);
  const width = 60;
  const rows = renderTranscript(blocks,width,new Set(),undefined).map(row=>stripAnsi(row.text));
  const user = rows.findIndex(row=>row.startsWith('▌ '));
  const agent = rows.findIndex(row=>row.includes('收到'));
  assert.ok(user>=0 && agent>user,'user card precedes the agent reply');
  assert.ok(rows.slice(user,user+2).some(row=>stringWidth(row)===width),'card spans the transcript width');
  assert.ok(!rows.some(row=>row.includes('╭')||row.includes('╯')),'no rounded bubbles');
  assert.ok(rows.every(row=>stringWidth(row)<=width));
});

test('reasoning collapses, expands, and compaction inserts a system note', () => {
  const blocks = buildTranscript([
    {seq:1,role:'user',text:'修一下测试'},
    {seq:2,role:'assistant',reasoning:'先检查失败用例，再定位断言。',text:'好的，开始检查。'},
    {seq:3,role:'assistant',reasoning:'第二轮思考内容',text:'完成了'},
  ],[],[{event:9,runId:'r',through:2}]);
  assert.ok(blocks.some(block=>block.kind==='system'));
  const collapsed = renderTranscript(blocks,60,new Set(),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(collapsed,/思考/);
  assert.doesNotMatch(collapsed,/先检查失败用例/);
  assert.match(collapsed,/上下文已压缩/);
  const expanded = renderTranscript(blocks,60,new Set(['reasoning:2']),'reasoning:2').map(row=>stripAnsi(row.text)).join('\n');
  assert.match(expanded,/先检查失败用例/);
});

test('adding live output leaves the chosen history row at the top', () => {
  const history = Array.from({length:20},(_,index)=>({block:'history',line:index,text:String(index)}));
  const anchor = anchorAt(history,5);
  const appended = history.concat(Array.from({length:5},(_,index)=>({block:'live',line:index,text:'new'})));
  assert.equal(transcriptTop(appended,8,anchor),5);
  assert.equal(transcriptTop(appended,8,undefined),17);
});

test('paging moves the viewport by one screen and returns to the tail at the end', () => {
  const rows = Array.from({length:40},(_,index)=>({block:'history',line:index,text:String(index)}));
  const height = 10;
  let anchor;
  const tail = rows.length - height;
  assert.equal(transcriptTop(rows,height,anchor),tail);

  // PgUp: 从尾部翻一页
  anchor = anchorAt(rows,Math.max(0,tail-(height-2)));
  assert.equal(transcriptTop(rows,height,anchor),tail-(height-2));

  // PgUp 到顶部后不会越过 0
  anchor = anchorAt(rows,0);
  assert.equal(transcriptTop(rows,height,anchor),0);

  // 从顶部连续 PgDn，最终应回到尾部并清掉锚点以继续追随新输出
  let position = 0;
  while (position < tail) position = Math.min(tail,position+(height-2));
  assert.equal(position,tail);
  assert.equal(position===tail ? undefined : anchorAt(rows,position),undefined);

  // 视口高度为 0 时（终端过矮）不会崩溃，且锚点行仍被夹在合法范围内
  assert.equal(transcriptTop(rows,0,undefined),rows.length);
  assert.equal(transcriptTop(rows,0,anchorAt(rows,0)),0);
});

test('edit_file shows a compact path and reveals its diff on demand', () => {
  const edit = {
    id: 'e1',
    name: 'edit_file',
    args: {
      path: 'src/app.ts',
      old: 'const a = 1;\nconst b = 2;\nconst c = 3;\nconst d = 4;\nconst e = 5;\nconst f = 6;\nconst g = 7;',
      new: 'const a = 10;\nconst b = 2;\nconst c = 3;\nconst d = 4;\nconst e = 5;\nconst f = 6;\nconst g = 70;',
    },
  };
  const blocks = buildTranscript([
    {seq: 1, role: 'assistant', text: '', calls: [edit]},
    {seq: 2, role: 'tool', callId: 'e1', text: 'Updated src/app.ts'},
  ], []);

  const collapsed = renderTranscript(blocks, 76, new Set(), undefined).map(row => stripAnsi(row.text));
  const joinedCollapsed = collapsed.join('\n');
  assert.match(joinedCollapsed, /修改 src\/app\.ts/);
  assert.equal(collapsed.length, 1);
  assert.doesNotMatch(joinedCollapsed, /const a/);
  assert.ok(collapsed.every(row => stringWidth(row) <= 76));

  const expanded = renderTranscript(blocks, 76, new Set(['tool:e1', 'call:e1']), 'call:e1').map(row => stripAnsi(row.text));
  const joinedExpanded = expanded.join('\n');
  assert.match(joinedExpanded, /\+2\s+-2/);
  assert.match(joinedExpanded, /- const a = 1;/);
  assert.match(joinedExpanded, /\+ const a = 10;/);
  assert.match(joinedExpanded, /- const g = 7;/);
  assert.match(joinedExpanded, /\+ const g = 70;/);
  assert.ok(expanded.some(row => row.startsWith('  ┃ ')));
});

test('group details show native tools, MCP results, and thinking with independent hit targets', () => {
  const blocks = buildTranscript([
    {seq: 1, role: 'user', text: '看一下文件'},
    {seq: 2, role: 'assistant', reasoning: '先查一下接口', text: '我先检查接口。', calls: [
      {id: 'r1', name: 'read_file', args: {path: 'main.go', start: 10, end: 13}},
      {id: 'm1', name: 'mcp_github_get_issue_12ab34cd', args: {number: 42}},
      {id: 's1', name: 'search', args: {pattern: 'NewServer'}},
    ]},
    {seq: 3, role: 'tool', callId: 'r1', text: '10  package main\n11  func main() {}\n12  // done\n13  return'},
    {seq: 4, role: 'tool', callId: 'm1', text: '{"title":"fix tui"}'},
    {seq: 5, role: 'tool', callId: 's1', text: 'server.go:22: func NewServer()'},
  ], []);

  const rows = renderTranscript(blocks, 80, new Set(['tool:r1', 'call:r1', 'call:m1', 'call:s1']), undefined);
  const plain = rows.map(row => stripAnsi(row.text)).join('\n');
  assert.match(plain, /读取 main\.go:10-13/);
  assert.match(plain, /4 行/);
  assert.match(plain, /10  package main/);
  assert.match(plain, /MCP github \/ get_issue/);
  assert.match(plain, /"title": "fix tui"/);
  assert.match(plain, /搜索 NewServer/);
  assert.match(plain, /1 处匹配/);
  assert.match(plain, /server\.go:22: func NewServer\(\)/);
  assert.match(plain, /● 我先检查接口。/);
  assert.doesNotMatch(plain, /先查一下接口/);

  const reasoningRow = rows.findIndex(row => stripAnsi(row.text).includes('思考'));
  const callRow = rows.findIndex(row => stripAnsi(row.text).includes('MCP github'));
  const logRow = rows.findIndex(row => stripAnsi(row.text).includes('"title"'));
  const userRow = rows.findIndex(row => stripAnsi(row.text).startsWith('▌ '));
  const gapRow = rows.findIndex(row => row.text === '');
  assert.equal(blockAtViewportRow(rows, 0, reasoningRow), 'reasoning:2');
  assert.equal(blockAtViewportRow(rows, 0, callRow), 'call:m1');
  assert.equal(blockAtViewportRow(rows, 0, logRow), undefined);
  assert.equal(blockAtViewportRow(rows, 0, userRow), undefined);
  assert.equal(blockAtViewportRow(rows, 0, gapRow), undefined);
});

test('streaming open code fence renders code frame without leaking raw fence markers', () => {
  const streaming = '先看代码：\n\n~~~ts\nconst x = 1;\n';
  const rows = renderStreamingMarkdown(streaming, 50).map(stripAnsi);
  assert.ok(rows.some(row => row.includes('┌─ ts')));
  assert.ok(rows.some(row => row.startsWith('│ const x = 1;')));
  assert.ok(!rows.some(row => row.includes('~~~')));
});

test('multi-line composer layout tracks cursor rows and bounds box height', () => {
  const layout = layoutComposer('第一行\n第二行\n第三行\n第四行\n第五行', 15, 20);
  assert.equal(layout.totalRows, 5);
  assert.equal(layout.rows.length, 4);
  assert.equal(layout.rows.filter(r => r.hasCursor).length, 1);
  assert.equal(composerBoxRows('单行消息', 60), 3);
  assert.equal(composerBoxRows('a\nb\nc\nd\ne', 60), 6);
});

test('terminal caret uses display columns and follows the visible row after wrapping', () => {
  const mixed = layoutComposer('中a🙂文', 3, 20);
  assert.deepEqual(composerCursorPosition(mixed.rows, 20, 3, true), {x: 10, y: 21});

  const wrapped = layoutComposer('甲乙丙丁', 3, 7, 2);
  assert.deepEqual(composerCursorPosition(wrapped.rows, 19, 4, true), {x: 5, y: 21});

  const scrolled = layoutComposer('甲\n乙\n丙', 5, 20, 1);
  assert.deepEqual(composerCursorPosition(scrolled.rows, 20, 3, true), {x: 7, y: 21});
});

test('a single successful command stays on one row at several terminal widths', () => {
  const longCmd = {
    id: 'cmd1',
    name: 'run_command',
    args: {program: 'find', args: ['cobo', '-type', 'f', '-not', '-path', '*/.git/*', '-not', '-path', '*/node_modules/*']},
  };
  const blocks = buildTranscript([
    {seq: 1, role: 'assistant', text: '先查看目录。', calls: [longCmd]},
    {seq: 2, role: 'tool', callId: 'cmd1', text: 'a\nb\nc\nd'},
  ], [{
    id: 'cmd1',
    name: 'run_command',
    runId: 'r1',
    state: 'completed',
    preview: [{stream: 'stdout', text: 'README.md\nMakefile\nsrc/index.tsx\nsrc/transcript.ts\n'}],
    execution: {exitCode: 0, durationMs: 24, outcome: 'exited', truncated: false},
  }]);
  for (const width of [12, 24, 72]) {
    const rows = renderTranscript(blocks, width, new Set(), undefined).filter(row => row.block === 'tool:cmd1');
    assert.equal(rows.length, 1);
    assert.match(stripAnsi(rows[0].text), /▸ ✓/);
    assert.ok(stringWidth(rows[0].text) <= width);
  }
});

test('a collapsed successful group previews the most recent command along with its count', () => {
  const calls = ['first', 'latest'].map(id => ({id, name: 'run_command', args: {program: 'echo', args: [id]}}));
  const blocks = buildTranscript([
    {seq: 1, role: 'assistant', text: '', calls},
    {seq: 2, role: 'tool', callId: 'first', text: 'ok'},
    {seq: 3, role: 'tool', callId: 'latest', text: 'ok'},
  ], []);
  const [row, ...extra] = renderTranscript(blocks, 60, new Set(), undefined);
  assert.equal(extra.length, 0);
  assert.match(stripAnsi(row.text), /2 项已完成.*echo latest/);
  assert.doesNotMatch(stripAnsi(row.text), /echo first/);
});

test('a live thinking block only uses one status row and gives way to prose', () => {
  const thinking = '这里是推理正文。\n'.repeat(40);
  const live = renderLiveReply('r', '', thinking, 30).filter(row => row.text.trim());
  assert.equal(live.length, 1);
  assert.match(stripAnsi(live[0].text), /思考中/);
  assert.notEqual(renderTranscriptLine(live[0], 1), renderTranscriptLine(live[0], 0));
  const answer = renderLiveReply('r', '这是回答。', thinking, 30).map(row => stripAnsi(row.text)).join('\n');
  assert.match(answer, /这是回答/);
  assert.doesNotMatch(answer, /思考中|推理正文/);
});

test('animation changes running tool badges and leaves historical text intact', () => {
  const call = {id: 'read', name: 'read_file', args: {path: 'file.txt'}};
  const blocks = buildTranscript([
    {seq: 1, role: 'assistant', text: 'A historical reply with the literal character ⠋.'},
    {seq: 2, role: 'assistant', text: '', calls: [call]},
  ], [{id: call.id, runId: 'run', name: call.name, state: 'running'}]);
  const rows = renderTranscript(blocks, 80, new Set(['tool:read']), undefined);
  for (const id of ['tool:read', 'call:read']) {
    const row = rows.find(line => line.block === id);
    assert.notEqual(renderTranscriptLine(row, 1), renderTranscriptLine(row, 0));
    assert.match(stripAnsi(renderTranscriptLine(row, 1)), /⠙ 执行中/);
  }
  const reply = rows.find(row => row.block === 'message:1');
  assert.equal(renderTranscriptLine(reply, 1), reply.text);
  assert.match(stripAnsi(reply.text), /⠋/);
});
