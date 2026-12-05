import chalk from 'chalk';
import {clean, type Call, type Execution, type Message, type OutputChunk, type ToolRecord} from './api.js';
import {renderMarkdown, renderStreamingMarkdown, wrapText} from './markdown.js';
import type {OpenLog} from './sessionEvents.js';

type ToolState = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled' | 'unknown';

export type ToolCall = {
  call: Call;
  state: ToolState;
  result: string | undefined;
  record?: ToolRecord;
};

export type ToolBlock = {kind: 'tool'; id: string; calls: ToolCall[]};
export type TranscriptBlock = ToolBlock | {kind: 'user' | 'assistant'; id: string; text: string};
export type TranscriptLine = {block: string; line: number; text: string};
export type TranscriptAnchor = {block: string; line: number; index: number};

function isRead(entry: ToolCall) {
  return entry.state === 'completed' && (entry.call.name === 'search' || entry.call.name === 'read_file');
}

function toolState(record?: ToolRecord, result?: Message): ToolState {
  if (record?.state === 'cancelled') return 'cancelled';
  if (result) return result.failed ? 'failed' : 'completed';
  if (record?.state === 'running' || record?.state === 'unknown' ||
      record?.state === 'failed' || record?.state === 'completed') return record.state;
  return 'queued';
}

export function buildTranscript(messages: Message[], records: ToolRecord[]): TranscriptBlock[] {
  const byId = new Map(records.map(record => [record.id,record]));
  const byCall = new Map(messages.flatMap(message =>
    message.role === 'tool' && message.callId ? [[message.callId,message] as const] : []));
  const blocks: TranscriptBlock[] = [];
  for (const message of messages) {
    if (message.role !== 'user' && message.role !== 'assistant') continue;
    if (message.text.trim()) blocks.push({kind:message.role,id:'message:'+message.seq,text:message.text});
    for (const call of message.calls ?? []) {
      const result = byCall.get(call.id);
      const record=byId.get(call.id);
      const entry: ToolCall = {call,state:toolState(record,result),result:result?.text,record};
      const previous = blocks.at(-1);
      if (isRead(entry) && previous?.kind === 'tool' && isRead(previous.calls[0])) {
        previous.calls.push(entry);
      } else {
        blocks.push({kind:'tool',id:'tool:'+call.id,calls:[entry]});
      }
    }
  }
  return blocks;
}

function quote(text: string) {
  const safe = clean(text).replace(/\n/g,'\\n').replace(/\t/g,'\\t');
  return /^[\w./:@%+=,-]+$/.test(safe) ? safe : "'" + safe.replace(/'/g,"'\\''") + "'";
}

export function describeTool(call: Call): string {
  const args = call.args && typeof call.args === 'object' && !Array.isArray(call.args)
    ? call.args as Record<string, unknown> : {};
  switch (call.name) {
    case 'run_command':
      if (typeof args.program === 'string') return [
        quote(args.program),
        ...(Array.isArray(args.args) ? args.args.filter((arg):arg is string=>typeof arg === 'string').map(quote) : []),
      ].join(' ');
      return '运行命令';
    case 'read_file': return '读取 ' + clean(String(args.path ?? '文件'));
    case 'search': return '搜索 ' + clean(String(args.pattern ?? '文件')) +
      (typeof args.path === 'string' && args.path !== '.' ? ' · ' + clean(args.path) : '');
    case 'edit_file': return '修改 ' + clean(String(args.path ?? '文件'));
    case 'git_diff': return '查看 Git diff';
    case 'read_skill': return '读取 Skill ' + clean(String(args.name ?? ''));
    default: return clean(call.name);
  }
}

function outputLines(text: string) {
  return clean(text).replace(/\n+$/,'').split('\n');
}

function details(text: string, width: number): string[] {
  return wrapText(text,Math.max(1,width-4)).map(row=>chalk.dim('   │')+row);
}

function preview(tool: ToolCall, width: number) {
  if (!tool.result?.trim() || isRead(tool)) return [];
  const rows = outputLines(tool.result);
  if (tool.state === 'failed') {
    const text = rows.length > 4
      ? [rows[0], '…', ...rows.slice(-3)].join('\n') : rows.join('\n');
    return details(text,width);
  }
  return details(rows.slice(-2).join('\n'),width);
}

const labels: Record<ToolState,string> = {
  queued: '· 等待执行',
  running: '● 执行中',
  completed: '✓ 已完成',
  failed: '✕ 失败',
  cancelled: '· 已取消',
  unknown: '? 结果未知',
};

function executionLabel(execution: Execution, truncated: boolean): string {
  const duration = execution.durationMs < 1000 ? execution.durationMs+'ms' : (execution.durationMs/1000).toFixed(1)+'s';
  return chalk.dim([
    ...(execution.exitCode !== undefined ? ['退出码 '+execution.exitCode] : []),
    duration,
    ...(truncated ? ['输出已截断'] : []),
  ].join(' · '));
}

function title(state: ToolState, text: string, width: number, record?: ToolRecord): string[] {
  const execution=record?.execution;
  const label=execution?.outcome==='timed_out' ? '✕ 超时' : labels[state];
  const status = state === 'failed' ? chalk.red(label) :
    state === 'completed' ? chalk.green(labels[state]) :
    state === 'running' || state === 'unknown' ? chalk.yellow(labels[state]) : chalk.dim(labels[state]);
  const metadata = execution ? '  '+executionLabel(execution,execution.truncated || !!record?.outputTruncated)
    : record?.outputTruncated ? '  '+chalk.dim('输出已截断') : '';
  return wrapText(status + '  ' + text + metadata,Math.max(1,width-4)).map(line=>'    '+line);
}

export function commandOutputLines(chunks: OutputChunk[]): OutputChunk[] {
  const rows: OutputChunk[] = [];
  const unfinished: Partial<Record<OutputChunk['stream'],OutputChunk>> = {};
  for (const chunk of chunks) {
    const parts=chunk.text.split('\n');
    for (const [index,text] of parts.entries()) {
      const ends=index<parts.length-1;
      if (!text && !ends) continue;
      let row=unfinished[chunk.stream];
      if (!row) {
        row={stream:chunk.stream,text:''};
        rows.push(row);
      }
      row.text+=text;
      unfinished[chunk.stream]=ends ? undefined : row;
    }
  }
  return rows;
}

function renderCaptured(tool: ToolCall, width: number, expanded: boolean, open?: OpenLog): string[] | undefined {
  if (!tool.record || tool.call.name!=='run_command' ||
      !(tool.record.execution || tool.record.preview?.length || tool.state==='running')) return;
  const chunks = expanded && open?.state==='ready' ? open.log.chunks : tool.record.preview??[];
  const output = commandOutputLines(chunks);
  let visible = output;
  if (!expanded) {
    visible = output.slice(tool.state==='failed'?-4:-2);
    if (tool.state==='failed' && !visible.some(line=>line.stream==='stderr')) {
      const lastError=[...output].reverse().find(line=>line.stream==='stderr');
      if (lastError) visible=[lastError,...visible];
    }
  }
  const rows=visible.flatMap(line=>details(
    (line.stream==='stderr'?chalk.yellow(' stderr '):chalk.dim(' stdout ')) + clean(line.text),width));
  const execution=tool.record.execution;
  if (execution?.error && (execution.outcome!=='exited' || !rows.length)) {
    rows.push(...details(' '+clean(execution.error),width));
  }
  if (expanded && open?.state==='loading') rows.push(...details(' 正在读取已保存的日志…',width));
  if (expanded && open?.state==='error') rows.push(...details(' 无法读取完整日志 · '+open.message,width));
  if (!rows.length && (expanded || tool.state==='running')) {
    rows.push(...details(tool.state==='running'?' 等待进程输出…':' 暂无输出',width));
  }
  return rows;
}

function renderTool(block: ToolBlock, width: number, expanded: boolean, focused: boolean, openLogs: ReadonlyMap<string,OpenLog>): string[] {
  const marker = focused ? chalk.cyan('▸ ') : '  ';
  const label = expanded ? '▾ ' : '▸ ';
  const headWidth = Math.max(1,width-4);
  if (block.calls.length > 1) {
    const reads = block.calls.filter(entry=>entry.call.name==='read_file').length;
    const searches = block.calls.length-reads;
    const heading = [reads ? '读取 '+reads+' 次' : '', searches ? '搜索 '+searches+' 次' : ''].filter(Boolean).join(' · ');
    const rows = wrapText(chalk.green('✓')+' '+heading,headWidth).map((line,i)=>(i===0 ? marker+label : '    ')+line);
    if (expanded) for (const tool of block.calls) {
      rows.push(...title(tool.state,describeTool(tool.call),width));
      if (tool.result?.trim()) rows.push(...details(outputLines(tool.result).join('\n'),width));
    }
    return rows;
  }
  const tool = block.calls[0];
  const rows = title(tool.state,describeTool(tool.call),width,tool.record).map((line,i)=>
    i === 0 ? marker+label+line.slice(4) : line);
  const captured=renderCaptured(tool,width,expanded,openLogs.get(tool.call.id));
  if (captured) rows.push(...captured);
  else if (expanded && tool.result?.trim()) rows.push(...details(outputLines(tool.result).join('\n'),width));
  else if (expanded) rows.push(...details(tool.state === 'running' ? '命令结束后显示输出。' : '暂无输出。',width));
  else rows.push(...preview(tool,width));
  return rows;
}

function rowsFor(id: string, lines: string[]): TranscriptLine[] {
  return lines.map((text,line)=>({block:id,line,text}));
}
export function renderTranscript(
  blocks: TranscriptBlock[], width: number, expanded: ReadonlySet<string>, focused: string | undefined,
  openLogs: ReadonlyMap<string,OpenLog> = new Map(),
): TranscriptLine[] {
  return blocks.flatMap((block,i)=>{
    if (block.kind === 'tool') return rowsFor(block.id,renderTool(block,width,expanded.has(block.id),focused===block.id,openLogs));
    const text = block.kind === 'assistant' ? renderMarkdown(block.text,Math.max(1,width-2))
      : wrapText(clean(block.text),Math.max(1,width-2));
    return rowsFor(block.id,[
      ...(i>0 ? [''] : []),
      block.kind === 'assistant' ? chalk.bold('Cobo') : chalk.cyan.bold('你'),
      ...text.map(line=>'  '+line),
    ]);
  });
}

export function renderLiveReply(id: string, text: string, width: number) {
  return rowsFor('live:'+id,['',chalk.bold('Cobo')+' '+chalk.dim('正在回复'),...renderStreamingMarkdown(text,width-2).map(line=>'  '+line)]);
}

export function transcriptTop(rows: TranscriptLine[], height: number, anchor: TranscriptAnchor | undefined): number {
  const tail = Math.max(0,rows.length-height);
  if (!anchor) return tail;
  const start = rows.findIndex(row=>row.block===anchor.block);
  if (start<0) return Math.min(tail,anchor.index);
  let row = start;
  while (row+1<rows.length && rows[row+1].block===anchor.block && rows[row].line<anchor.line) row++;
  return Math.min(tail,row);
}

export function anchorAt(rows: TranscriptLine[], index: number): TranscriptAnchor | undefined {
  const row = rows[index];
  return row ? {block:row.block,line:row.line,index} : undefined;
}
