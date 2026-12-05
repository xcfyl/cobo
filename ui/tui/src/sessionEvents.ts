import {clean, type Approval, type Event, type Message, type OutputChunk, type Run, type RunUsage, type SessionMode, type Snapshot, type SubagentEvent, type ToolLog, type ToolOutput, type ToolRecord, type UndoResult} from './api.js';
import {computeEditDiff, formatDiffRows} from './diff.js';
import {paint, truncateWidth} from './theme.js';

function upsert<T extends {id:string}>(items:T[], item:T):T[] {
  const index = items.findIndex(candidate=>candidate.id===item.id);
  return index<0 ? [...items,item] : items.map((candidate,i)=>i===index?item:candidate);
}

const encoder = new TextEncoder();
const decoder = new TextDecoder();

function preview(chunks: OutputChunk[]): OutputChunk[] {
  let remaining = 4096;
  for (let i=chunks.length-1; i>=0; i--) {
    const bytes = encoder.encode(chunks[i].text);
    if (bytes.length>remaining) {
      let cut = bytes.length-remaining;
      while (cut<bytes.length && (bytes[cut]&0xc0)===0x80) cut++;
      const tail = chunks.slice(i+1);
      if (cut<bytes.length) tail.unshift({...chunks[i],text:decoder.decode(bytes.subarray(cut))});
      return tail;
    }
    remaining-=bytes.length;
    if (!remaining) return chunks.slice(i);
  }
  return chunks;
}

export function activeRun(snapshot: Snapshot | undefined): Run | undefined {
  const last = snapshot?.runs.at(-1);
  return last && (last.state === 'queued' || last.state === 'running' || last.state === 'waiting') ? last : undefined;
}

export function pendingApproval(snapshot: Snapshot | undefined): Approval | undefined {
  const last = snapshot?.runs.at(-1);
  if (!last || last.state !== 'waiting') return undefined;
  return snapshot?.approvals?.find(item => item.runId === last.id && item.approve === undefined);
}

export function activeSubagent(snapshot: Snapshot | undefined): SubagentEvent | undefined {
  const list = snapshot?.subagents ?? [];
  for (let i = list.length - 1; i >= 0; i--) {
    const item = list[i];
    if (item.phase === 'started' || item.phase === 'running') return item;
  }
  return undefined;
}

function formatCompactTokens(tokens: number): string {
  if (tokens >= 1_000_000) return (tokens / 1_000_000).toFixed(1).replace(/\.0$/, '') + 'M';
  if (tokens >= 1_000) return (tokens / 1_000).toFixed(1).replace(/\.0$/, '') + 'k';
  return String(tokens);
}

export function formatUsageBadge(snapshot: Snapshot | undefined, fallbackContextWindow = 0): string {
  if (!snapshot) return '';
  let usage: RunUsage | undefined;
  for (let i = snapshot.runs.length - 1; i >= 0; i--) {
    if (snapshot.runs[i].usage) {
      usage = snapshot.runs[i].usage;
      break;
    }
  }
  if (!usage) return '';
  let lastAssistantSeq = 0;
  for (let i = snapshot.messages.length - 1; i >= 0; i--) {
    if (snapshot.messages[i].role === 'assistant') {
      lastAssistantSeq = snapshot.messages[i].seq;
      break;
    }
  }
  let latestCompactionThrough = 0;
  for (const item of snapshot.compactions ?? []) {
    if (item.through > latestCompactionThrough) latestCompactionThrough = item.through;
  }
  const compactedLatest = latestCompactionThrough > 0 && lastAssistantSeq > 0 && latestCompactionThrough >= lastAssistantSeq;
  const parts: string[] = [];
  const lastIn = usage.lastInputTokens ?? 0;
  const ctxWindow = usage.contextWindow || fallbackContextWindow;
  if (compactedLatest) {
    parts.push('已压缩');
  } else if (lastIn > 0 && ctxWindow > 0) {
    parts.push(Math.min(100, Math.round((lastIn / ctxWindow) * 100)) + '% ctx');
  } else if (lastIn > 0) {
    parts.push(formatCompactTokens(lastIn) + ' ctx');
  }
  if (lastIn > 0 && (usage.lastCacheReadTokens ?? 0) > 0) {
    parts.push(Math.min(100, Math.round(((usage.lastCacheReadTokens ?? 0) / lastIn) * 100)) + '% cache');
  } else if ((usage.inputTokens ?? 0) > 0 && (usage.cacheReadTokens ?? 0) > 0) {
    parts.push(Math.min(100, Math.round(((usage.cacheReadTokens ?? 0) / (usage.inputTokens ?? 1)) * 100)) + '% cache');
  }
  return parts.join(' · ');
}

export const executionModes: ReadonlyArray<{id: SessionMode; label: string; description: string}> = [
  {id: 'workspace-write', label: 'Write 沙箱', description: '默认 · 工作区与 /tmp 内免审批写入，越界由系统沙箱拦截'},
  {id: 'read-only', label: 'Plan 只读', description: '只读分析与规划方案，禁止修改文件与沙箱外写入'},
  {id: 'full-access', label: 'Full 完全访问', description: '关闭系统沙箱，允许完整本机访问与网络'},
];

export function nextMode(current?: string): SessionMode {
  if (current === 'read-only') return 'full-access';
  if (current === 'full-access') return 'workspace-write';
  return 'read-only';
}

export function modeLabel(mode?: string): string {
  return executionModes.find(item => item.id === mode)?.label ?? 'Write 沙箱';
}

function quoteToken(text: string): string {
  const safe = clean(text).replace(/\n/g, '\\n').replace(/\t/g, '\\t');
  return /^[\w./:@%+=,-]+$/.test(safe) ? safe : "'" + safe.replace(/'/g, "'\\''") + "'";
}

export function formatApprovalPreview(approval: Approval, width: number): string[] {
  const args = approval.args && typeof approval.args === 'object' && !Array.isArray(approval.args)
    ? approval.args as Record<string, unknown>
    : undefined;
  if (!args) return [];
  if ((approval.tool === 'run_command' || approval.tool === 'start_terminal') && typeof args.program === 'string') {
    const argv = Array.isArray(args.args) ? args.args.filter((v): v is string => typeof v === 'string') : [];
    const cmd = [args.program, ...argv].map(quoteToken).join(' ');
    return [truncateWidth(paint.muted('$ ') + paint.secondary(cmd), Math.max(10, width))];
  }
  if (approval.tool === 'apply_patch' && Array.isArray(args.files)) {
    const lines: string[] = [];
    for (const raw of args.files.slice(0, 4)) {
      if (!raw || typeof raw !== 'object') continue;
      const item = raw as Record<string, unknown>;
      const path = typeof item.path === 'string' ? clean(item.path) : '?';
      if (item.create === true) {
        lines.push(truncateWidth(paint.diffAdd(`+ 新建 ${path}`), Math.max(10, width)));
      } else if (item.delete === true) {
        lines.push(truncateWidth(paint.diffDel(`- 删除 ${path}`), Math.max(10, width)));
      } else {
        const count = Array.isArray(item.hunks) ? item.hunks.length : 0;
        lines.push(truncateWidth(paint.secondary(`~ 修改 ${path} `) + paint.muted(`(${count} 处变更)`), Math.max(10, width)));
      }
    }
    if (args.files.length > 4) {
      lines.push(paint.muted(`… 另有 ${args.files.length - 4} 个文件`));
    }
    return lines;
  }
  if (approval.tool === 'run_subagent') {
    const role = typeof args.role === 'string' ? clean(args.role) : 'task';
    const task = typeof args.task === 'string' ? clean(args.task) : '';
    return [truncateWidth(paint.secondary(`委派子 Agent [${role}]`) + (task ? paint.muted(' · ' + task) : ''), Math.max(10, width))];
  }
  if (approval.tool === 'edit_file' && typeof args.path === 'string') {
    const oldText = typeof args.old === 'string' ? args.old : '';
    const newText = typeof args.new === 'string' ? args.new : '';
    const create = args.create === true;
    const diff = computeEditDiff(oldText, newText, create);
    const {rows, omitted} = formatDiffRows(diff, Math.max(12, width), 4);
    const header = truncateWidth(
      paint.secondary(`${create ? '新建' : '修改'} ${clean(args.path)} `) +
      paint.diffAdd(`+${diff.added}`) + ' ' + paint.diffDel(`-${diff.removed}`) +
      (omitted > 0 ? paint.muted(` · 另有 ${omitted} 行`) : ''),
      Math.max(10, width),
    );
    return [header, ...rows];
  }
  const summary = clean(JSON.stringify(args));
  return summary && summary !== '{}' ? [truncateWidth(paint.muted(summary), Math.max(10, width))] : [];
}

export function formatUndoSummary(result: UndoResult): string {
  const parts: string[] = [];
  if (result.restored.length > 0) parts.push(`恢复 ${result.restored.length} 个文件`);
  if (result.removed.length > 0) parts.push(`移除 ${result.removed.length} 个文件`);
  const files = [...result.restored, ...result.removed].slice(0, 4).map(clean).join(', ');
  const extra = result.restored.length + result.removed.length > 4 ? '…' : '';
  if (parts.length === 0) return '工作区已是快照状态，无需恢复文件。';
  return `已回滚：${parts.join('，')}${files ? `（${files}${extra}）` : ''}`;
}

export function applySessionEvent(snapshot: Snapshot, event: Event): Snapshot {
  if (event.id<=snapshot.after) return snapshot;
  const next = {...snapshot,after:event.id};
  switch (event.type) {
    case 'message.added': {
      const message=event.data as Message;
      next.messages=[...snapshot.messages,message];
      if (message.role==='assistant' && snapshot.partial.runId===event.runId) {
        next.partial={revision:snapshot.partial.revision};
      }
      break;
    }
    case 'tool.pending':
    case 'tool.started':
    case 'tool.finished':
      next.tools=upsert(snapshot.tools,event.data as ToolRecord);
      break;
    case 'approval.requested':
    case 'approval.resolved':
      next.approvals=upsert(snapshot.approvals??[],event.data as Approval);
      break;
    case 'tool.output': {
      const output=event.data as ToolOutput;
      next.tools=snapshot.tools.map(tool=>tool.id===output.callId ? {
        ...tool,
        preview:preview([...(tool.preview??[]),...(output.chunks??[])]),
        outputTruncated:output.truncated,
      } : tool);
      break;
    }
    case 'context.compacted': {
      const data = event.data as {through?: number; reason?: string; estimate?: number; budget?: number};
      const stats = (data.reason || data.estimate || data.budget)
        ? {reason: data.reason ?? '', estimate: data.estimate ?? 0, budget: data.budget ?? 0}
        : undefined;
      next.compactions = [
        ...(snapshot.compactions ?? []),
        {event: event.id, runId: event.runId ?? '', through: data.through ?? 0, ...(stats ? {stats} : {})},
      ];
      break;
    }
    case 'run.usage': {
      const usage = event.data as RunUsage;
      next.runs = snapshot.runs.map(run => run.id === event.runId ? {...run, usage} : run);
      break;
    }
    case 'workspace.undone': {
      const result = event.data as UndoResult;
      next.undo = (snapshot.undo ?? []).filter(item => item.id < result.checkpointId);
      next.undone = [
        ...(snapshot.undone ?? []),
        {event: event.id, runId: event.runId ?? result.runId, result},
      ];
      break;
    }
    case 'subagent.updated': {
      next.subagents = upsert(snapshot.subagents ?? [], event.data as SubagentEvent);
      break;
    }
    case 'run.queued':
    case 'run.started':
    case 'run.waiting':
    case 'run.resumed':
    case 'run.completed':
    case 'run.failed':
    case 'run.cancelled':
    case 'run.interrupted': {
      const run=event.data as Run;
      next.runs=upsert(snapshot.runs,run);
      if (run.state!=='queued' && run.state!=='running' && snapshot.partial.runId===run.id) {
        next.partial={revision:snapshot.partial.revision};
      }
      break;
    }
  }
  return next;
}

type LogDelta = {id:number; output:ToolOutput};
export type OpenLog =
  | {state:'loading'; request:symbol; pending:LogDelta[]}
  | {state:'ready'; log:ToolLog}
  | {state:'error'; message:string};

function appendLog(log: ToolLog, delta: LogDelta): ToolLog {
  if (delta.id<=log.after) return log;
  return {after:delta.id,chunks:[...log.chunks,...(delta.output.chunks??[])],truncated:delta.output.truncated};
}
export function applyOpenLog(entry: OpenLog, id:number, output:ToolOutput):OpenLog {
  if (entry.state==='loading') return {...entry,pending:[...entry.pending,{id,output}]};
  if (entry.state==='ready') return {state:'ready',log:appendLog(entry.log,{id,output})};
  return entry;
}
export function hydrateOpenLog(entry: OpenLog | undefined, request: symbol, snapshot: ToolLog): OpenLog | undefined {
  if (entry?.state!=='loading' || entry.request!==request) return entry;
  return {state:'ready',log:entry.pending.reduce(appendLog,snapshot)};
}
