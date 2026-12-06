import {useEffect, useState} from 'react';
import {api, ApiError, clean, streamEvents, subagentPath, type Compaction, type Event, type Message, type SubagentEvent, type SubagentSnapshot, type ToolOutput, type ToolRecord} from './api.js';
import {isSubagentRunning, type OpenLog} from './sessionEvents.js';

export function readSubagentHistory(events: Event[] | null | undefined, phase: string) {
  const messages: Message[] = [];
  const tools = new Map<string, ToolRecord>();
  const logs = new Map<string, Extract<OpenLog, {state:'ready'}>>();
  const compactions: Compaction[] = [];
  function settleOpenTools(phase: string) {
    if (phase === 'queued' || phase === 'started' || phase === 'running') return;
    for (const tool of tools.values()) {
      if (tool.state === 'running') tools.set(tool.id, {...tool, state: phase === 'cancelled' ? 'cancelled' : 'unknown'});
    }
  }
  for (const event of events ?? []) {
    if (event.type === 'message.added') {
      const message = event.data as Message;
      messages.push(message);
      if (message.role === 'tool' && message.callId) tools.delete(message.callId);
    } else if (event.type === 'tool.started') {
      const tool = event.data as ToolRecord;
      tools.set(tool.id, tool);
    } else if (event.type === 'tool.finished') {
      const tool = event.data as ToolRecord;
      tools.set(tool.id, tool);
    } else if (event.type === 'tool.output') {
      const output = event.data as ToolOutput;
      const entry = logs.get(output.callId) ?? {state: 'ready', log: {after: 0, chunks: [], truncated: false}};
      entry.log.chunks.push(...(output.chunks ?? []));
      entry.log.after = event.id;
      entry.log.truncated ||= output.truncated;
      logs.set(output.callId, entry);
    } else if (event.type === 'context.compacted') {
      compactions.push({...event.data as Pick<Compaction, 'through' | 'stats'>, event: event.id, runId: event.runId ?? ''});
    } else if (event.type === 'subagent.updated') {
      settleOpenTools((event.data as SubagentEvent).phase);
    }
  }
  settleOpenTools(phase);
  for (const [id, entry] of logs) {
    const tool = tools.get(id);
    if (tool && entry.log.truncated) tools.set(id, {...tool, outputTruncated: true});
  }
  return {messages, tools: [...tools.values()], logs, compactions};
}

export function useSubagentHistory(sessionId: string, id: string) {
  const [snapshot, setSnapshot] = useState<SubagentSnapshot>();
  const [connection, setConnection] = useState('');

  useEffect(() => {
    const path = subagentPath(sessionId, id);
    const stop = new AbortController();
    let retry: ReturnType<typeof setTimeout> | undefined;
    let finished = false;
    async function connect() {
      let delay = 1000;
      try {
        const signal = AbortSignal.any([stop.signal, AbortSignal.timeout(15_000)]);
        const initial = await api<SubagentSnapshot>(path, 'GET', undefined, signal);
        if (stop.signal.aborted) return;
        setSnapshot(initial);
        setConnection('');
        finished = !initial.canSend && !isSubagentRunning(initial.agent);
        if (finished) return;
        await streamEvents(path, initial.after, stop.signal, event => {
          if (stop.signal.aborted) return;
          const status = event.type === 'subagent.updated' ? event.data as SubagentEvent : undefined;
          if (status) finished = !initial.canSend && !isSubagentRunning(status);
          setSnapshot(current => {
            if (!current || event.id <= current.after) return current;
            const isReply = event.type === 'message.added' && (event.data as Message).role === 'assistant';
            const newRun = status?.phase === 'queued' || status?.phase === 'started';
            return {
              ...current,
              agent: status ?? current.agent,
              events: [...current.events ?? [], event],
              after: event.id,
              partial: newRun || (status && !isSubagentRunning(status)) ? {revision: 0}
                : isReply ? {revision: current.partial.revision} : current.partial,
            };
          });
          if (finished) stop.abort();
        }, partial => {
          if (!stop.signal.aborted) setSnapshot(current =>
            current && isSubagentRunning(current.agent) && partial.revision >= current.partial.revision
              ? {...current, partial} : current);
        });
        if (!stop.signal.aborted) setConnection('连接已断开，正在重试…');
      } catch (e) {
        if (stop.signal.aborted) return;
        if (e instanceof ApiError && e.routeMissing) {
          setConnection('当前 cobod 尚未加载子 Agent 会话接口。重启后台加载新版后会自动重连。');
          delay = 3000;
        } else if (e instanceof ApiError && e.status === 404) {
          setConnection('此子 Agent 的会话记录不存在。');
          finished = true;
        } else {
          setConnection(clean(e instanceof Error ? e.message : String(e)));
        }
      } finally {
        if (!stop.signal.aborted && !finished) retry = setTimeout(() => void connect(), delay);
      }
    }
    void connect();
    return () => {
      stop.abort();
      clearTimeout(retry);
    };
  }, [sessionId, id]);

  return {snapshot, connection};
}
