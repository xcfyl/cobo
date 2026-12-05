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
  constructor(message: string, readonly status: number) {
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
    const problem = await response.json().catch(() => null) as {error?: string} | null;
    throw new ApiError(problem?.error ?? '后台请求失败（HTTP ' + response.status + '）', response.status);
  }
  return response;
}
export async function api<T>(path: string, method = 'GET', data?: unknown, signal?: AbortSignal): Promise<T> {
  const response = await request(path, method, signal ?? AbortSignal.timeout(180_000), data);
  return response.json() as Promise<T>;
}

export type Profile = {
  id: string; name: string; protocol: string; url: string; model: string;
  context: number; output: number; hasKey: boolean;
};
export type Profiles = {profiles: Profile[]; defaultId: string};
export type SessionMode = 'read-only' | 'workspace-write' | 'full-access';
export type Session = {
  id: string; title: string; workspace: string; profileId: string;
  mode?: SessionMode; archived?: boolean; created: string;
};
export type Attachment = {
  kind: string; path?: string; mimeType: string; data?: string;
};
export type Usage = {
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  reasoningTokens?: number;
};
export type RunUsage = Usage & {
  lastInputTokens?: number;
  lastCacheReadTokens?: number;
  contextWindow?: number;
};
export type Run = {
  id: string; state: string; error?: string; provider: string; model: string;
  created: string; started?: string; finished?: string; usage?: RunUsage;
};
export type Call = {id: string; name: string; args: unknown};
export type Message = {
  seq: number; role: string; text: string; reasoning?: string; reasoningSignature?: string;
  reasoningEncrypted?: string; calls?: Call[]; callId?: string; failed?: boolean; usage?: Usage;
  attachments?: Attachment[];
};
export type OutputChunk = {stream: 'stdout' | 'stderr'; text: string};
export type Execution = {
  exitCode?: number; durationMs: number; outcome: string; truncated: boolean;
  error?: string; sandbox?: string; sandboxDenied?: boolean;
};
export type ToolOutput = {callId: string; chunks: OutputChunk[] | null; truncated: boolean};
export type ToolLog = {chunks: OutputChunk[]; after: number; truncated: boolean};
export type ToolRecord = {
  id: string; name: string; runId: string; state: string;
  preview?: OutputChunk[]; outputTruncated?: boolean; execution?: Execution;
};
export type ApprovalScope = 'allow_once' | 'allow_session' | 'allow_always' | 'deny';
export type Approval = {
  id: string; runId: string; callId: string; tool: string; args?: unknown;
  reason: string; suggestedRule?: string; approve?: boolean;
  scope?: ApprovalScope; rule?: string; note?: string; answered?: string;
};
export type UndoCheckpoint = {
  id: number; runId: string; turn: number; seq: number; created: string;
};
export type UndoResult = {
  checkpointId: number; runId: string; scope: string; restored: string[]; removed: string[];
};
export type UndoEvent = {event: number; runId: string; result: UndoResult};
export type Partial = {
  revision: number; text?: string; reasoning?: string; runId?: string;
  phase?: 'requesting' | 'streaming' | 'retrying' | 'compacting';
  attempt?: number; retryAt?: string;
};
export type Compaction = {
  event: number; runId: string; through: number;
  stats?: {reason?: string; estimate?: number; budget?: number};
};
export type Snapshot = {
  session: Session; messages: Message[]; runs: Run[]; tools: ToolRecord[];
  approvals?: Approval[] | null;
  compactions?: Compaction[] | null;
  undo?: UndoCheckpoint[] | null;
  undone?: UndoEvent[] | null;
  after: number; partial: Partial;
};
export type Event = {id: number; runId?: string; type: string; data: unknown};
export type Probe = {text: boolean; streaming: boolean; tools: boolean; detail?: string};
export type MCP = {name: string; command: string; args: string[] | null};
export type ToolPolicy = {
  disabled?: string[];
  requireApproval?: string[];
  allow?: string[];
  allowNetwork?: boolean;
};

export async function stream(
  id: string, after: number, signal: AbortSignal,
  onEvent: (event: Event) => void | Promise<void>, onPartial: (partial: Partial) => void,
) {
  const response = await request('/sessions/' + id + '/events?after=' + after, 'GET', signal);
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
