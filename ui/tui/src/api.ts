import {readFile} from 'node:fs/promises';
import {homedir} from 'node:os';
import {join} from 'node:path';
import stripAnsi from 'strip-ansi';

const directory = process.env.COBO_HOME || join(homedir(), 'Library', 'Application Support', 'Cobo');

type Endpoint = {url: string; token: string};
async function endpoint(): Promise<Endpoint> {
  let entry: Endpoint;
  try {
    entry = JSON.parse(await readFile(join(directory, 'endpoint.json'), 'utf8'));
  } catch {
    throw new Error('无法连接 Cobo 后台，请先启动 cobod。');
  }
  const url = new URL(entry.url);
  if (url.protocol !== 'http:' || url.hostname !== '127.0.0.1' || url.username || url.password || url.pathname !== '/' || url.search || url.hash || !/^[0-9a-f]{64}$/.test(entry.token)) {
    throw new Error('Cobo 的本机连接信息无效。');
  }
  return entry;
}

export class ApiError extends Error {
  constructor(message: string, readonly status: number, readonly routeMissing = false) {
    super(message);
  }
}

async function request(path: string, method: string, signal?: AbortSignal, data?: unknown) {
  const {url, token} = await endpoint();
  const response = await fetch(url + '/v1' + path, {
    method,
    signal,
    redirect: 'error',
    headers: {
      authorization: 'Bearer ' + token,
      ...(data === undefined ? {} : {'content-type': 'application/json'}),
    },
    body: data === undefined ? undefined : JSON.stringify(data),
  });
  if (!response.ok) {
    const body = await response.text();
    // Go's router returns this plain-text response for an unregistered path.
    const routeMissing = response.status === 404 && body.trim() === '404 page not found' &&
      response.headers.get('content-type')?.startsWith('text/plain') === true;
    let message = '后台请求失败（HTTP ' + response.status + '）';
    try {
      const problem = JSON.parse(body) as {error?: unknown} | null;
      if (typeof problem?.error === 'string') message = problem.error;
    } catch {
      // The router and other non-JSON errors keep the HTTP status message.
    }
    throw new ApiError(message, response.status, routeMissing);
  }
  return response;
}
export async function api<T>(path: string, method = 'GET', data?: unknown, signal?: AbortSignal): Promise<T> {
  const response = await request(path, method, signal ?? AbortSignal.timeout(180_000), data);
  return response.json() as Promise<T>;
}

export type {
  Approval,
  ApprovalAnswer,
  ApprovalScope,
  Attachment,
  Call,
  CompactStats,
  Compaction,
  Event,
  Execution,
  ExtensionCommand,
  ExtensionInfo,
  MCPConfig,
  MCPOAuth,
  MCPServer,
  MCPServerStatus,
  Message,
  OutputChunk,
  Probe,
  Profile,
  Run,
  RunInput,
  RunUsage,
  Session,
  SessionMode,
  SubagentEvent,
  ToolLog,
  ToolOutput,
  ToolPolicy,
  ToolRecord,
  UndoCheckpoint,
  UndoResult,
  Usage,
} from './protocol.generated.js';
import type {
  Approval,
  Compaction,
  Event,
  MCPConfig,
  Partial as WirePartial,
  Profile,
  Snapshot as WireSnapshot,
  SubagentSnapshot as WireSubagentSnapshot,
  SubagentEvent,
  UndoCheckpoint,
  UndoResult,
} from './protocol.generated.js';

export type Profiles = {profiles: Profile[]; defaultId: string};
export type UndoEvent = {event: number; runId: string; result: UndoResult};
export type Partial = Omit<WirePartial, 'text'> & {text?: string};
export type MCP = Omit<MCPConfig, 'args'> & {args: string[] | null};
export type Snapshot = Omit<WireSnapshot, 'approvals' | 'compactions' | 'undo' | 'subagents' | 'partial'> & {
  approvals?: Approval[] | null;
  compactions?: Compaction[] | null;
  undo?: UndoCheckpoint[] | null;
  undone?: UndoEvent[] | null;
  subagents?: SubagentEvent[] | null;
  partial: Partial;
};
export type SubagentSnapshot = Omit<WireSubagentSnapshot, 'partial' | 'events'> & {
  events: Event[] | null;
  partial: Partial;
};

export function stream(
  id: string, after: number, signal: AbortSignal,
  onEvent: (event: Event) => void | Promise<void>, onPartial: (partial: Partial) => void,
) {
  return streamEvents('/sessions/' + id, after, signal, onEvent, onPartial);
}

export function subagentPath(sessionId: string, id: string) {
  return '/sessions/' + encodeURIComponent(sessionId) + '/subagents/' + encodeURIComponent(id);
}

export async function streamEvents(
  path: string, after: number, signal: AbortSignal,
  onEvent: (event: Event) => void | Promise<void>, onPartial: (partial: Partial) => void,
) {
  const response = await request(path + '/events?after=' + after, 'GET', signal);
  if (!response.body) throw new Error('后台事件流不可用。');
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  try {
    let buffer = '';
    while (!signal.aborted) {
      const chunk = await reader.read();
      if (chunk.done) break;
      buffer += chunk.value;
      if (buffer.length > 2_000_000) throw new Error('收到过大的后台事件。');
      let end: number;
      while ((end = buffer.indexOf('\n\n')) >= 0) {
        const block = buffer.slice(0, end);
        buffer = buffer.slice(end + 2);
        const lines = block.split('\n');
        const body = lines.filter(line => line.startsWith('data: ')).map(line => line.slice(6)).join('\n');
        if (!body) continue;
        if (lines.includes('event: partial')) onPartial(JSON.parse(body) as Partial);
        else await onEvent(JSON.parse(body) as Event);
      }
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

export function clean(value: string) {
  // Keep terminal control sequences out of tool output and external model text.
  return stripAnsi(value).replace(/\r\n/g,'\n').replace(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g, '');
}
