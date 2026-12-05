import assert from 'node:assert/strict';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import stringWidth from 'string-width';
import {matchCommands} from '../dist/commands.js';
import {renderMarkdown, renderStreamingMarkdown, stableMarkdownBoundary} from '../dist/markdown.js';
import {anchorAt, buildTranscript, describeTool, renderTranscript, transcriptTop} from '../dist/transcript.js';

test('slash matching discovers commands without intercepting paths or ordinary prompts', () => {
  assert.deepEqual(matchCommands('/mo').map(item=>item.name), ['/model']);
  assert.equal(matchCommands('/').length, 6);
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

test('tool output joins the call, folds reads, and exposes failure and long output', () => {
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
  assert.equal(blocks.length,3);
  const collapsed = renderTranscript(blocks,74,new Set(),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(collapsed,/读取 1 次 · 搜索 1 次/);
  assert.match(collapsed,/失败.*go test/);
  assert.match(collapsed,/FAIL TestFixture/);
  assert.doesNotMatch(collapsed,/hidden middle|hidden file/);
  const opened = renderTranscript(blocks,74,new Set(['tool:a','tool:c']),'tool:c').map(row=>stripAnsi(row.text)).join('\n');
  assert.match(opened,/hidden middle/);
  assert.match(opened,/hidden file/);
});

test('adding live output leaves the chosen history row at the top', () => {
  const history = Array.from({length:20},(_,index)=>({block:'history',line:index,text:String(index)}));
  const anchor = anchorAt(history,5);
  const appended = history.concat(Array.from({length:5},(_,index)=>({block:'live',line:index,text:'new'})));
  assert.equal(transcriptTop(appended,8,anchor),5);
  assert.equal(transcriptTop(appended,8,undefined),17);
});
