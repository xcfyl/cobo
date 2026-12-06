import chalk from 'chalk';
import stringWidth from 'string-width';
import {clean, type Call, type Compaction, type Execution, type Message, type OutputChunk, type Run, type ToolRecord, type UndoEvent} from './api.js';
import {computeEditDiff, formatDiffRows, styleDiffLine, type EditDiff} from './diff.js';
import {renderMarkdown, renderStreamingMarkdown, wrapText} from './markdown.js';
import {formatUndoSummary, type OpenLog} from './sessionEvents.js';
import {paint, spinnerFrame, truncateWidth} from './theme.js';

type ToolState = 'queued' | 'awaiting' | 'running' | 'completed' | 'failed' | 'denied' | 'invalid' | 'cancelled' | 'unknown' | 'not_started';

export type ToolCall = {
  kind: 'call';
  id: string;
  call: Call;
  state: ToolState;
  result: string | undefined;
  record?: ToolRecord;
};

export type ToolBlock = {kind: 'tool'; id: string; entries: Array<ToolCall | ReasoningBlock>; seq: number};
export type ReasoningBlock = {kind: 'reasoning'; id: string; text: string; seq: number};
export type SystemBlock = {kind: 'system'; id: string; text: string; seq: number};
export type MessageBlock = {kind: 'user' | 'assistant'; id: string; text: string; seq: number};
export type TranscriptBlock = ToolBlock | ReasoningBlock | SystemBlock | MessageBlock;
export type TranscriptLine = {block: string; line: number; text: string; interactive?: boolean; parent?: string; spinning?: boolean};
export type TranscriptAnchor = {block: string; line: number; index: number; parent?: string};

function toolState(record?: ToolRecord, result?: Message, run?: Run): ToolState {
  switch (record?.state) {
    case 'cancelled':
    case 'denied':
    case 'invalid':
    case 'unknown':
    case 'not_started':
    case 'awaiting':
      return record.state;
  }
  if (result) return result.failed ? 'failed' : 'completed';
  if (record?.state === 'running' || record?.state === 'failed' || record?.state === 'completed') return record.state;
  if (run && run.state !== 'queued' && run.state !== 'running' && run.state !== 'waiting') return 'not_started';
  return 'queued';
}

export function buildTranscript(
  messages: Message[], records: ToolRecord[], compactions: Compaction[] = [], runs: Run[] = [], undone: UndoEvent[] = [],
): TranscriptBlock[] {
  const byId = new Map(records.map(record => [record.id, record]));
  const byCall = new Map(messages.flatMap(message =>
    message.role === 'tool' && message.callId ? [[message.callId, message] as const] : []));
  const blocks: TranscriptBlock[] = [];
  const pending = [...compactions].sort((a, b) => a.through - b.through || a.event - b.event);
  let group: ToolBlock | undefined;
  let reasoning: ReasoningBlock[] = [];
  // Each run and its user message are inserted together, and a session has at most one active run.
  let turn = -1;
  let next = 0;
  const flush = (seq: number) => {
    while (next < pending.length && pending[next].through < seq) {
      blocks.push({
        kind: 'system', id: 'system:' + pending[next].event, seq: pending[next].through,
        text: pending[next].stats?.reason === 'manual'
          ? '上下文已压缩（手动） · 早前消息已生成摘要'
          : '上下文已压缩 · 早前消息已生成摘要',
      });
      next++;
    }
  };
  for (const message of messages) {
    if (message.role === 'user' || (message.role === 'assistant' && message.text.trim())) {
      blocks.push(...reasoning);
      reasoning = [];
      group = undefined;
    }
    flush(message.seq);
    if (message.role === 'user') turn++;
    if (message.role !== 'user' && message.role !== 'assistant') continue;
    const attachmentLabels = (message.attachments ?? [])
      .map(att => `[图片: ${clean(att.path || att.mimeType)}]`)
      .join(' ');
    const displayText = [message.text.trim(), attachmentLabels].filter(Boolean).join('\n');
    if (displayText) blocks.push({kind: message.role, id: 'message:' + message.seq, text: displayText, seq: message.seq});
    if (message.role === 'assistant' && message.reasoning?.trim()) {
      (group?.entries ?? reasoning).push({kind: 'reasoning', id: 'reasoning:' + message.seq, text: message.reasoning, seq: message.seq});
    }
    for (const call of message.calls ?? []) {
      const result = byCall.get(call.id);
      const record = byId.get(call.id);
      if (!group) {
        group = {kind: 'tool', id: 'tool:' + call.id, entries: reasoning, seq: message.seq};
        blocks.push(group);
        reasoning = [];
      }
      group.entries.push({kind: 'call', id: 'call:' + call.id, call, state: toolState(record, result, runs[turn]), result: result?.text, record});
    }
  }
  blocks.push(...reasoning);
  flush(Infinity);
  for (const item of undone) {
    blocks.push({
      kind: 'system',
      id: 'undo:' + item.event,
      seq: Infinity,
      text: formatUndoSummary(item.result),
    });
  }
  return blocks;
}

function quote(text: string) {
  const safe = clean(text).replace(/\n/g, '\\n').replace(/\t/g, '\\t');
  return /^[\w./:@%+=,-]+$/.test(safe) ? safe : "'" + safe.replace(/'/g, "'\\''") + "'";
}

function callArgs(call: Call): Record<string, unknown> {
  return call.args && typeof call.args === 'object' && !Array.isArray(call.args)
    ? call.args as Record<string, unknown> : {};
}

function formatMcpName(name: string): string {
  const match = /^mcp_([^_]+)_(.+)_[0-9a-f]{8}$/.exec(name);
  if (match) return `MCP ${match[1]} / ${match[2]}`;
  const extMatch = /^ext_([^_]+)_(.+)$/.exec(name);
  if (extMatch) return `扩展 ${extMatch[1]} / ${extMatch[2]}`;
  return clean(name);
}

function lineRangeSuffix(args: Record<string, unknown>): string {
  const start = typeof args.start === 'number' && args.start > 0 ? args.start : undefined;
  const end = typeof args.end === 'number' && args.end > 0 ? args.end : undefined;
  if (!start && !end) return '';
  if (start && end) return `:${start}-${end}`;
  if (start) return `:${start}+`;
  return `:1-${end}`;
}

export function describeTool(call: Call): string {
  const args = callArgs(call);
  switch (call.name) {
    case 'run_command':
      if (typeof args.program === 'string') return [
        quote(args.program),
        ...(Array.isArray(args.args) ? args.args.filter((arg): arg is string => typeof arg === 'string').map(quote) : []),
      ].join(' ');
      return '运行命令';
    case 'list_files':
      return '列出文件' + (typeof args.path === 'string' && args.path && args.path !== '.' ? ' · ' + clean(args.path) : '');
    case 'read_file':
      return '读取 ' + clean(String(args.path ?? '文件')) + lineRangeSuffix(args);
    case 'search':
      return '搜索 ' + clean(String(args.pattern ?? '文件')) +
        (typeof args.path === 'string' && args.path !== '.' ? ' · ' + clean(args.path) : '');
    case 'edit_file':
      return (args.create ? '新建 ' : '修改 ') + clean(String(args.path ?? '文件'));
    case 'apply_patch': {
      const files = Array.isArray(args.files)
        ? args.files
            .map(item => (item && typeof item === 'object' && typeof (item as Record<string, unknown>).path === 'string')
              ? clean((item as Record<string, unknown>).path as string) : '')
            .filter(Boolean)
        : [];
      const preview = files.slice(0, 3).join(', ') + (files.length > 3 ? '…' : '');
      return `批量补丁 ${files.length} 个文件${preview ? ' · ' + preview : ''}`;
    }
    case 'start_terminal':
      if (typeof args.program === 'string') return '启动终端 ' + [
        quote(args.program),
        ...(Array.isArray(args.args) ? args.args.filter((arg): arg is string => typeof arg === 'string').map(quote) : []),
      ].join(' ');
      return '启动终端';
    case 'read_terminal':
      return '读取终端输出' + (typeof args.id === 'string' ? ' · ' + clean(args.id) : '');
    case 'write_terminal':
      return '向终端写入' + (typeof args.id === 'string' ? ' · ' + clean(args.id) : '');
    case 'close_terminal':
      return '关闭终端' + (typeof args.id === 'string' ? ' · ' + clean(args.id) : '');
    case 'run_subagent': {
      const role = typeof args.role === 'string' ? clean(args.role) : 'task';
      const task = typeof args.task === 'string' ? clean(args.task).replace(/\s+/g, ' ').trim() : '';
      return `委派子 Agent [${role}]` + (task ? ' · ' + (task.length > 60 ? task.slice(0, 60) + '…' : task) : '');
    }
    case 'git_diff':
      return '查看 Git diff';
    case 'read_skill':
      return '读取 Skill ' + clean(String(args.name ?? '')) +
        (typeof args.file === 'string' && args.file && args.file !== 'SKILL.md' ? ' · ' + clean(args.file) : '');
    default:
      return formatMcpName(call.name);
  }
}

function outputLines(text: string): string[] {
  return clean(text).replace(/\n+$/, '').split('\n');
}

function railPrefix(focused: boolean, railGlyph: string, railColor: (s: string) => string): string {
  return (focused ? paint.accent('┃ ') : '  ') + railColor(railGlyph);
}

function detailRows(
  lines: string[],
  width: number,
  focused: boolean,
  style: (line: string) => string = s => s,
  railColor: (s: string) => string = paint.rail,
): string[] {
  const prefix = railPrefix(focused, '│ ', railColor);
  const inner = Math.max(1, width - 4);
  return lines.flatMap(raw => wrapText(raw, inner).map(row => prefix + style(row)));
}

function editDiffFor(tool: ToolCall): EditDiff | undefined {
  if (tool.call.name !== 'edit_file') return undefined;
  const args = callArgs(tool.call);
  if (typeof args.new !== 'string') return undefined;
  return computeEditDiff(typeof args.old === 'string' ? args.old : '', args.new, Boolean(args.create));
}

function resultSummaryBadge(tool: ToolCall, diff?: EditDiff, capturedCount?: number): string {
  const failedState = tool.state === 'failed' || tool.state === 'denied' || tool.state === 'invalid';
  if (diff && !failedState) {
    const parts = [paint.success('+' + diff.added)];
    if (diff.removed > 0) parts.push(paint.danger('-' + diff.removed));
    return parts.join(' ');
  }
  if (tool.call.name === 'run_command' && !failedState) {
    const count = capturedCount ?? (tool.result?.trim() ? outputLines(tool.result).length : 0);
    return count > 0 ? paint.muted(`${count} 行`) : '';
  }
  if (!tool.result?.trim() || failedState) return '';
  const rows = outputLines(tool.result);
  switch (tool.call.name) {
    case 'list_files':
      return paint.muted(`${rows.length} 个文件`);
    case 'read_file':
      return paint.muted(`${rows.length} 行`);
    case 'search':
      if (rows.length === 1 && rows[0] === 'No matching lines.') return paint.muted('无匹配');
      return paint.muted(`${rows.length} 处匹配`);
    case 'git_diff': {
      const files = rows.filter(line => line.startsWith('diff --git ')).length;
      return files > 0 ? paint.muted(`${files} 个文件`) : paint.muted(`${rows.length} 行`);
    }
    case 'read_skill':
      return paint.muted(`${rows.length} 行`);
    default:
      return rows.length > 1 ? paint.muted(`${rows.length} 行`) : '';
  }
}

function styleToolOutputLine(toolName: string, line: string): string {
  if (toolName === 'git_diff') return styleDiffLine(line);
  if (toolName === 'read_file') {
    const numbered = /^(\d+\s{2})(.*)$/.exec(line);
    if (numbered) return paint.muted(numbered[1]) + numbered[2];
  }
  if (toolName === 'search') {
    const match = /^([^:\s]+:\d+:)(.*)$/.exec(line);
    if (match) return paint.code(match[1]) + match[2];
  }
  return paint.secondary(line);
}

function renderStandardResult(
  tool: ToolCall,
  width: number,
  focused: boolean,
  diff?: EditDiff,
): string[] {
  if (diff && diff.hunks.length > 0) {
    const bodyWidth = Math.max(1, width - 4);
    const {rows} = formatDiffRows(diff, bodyWidth);
    const prefix = railPrefix(focused, '│ ', paint.rail);
    const out = rows.map(row => prefix + row);
    if (tool.state === 'failed' && tool.result?.trim()) {
      out.unshift(...detailRows(outputLines(tool.result), width, focused, paint.danger));
    }
    return out;
  }

  if (!tool.result?.trim()) {
    const text = tool.state === 'running' ? '执行结束后显示输出。' : '暂无输出。';
    return detailRows([text], width, focused, paint.muted);
  }

  let rows = outputLines(tool.result);
  if (tool.state === 'failed' || tool.state === 'denied' || tool.state === 'invalid') {
    return detailRows(rows, width, focused, paint.danger);
  }
  if (tool.call.name !== 'read_file' && tool.call.name !== 'git_diff') {
    try {
      const parsed = JSON.parse(tool.result);
      if (parsed && typeof parsed === 'object') {
        rows = JSON.stringify(parsed, null, 2).split('\n');
      }
    } catch {
      // Keep raw text lines when result is not JSON.
    }
  }
  return detailRows(rows, width, focused, line => styleToolOutputLine(tool.call.name, line));
}

const firstSpinnerFrame = spinnerFrame(0);

function stateGlyph(state: ToolState, timedOut = false): {glyph: string; label: string; color: (s: string) => string} {
  if (timedOut) return {glyph: '✕', label: '超时', color: paint.danger};
  switch (state) {
    case 'queued': return {glyph: '○', label: '等待', color: paint.muted};
    case 'awaiting': return {glyph: '◌', label: '待批准', color: paint.warning};
    case 'running': return {glyph: firstSpinnerFrame, label: '执行中', color: paint.warning};
    case 'completed': return {glyph: '✓', label: '', color: paint.success};
    case 'failed': return {glyph: '✕', label: '失败', color: paint.danger};
    case 'denied': return {glyph: '⊘', label: '已拒绝', color: paint.danger};
    case 'invalid': return {glyph: '✕', label: '参数无效', color: paint.danger};
    case 'cancelled': return {glyph: '⊘', label: '已取消', color: paint.muted};
    case 'not_started': return {glyph: '○', label: '未执行', color: paint.muted};
    default: return {glyph: '?', label: '未知', color: paint.warning};
  }
}

function executionLabel(execution: Execution, truncated: boolean, failed: boolean): string {
  const duration = execution.durationMs < 1000 ? execution.durationMs + 'ms' : (execution.durationMs / 1000).toFixed(1) + 's';
  const parts = [
    ...(execution.sandboxDenied ? ['沙箱拦截'] : []),
    ...(execution.exitCode !== undefined && (failed || execution.exitCode !== 0) ? ['退出码 ' + execution.exitCode] : []),
    duration,
    ...(truncated ? ['输出已截断'] : []),
  ];
  return parts.join(' · ');
}

function formatHeaderRows(
  leftRail: string,
  contRail: string,
  content: string,
  width: number,
): string[] {
  const wrapped = wrapText(content, Math.max(1, width - stringWidth(leftRail)));
  return wrapped.map((line, i) => (i === 0 ? leftRail : contRail) + line);
}

function disclosurePrefix(expanded: boolean, focused: boolean): string {
  return (focused ? paint.accent('┃ ') : '  ') + paint.muted(expanded ? '▾ ' : '▸ ');
}

function summaryLine(
  prefix: string, width: number, status: string, color: (s: string) => string, subject: string, meta: string,
): string {
  const label = truncateWidth(status, width - stringWidth(prefix));
  const remaining = width - stringWidth(prefix) - stringWidth(label);
  const suffix = meta && remaining >= stringWidth(meta) + (subject ? 8 : 3) ? ' · ' + meta : '';
  const detail = truncateWidth(subject.replace(/[\n\t]/g, ' '), remaining - stringWidth(suffix) - 2);
  return prefix + color(label) + (detail ? '  ' + detail : '') + paint.muted(suffix);
}

function toolTitle(
  tool: ToolCall,
  width: number,
  focused: boolean,
  expanded: boolean,
  diff?: EditDiff,
  capturedCount?: number,
): string[] {
  const execution = tool.record?.execution;
  const timedOut = execution?.outcome === 'timed_out';
  const badge = stateGlyph(tool.state, timedOut);
  const statusPart = badge.color(badge.glyph + (badge.label ? ' ' + badge.label : ''));
  const rawDesc = describeTool(tool.call);
  const meta = execution
    ? executionLabel(execution, execution.truncated || !!tool.record?.outputTruncated, tool.state === 'failed')
    : tool.record?.outputTruncated ? '输出已截断' : '';
  const prefix = disclosurePrefix(expanded, focused);

  if (!expanded) {
    const status = badge.glyph + (badge.label ? ' ' + badge.label : '');
    return [summaryLine(prefix, width, status, badge.color, rawDesc, meta)];
  }

  const parts = [statusPart, chalk.bold(rawDesc), resultSummaryBadge(tool, diff, capturedCount), paint.muted(meta)];
  return formatHeaderRows(prefix, ' '.repeat(stringWidth(prefix)), parts.filter(Boolean).join('  '), width);
}

export function commandOutputLines(chunks: OutputChunk[]): OutputChunk[] {
  const rows: OutputChunk[] = [];
  const unfinished: Partial<Record<OutputChunk['stream'], OutputChunk>> = {};
  for (const chunk of chunks) {
    const parts = chunk.text.split('\n');
    for (const [index, text] of parts.entries()) {
      const ends = index < parts.length - 1;
      if (!text && !ends) continue;
      let row = unfinished[chunk.stream];
      if (!row) {
        row = {stream: chunk.stream, text: ''};
        rows.push(row);
      }
      row.text += text;
      unfinished[chunk.stream] = ends ? undefined : row;
    }
  }
  return rows;
}

function renderCaptured(
  tool: ToolCall,
  width: number,
  focused: boolean,
  open?: OpenLog,
): {rows: string[]; lineCount: number} | undefined {
  if (!tool.record || tool.call.name !== 'run_command' ||
      !(tool.record.execution || tool.record.preview?.length || tool.state === 'running' ||
        (open?.state === 'ready' && open.log.chunks.length))) return undefined;
  const chunks = open?.state === 'ready' ? open.log.chunks : tool.record.preview ?? [];
  const output = commandOutputLines(chunks);
  const rows = output.flatMap(line => line.stream === 'stderr'
    ? detailRows([paint.danger('stderr ') + clean(line.text)], width, focused, s => s, paint.danger)
    : detailRows([clean(line.text)], width, focused, paint.secondary));
  const execution = tool.record.execution;
  if (execution?.error && (execution.outcome !== 'exited' || !rows.length)) {
    rows.push(...detailRows([clean(execution.error)], width, focused, paint.danger, paint.danger));
  }
  if (open?.state === 'loading') rows.push(...detailRows(['正在读取完整日志…'], width, focused, paint.muted));
  if (open?.state === 'error') rows.push(...detailRows(['无法读取完整日志 · ' + open.message], width, focused, paint.danger));
  if (!rows.length) {
    rows.push(...detailRows([tool.state === 'running' ? '等待进程输出…' : '暂无输出'], width, focused, paint.muted));
  }
  return {rows, lineCount: output.length};
}

function renderToolSummary(block: ToolBlock, width: number, expanded: boolean, focused: boolean) {
  const calls = block.entries.filter(entry => entry.kind === 'call');
  const running = calls.filter(tool => tool.state === 'running');
  const awaiting = calls.filter(tool => tool.state === 'awaiting');
  const current = running.at(-1) ?? awaiting.at(-1);
  const active = current ?? calls.find(tool => tool.state === 'queued');
  const latest = calls.filter(tool => tool.state !== 'queued' && tool.state !== 'not_started').at(-1);
  const failed = calls.filter(tool => tool.state === 'failed');
  const denied = calls.filter(tool => tool.state === 'denied');
  const invalid = calls.filter(tool => tool.state === 'invalid');
  const unknown = calls.filter(tool => tool.state === 'unknown');
  const cancelled = calls.filter(tool => tool.state === 'cancelled');
  const skipped = calls.filter(tool => tool.state === 'not_started');
  const issue = failed.at(-1) ?? denied.at(-1) ?? invalid.at(-1) ?? unknown.at(-1) ?? cancelled.at(-1) ?? skipped.at(-1);
  const completed = calls.filter(tool => tool.state === 'completed').length;
  const counts = [
    failed.length && failed.length + ' 项失败',
    denied.length && denied.length + ' 项已拒绝',
    invalid.length && invalid.length + ' 项参数无效',
    unknown.length && unknown.length + ' 项结果未知',
    cancelled.length && cancelled.length + ' 项已取消',
    skipped.length && skipped.length + ' 项未执行',
  ].filter(Boolean);
  const badge = stateGlyph(active?.state ?? issue?.state ?? 'completed');
  const subject = current ?? latest ?? active ?? calls.at(-1);
  const exitCode = subject?.state === 'failed' ? subject.record?.execution?.exitCode : undefined;
  const progress = running.length > 1 ? running.length + ' 项执行中'
    : active?.state === 'queued' && latest ? '等待下一项'
    : badge.label;
  const status = [
    badge.glyph,
    active && progress,
    counts.join(' · '),
    exitCode !== undefined && '退出码 ' + exitCode,
    !active && !issue && completed > 1 && completed + ' 项已完成',
  ].filter(Boolean).join(' ');
  const meta = (active || issue) && completed ? completed + ' 项已完成' : '';
  const hasDanger = issue?.state === 'failed' || issue?.state === 'denied' || issue?.state === 'invalid';
  const text = summaryLine(
    disclosurePrefix(expanded, focused), width, status, hasDanger ? paint.danger : badge.color,
    subject ? describeTool(subject.call) : '', meta,
  );
  return {text, spinning: running.length > 0};
}

function renderToolGroup(
  block: ToolBlock,
  width: number,
  expanded: ReadonlySet<string>,
  focused: string | undefined,
  openLogs: ReadonlyMap<string, OpenLog>,
): TranscriptLine[] {
  const shown = expanded.has(block.id);
  const summary = renderToolSummary(block, width, shown, focused === block.id);
  const header = rowsFor(block.id, [summary.text], true);
  header[0].spinning = summary.spinning;
  if (!shown) return header;

  const inner = Math.max(1, width - 2);
  const children = block.entries.flatMap(entry => {
    const open = expanded.has(entry.id);
    const selected = focused === entry.id;
    let lines: string[];
    if (entry.kind === 'reasoning') {
      lines = renderReasoning(entry, inner, open, selected);
    } else if (open) {
      const diff = editDiffFor(entry);
      const captured = renderCaptured(entry, inner, selected, openLogs.get(entry.call.id));
      lines = toolTitle(entry, inner, selected, true, diff, captured?.lineCount)
        .concat(captured?.rows ?? renderStandardResult(entry, inner, selected, diff));
    } else {
      lines = toolTitle(entry, inner, selected, false);
    }
    const rows = rowsFor(entry.id, lines.map(line => '  ' + line), true, block.id);
    if (entry.kind === 'call' && entry.state === 'running' && entry.record?.execution?.outcome !== 'timed_out') {
      rows[0].spinning = true;
    }
    return rows;
  });
  return header.concat(children);
}

function rowsFor(id: string, lines: string[], interactive = false, parent?: string): TranscriptLine[] {
  return lines.map((text, line) => ({block: id, line, text, interactive: interactive && line === 0, parent}));
}

function renderUser(block: MessageBlock, width: number): string[] {
  const inner = Math.max(1, width - 2);
  return wrapText(clean(block.text), inner).map(line => {
    const fill = ' '.repeat(Math.max(0, inner - stringWidth(line)));
    return paint.userBar('▌') + paint.userLine(' ' + line + fill);
  });
}

function thinkingSize(text: string): string {
  const chars = Array.from(clean(text)).length;
  if (chars < 1000) return chars + ' 字';
  const thousands = chars / 1000;
  return (thousands >= 10 ? thousands.toFixed(0) : thousands.toFixed(1)) + 'k 字';
}

function renderReasoningBody(text: string, width: number, rail: string): string[] {
  const body = renderMarkdown(text, Math.max(1, width - 4));
  return body.map(line => rail + paint.thinkingText(line));
}

function renderReasoning(block: ReasoningBlock, width: number, expanded: boolean, focused: boolean): string[] {
  const left = focused ? paint.accent('┃ ') : '  ';
  const icon = expanded ? paint.thinking('◈') : paint.thinking('◇');
  const toggle = paint.muted(expanded ? '▾' : '▸');
  const headText = `${icon} ${paint.thinking('思考')} ${paint.muted('· ' + thinkingSize(block.text))}  ${toggle}`;
  const rows = formatHeaderRows(left, left, headText, width);
  if (expanded) {
    rows.push(...renderReasoningBody(block.text, width, left + paint.thinkingRail('│ ')));
  }
  return rows;
}

function renderAssistant(block: MessageBlock, width: number): string[] {
  const lines = renderMarkdown(block.text, Math.max(1, width - 2));
  let anchored = false;
  return lines.map(line => {
    if (!anchored && line.trim()) {
      anchored = true;
      return paint.accent('● ') + line;
    }
    return '  ' + line;
  });
}

function renderSystem(block: SystemBlock, width: number): string[] {
  const text = clean(block.text);
  const label = ` ${text} `;
  const side = Math.max(2, Math.floor((width - stringWidth(label)) / 2));
  if (stringWidth(label) + 4 <= width) {
    const right = Math.max(2, width - stringWidth(label) - side);
    return [paint.divider('─'.repeat(side)) + paint.muted(label) + paint.divider('─'.repeat(right))];
  }
  return wrapText(text, Math.max(1, width - 2)).map(line => paint.muted('· ' + line));
}

export function renderTranscript(
  blocks: TranscriptBlock[],
  width: number,
  expanded: ReadonlySet<string>,
  focused: string | undefined,
  openLogs: ReadonlyMap<string, OpenLog> = new Map(),
): TranscriptLine[] {
  return blocks.flatMap((block, index) => {
    const tight = blocks[index - 1]?.kind === 'assistant' && (block.kind === 'tool' || block.kind === 'reasoning');
    let rows: TranscriptLine[];
    switch (block.kind) {
      case 'tool':
        rows = renderToolGroup(block, width, expanded, focused, openLogs);
        break;
      case 'user':
        rows = rowsFor(block.id, renderUser(block, width));
        break;
      case 'reasoning':
        rows = rowsFor(block.id, renderReasoning(block, width, expanded.has(block.id), focused === block.id), true);
        break;
      case 'system':
        rows = rowsFor(block.id, renderSystem(block, width));
        break;
      default:
        rows = rowsFor(block.id, renderAssistant(block, width));
        break;
    }
    return index > 0 && !tight ? [...rowsFor('gap:' + block.id, ['']), ...rows] : rows;
  });
}

export function renderLiveReply(id: string, text: string, reasoning: string, width: number): TranscriptLine[] {
  const rows: string[] = [''];
  if (text.trim()) {
    const rendered = renderStreamingMarkdown(text, Math.max(1, width - 2));
    let anchored = false;
    rows.push(...rendered.map(line => {
      if (!anchored && line.trim()) {
        anchored = true;
        return paint.accent('● ') + line;
      }
      return '  ' + line;
    }));
  } else if (reasoning.trim()) {
    rows.push('  ' + paint.thinking(truncateWidth(firstSpinnerFrame + ' 思考中…', Math.max(0, width - 2))));
    const rendered = rowsFor('live:' + id, rows, false);
    rendered[1].spinning = true;
    return rendered;
  }
  return rowsFor('live:' + id, rows, false);
}

export function renderTranscriptLine(row: TranscriptLine, tick: number): string {
  return row.spinning ? row.text.replace(firstSpinnerFrame, spinnerFrame(tick)) : row.text;
}

export function blockAtViewportRow(rows: TranscriptLine[], top: number, viewportRow: number): string | undefined {
  if (viewportRow < 0) return undefined;
  const target = rows[top + viewportRow];
  if (!target || !target.interactive) return undefined;
  return target.block;
}

export function transcriptTop(rows: TranscriptLine[], height: number, anchor: TranscriptAnchor | undefined): number {
  const tail = Math.max(0, rows.length - height);
  if (!anchor) return tail;
  const start = rows.findIndex(row => row.block === anchor.block);
  if (start < 0) {
    const parent = anchor.parent ? rows.findIndex(row => row.block === anchor.parent) : -1;
    return Math.min(tail, parent < 0 ? anchor.index : parent);
  }
  let row = start;
  while (row + 1 < rows.length && rows[row + 1].block === anchor.block && rows[row].line < anchor.line) row++;
  return Math.min(tail, row);
}

export function anchorAt(rows: TranscriptLine[], index: number): TranscriptAnchor | undefined {
  const row = rows[index];
  return row ? {block: row.block, line: row.line, index, parent: row.parent} : undefined;
}
