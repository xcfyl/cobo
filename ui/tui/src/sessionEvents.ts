import type {Approval, Event, Message, OutputChunk, Run, RunUsage, Snapshot, ToolLog, ToolOutput, ToolRecord} from './api.js';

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
        ? {reason: data.reason, estimate: data.estimate, budget: data.budget}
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
